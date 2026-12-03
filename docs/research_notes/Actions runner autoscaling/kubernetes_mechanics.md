# Kubernetes mechanics of autoscaling act_runner / forgejo-runner pods safely

Scope note: current Kubernetes docs (fetched 2026-12-03) mark features "Beta since v1.37" / "Stable since v1.37", so the live docs are at least at 1.37, not 1.34–1.35 as the brief assumed. Feature states below are as the live docs state them; check against the cluster versions the operator supports.

Operator facts checked in this repo (not web sources): `internal/controller/runner_controller.go` pins `gitea/act_runner:0.6.1` (and `0.6.1-dind-rootless`); the dind daemon is a regular entry in `Containers` (named `daemon`, privileged), not a native sidecar; grep finds no `terminationGracePeriodSeconds`, `preStop`, or `shutdown_timeout` in `runner_controller.go`, `runner_config.go` or `api/v1/runner_types.go`. So today the pod gets the 30s default grace period and act_runner uses its own `shutdown_timeout` default.

## 1. Graceful shutdown of act_runner / forgejo-runner, grace periods, and the dind sidecar

### Takeaway
Both runners stop polling on SIGTERM/SIGINT and wait up to `runner.shutdown_timeout` for running jobs, then cancel them. In act_runner v0.6.1 the default is `0s`, meaning running jobs are cancelled straight away. Forgejo's example config uses `3h`, but Forgejo also cancels immediately when the value is unset or zero. Safe drain needs three things together: `shutdown_timeout` set to the longest job allowed, `terminationGracePeriodSeconds` a little above it, and dind running as a native sidecar (`initContainers` with `restartPolicy: Always`, stable since K8s 1.33) so dockerd outlives the runner. As deployed today, the operator cancels in-flight jobs on every pod deletion and restart.

### Cited Findings
- act_runner v0.6.1 `config.example.yaml` has `shutdown_timeout: 0s`, commented "The timeout for the runner to wait for running jobs to finish when shutting down. Any running jobs that haven't finished after this timeout will be cancelled." — [act_runner v0.6.1 config.example.yaml](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/pkg/config/config.example.yaml)
- act_runner daemon flow: once the signal context is done it logs "shutdown initiated, waiting %s for running jobs to complete", builds `context.WithTimeout(..., cfg.Runner.ShutdownTimeout)` and calls `poller.Shutdown(ctx)`. `Poller.Shutdown` first stops polling, then waits for running tasks. When the timeout fires it calls `shutdownJobs()`, which force-cancels them, and then waits for them to report their final status to Gitea. — [act_runner main daemon.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/cmd/daemon.go), [poller.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/poll/poller.go)
- The feature came from act_runner PR #546, "feat: allow graceful shutdowns". It is described as SIGTERM stopping new task pickup while current tasks finish. — [gitea.com PR #546](https://gitea.com/gitea/act_runner/pulls/546), [mirror commit](https://gitea.psi.ch/gitea/act_runner/commit/d1d3cad4b0bfd0bfc5df344306f304043ff63223). The exact release that first shipped it was not confirmed; the tag list shows v0.2.11+ and the option is present in v0.6.1.
- act_runner's repo now redirects to `gitea.com/gitea/runner`, which has v4.x–v6.1.0 tags alongside the v0.x tags. The main branch adds `report_close_timeout`, a busy/idle/unavailable state metric and a readiness check (`poller.Ready`). v0.6.1 has a metrics server (disabled by default, `addr: 127.0.0.1:9101`, `/metrics` and `/healthz`) that exports a running-jobs gauge and capacity. — [main daemon.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/cmd/daemon.go), [v0.6.1 config.example.yaml](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/pkg/config/config.example.yaml)
- forgejo-runner example config: "shutting down because a TERM or INT signal has been received. Any running jobs that haven't finished after this timeout will be canceled. If unset or zero, the jobs will be canceled immediately." with `shutdown_timeout: 3h`. Its daemon uses a separate `daemonContext` that "outlive[s] the signalContext in order to perform graceful cleanup". — [forgejo runner config.example.yaml](https://code.forgejo.org/forgejo/runner/raw/branch/main/internal/pkg/config/config.example.yaml), [forgejo runner daemon.go](https://code.forgejo.org/forgejo/runner/raw/branch/main/internal/app/cmd/daemon.go)
- KEDA's Forgejo scaler docs note that Forgejo's own job timeout (3h default) can end a job before `shutdown_timeout` does. — [KEDA forgejo-runner scaler](https://keda.sh/docs/2.21/scalers/forgejo/)
- Pod termination: the default `terminationGracePeriodSeconds` is 30s. The preStop hook runs first and counts against the grace period; if it is still running when the period expires there is a single 2s extension. After preStop, TERM goes to PID 1 of each container, "at different times and in an arbitrary order", unless sidecars are defined. When the grace period expires, SIGKILL is sent to anything still running. — [Pod termination](https://kubernetes.io/docs/concepts/workloads/pods/pod-termination/)
- Native sidecars are stable since v1.33: available since v1.28, gate on by default since v1.29, locked on in 1.33. They are declared as `initContainers` with `restartPolicy: Always`, and the next container starts once the sidecar is "started" (its startupProbe passed). "Upon Pod termination, the kubelet postpones terminating sidecar containers until the main application container has fully stopped. The sidecar containers are then shut down in the opposite order." — [Sidecar containers](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/)
- ARC's gha-runner-scale-set `dind` mode on K8s >= 1.29 runs `docker:dind` as an init container with `restartPolicy: Always` (privileged) and a `startupProbe` of `docker info`. Below 1.29 it puts dind in `containers`. — [GitHub Docs: deploy runner scale sets](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/deploy-runner-scale-sets)

### Inferences
- In the current operator a pod deletion sends SIGTERM to act_runner and dockerd at the same moment. dockerd stops and takes job containers with it, and act_runner's `shutdown_timeout: 0s` cancels jobs anyway. Every scale-down, config-hash roll and node drain therefore fails in-flight jobs. This needs fixing before any autoscaling is added.
- Recommended pod shape:
  - Render `runner.shutdown_timeout` from a CRD field, for example `spec.shutdownTimeout`, defaulting to something like 1h or the forge's job timeout.
  - Set `terminationGracePeriodSeconds = shutdown_timeout + ~30-60s`, so act_runner can cancel and report final status before SIGKILL.
  - Move dind to `initContainers` with `restartPolicy: Always` and a `startupProbe` (`docker info`). This makes dockerd start before the runner and stop after it, and removes the need for wait loops in the runner entrypoint.
  - A preStop hook is not needed to delay SIGTERM. act_runner already drains on SIGTERM, and a preStop sleep would only eat into the grace period.
- Long grace periods have costs. Node drains and cluster upgrades block for up to that long; `kubectl drain` honors the grace period unless overridden. Each pod stays `Terminating` and keeps its PVC and node resources.
- Rootless dind is a single container running both processes (`rootlessRunnerPod`), so sidecar ordering does not apply to it. Whatever its entrypoint is must forward SIGTERM to act_runner and keep dockerd alive until act_runner exits.

### Gaps
- The first act_runner release with `shutdown_timeout` was not confirmed (gitea.com PR pages require login).
- Not verified: whether act_runner, after a forced cancel, marks the job failed or cancelled on the forge (code comments say it "wait[s] for running jobs to report their status").
- The exact text of the "termination with sidecars" section was not retrieved, in particular what happens when the main container uses the whole grace period. The sidecar page says sidecars are stopped after main containers; the general rule is that SIGKILL at grace expiry hits everything.

## 2. Scale-down without killing busy runners: StatefulSet vs Deployment+deletion-cost vs bare Pods vs Jobs vs KEDA vs HPA

### Takeaway
A StatefulSet always removes the highest ordinal and cannot be told to skip a busy pod. Pod-deletion-cost on a Deployment is best-effort and discouraged for frequently changing values. Two designs keep jobs safe:
1. Operator-managed bare Pods with explicit selection of idle pods, as ARC's EphemeralRunnerSet does.
2. Ephemeral one-job pods (ARC model, or KEDA ScaledJob) that exit after a single job, so scale-down only removes idle or pending pods.

HPA and KEDA ScaledObject only change a replica count and leave victim selection to the workload controller.

### Cited Findings
- StatefulSet scale-down: "web-2 would be terminated first. web-1 would not be terminated until web-2 is fully shutdown and deleted." `podManagementPolicy: Parallel` terminates pods in parallel but still by ordinal. `persistentVolumeClaimRetentionPolicy` (`whenScaled: Delete|Retain`) has been stable since v1.32. `ordinals.start` has been stable since v1.31. `maxUnavailable` for rolling updates is beta since v1.37. — [StatefulSet](https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/)
- ReplicaSet scale-down ordering: (1) pending/unschedulable pods first, (2) lower `controller.kubernetes.io/pod-deletion-cost` first, (3) pods on nodes with more replicas first, (4) newer pods first (log-bucketed creation time), and otherwise random. Pod deletion cost has been "Beta since v1.22", enabled by default (`PodDeletionCost` gate). Caveats quoted: "honored on a best-effort basis, so it does not offer any guarantees on pod deletion order" and "Users should avoid updating the annotation frequently, such as updating it based on a metric value". — [ReplicaSet](https://kubernetes.io/docs/concepts/workloads/controllers/replicaset/)
- ARC EphemeralRunnerSet scale-down (`deleteIdleEphemeralRunners`):
  - Only pending and running EphemeralRunners are candidates, oldest first, with pending ones taken before running ones.
  - A runner whose `HasJob()` is true is skipped ("Skipping ephemeral runner since it is running a job").
  - Before deleting a pod it calls the service's `RemoveRunner`. A `JobStillRunningError` means skip, and NotFound counts as success.
  - Runners that have not recorded a runner ID get a 1-minute grace period.
  - Deletions fan out at most 8 at a time. If one pass cannot delete enough runners it relies on later reconciles.
  - Desired counts arrive from a listener as `PatchID`-sequenced patches.
  — [ARC ephemeralrunnerset_controller.go](https://raw.githubusercontent.com/actions/actions-runner-controller/master/controllers/actions.github.com/ephemeralrunnerset_controller.go)
- KEDA ScaledJob (docs v2.21): one Job per event. `scalingStrategy` is one of `default` (max scale minus running jobs), `custom`, `accurate` or `eager` (fills all slots up to `maxReplicaCount`). `pollingInterval` defaults to 30s and `maxReplicaCount` to 100. `rollout.strategy: gradual` leaves existing Jobs running on spec update, while `default` terminates and recreates them. — [KEDA ScaledJob spec](https://keda.sh/docs/latest/reference/scaledjob-spec/), [KEDA scaling jobs concept](https://keda.sh/docs/2.21/concepts/scaling-jobs/)
- KEDA has had a built-in `forgejo-runner` scaler since v2.18. It counts pending jobs matching `labels` in a global, owner or repo scope, using a Forgejo token. Its example is a ScaledJob running `forgejo-runner ... one-job` with dind, `restartPolicy: Never`, `minReplicaCount: 0`, `maxReplicaCount: 20` and `pollingInterval: 30`. The `--one-job` mode needs runner releases above 6.1. No Gitea scaler was found. — [KEDA forgejo-runner scaler](https://keda.sh/docs/2.21/scalers/forgejo/), [search results](https://keda.sh/docs/2.20/scalers/forgejo/); a third-party [forgejo-keda-adapter](https://code.carverauto.dev/carverauto/forgejo-keda-adapter) feeds KEDA's metrics-api scaler instead.
- HPA:
  - Sync period 15s.
  - Default `scaleDown.stabilizationWindowSeconds: 300` with policy Percent 100 / 15s. Scale-up has no stabilization window, policies 100% or 4 pods per 15s, `selectPolicy: Max`.
  - Configurable `tolerance` (default 10%) is stable since v1.37 (available since v1.33).
  - `minReplicas: 0` (`HPAScaleToZero`) is "Beta since v1.37; enabled by default". It only works with object or external metrics, and sets a `ScaledToZero` condition.
  - External metrics need the aggregation layer and an `external.metrics.k8s.io` adapter.
  — [HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)
- ARC `minRunners` is "the min number of idle runners". If min and max are unset it scales to the number of assigned jobs and down to 0. Setting both to 0 drains the queue. There are no scheduled min/max values. — [GitHub Docs](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/deploy-runner-scale-sets)

### Inferences
- Option comparison:
  - **StatefulSet + replica count (today).** Scale-down picks pod N-1 whether it is busy or not. The only protection is the long grace-period drain from section 1, which makes scale-down slow (a busy top ordinal blocks every lower one under OrderedReady) but no longer destructive. That is acceptable as a stopgap and requires no redesign.
  - **Deployment + pod-deletion-cost.** The operator would patch the cost annotation on busy/idle transitions, which is exactly the frequent updating the docs discourage, and ordering is still best-effort. Per-replica PVCs do not fit a Deployment. Not recommended.
  - **Operator-managed Pods, ARC style.** The operator owns a "RunnerSet" of Pods or child objects. It chooses victims among idle pods, deregisters them on the forge first, and then deletes them. This gives full control and fits the operator's existing deregistration code (`runner_deregister.go`). It costs more code: pod recreation, status and an ownership finalizer.
  - **Ephemeral one-job pods** (act_runner `register --ephemeral`, or `daemon --once`, which v0.6.1 supports; forgejo-runner `one-job`). A pod never runs a second job, so scale-down only targets pods that have not picked up a job yet. A race remains between "pod picked up a job" and "operator deletes it", which ARC handles by asking the service to remove the runner first and skipping on `JobStillRunning`. Gitea and Forgejo have no such atomic "remove if idle" call that this research confirmed.
  - **KEDA ScaledJob.** It works for Forgejo through the built-in scaler, with nothing to build. Gitea would need a metrics-api or external scaler. Jobs are never scaled down mid-run because KEDA only creates Jobs and never deletes running ones.
  - **HPA / KEDA ScaledObject on the Runner CRD's `/scale`.** These only set `spec.replicas`, so they are only safe if the operator's own victim selection is safe. Otherwise they inherit the StatefulSet's ordinal problem.
- Hybrid recommendation: keep the long-lived pool (min idle) for cache warmth, and make the scale-down path idle-aware: operator-owned pods, or ephemeral pods so idle == never-used.

### Gaps
- Whether Gitea or Forgejo offer an atomic "delete runner only if idle" call, the equivalent of ARC's `JobStillRunningError`, was not confirmed. Gitea's `DELETE /admin/actions/runners/{id}` semantics for a busy runner were not checked.
- KEDA ScaledObject's behaviour for long-running pods was not quoted from docs; the fetched concept page did not cover it.

## 3. Operator-native scaling loop design

### Takeaway
The forge APIs expose both signals an operator needs: queued jobs (with labels), and per-runner busy status on Gitea. Both have to be polled, since there is no watch, which matches the repo's convention of `RequeueAfter` for "things with no watch". A design in ARC's style would scale on queued-jobs + min-idle, capped at max. It would pick idle pods for removal using forge busy status, cross-checked against a pod-level signal (act_runner's metrics running-jobs gauge), and use a scale-down cooldown similar to HPA's 300s default.

### Cited Findings
- Gitea API (gitea.com swagger, version 29.0.0+dev):
  - `GET /admin/actions/jobs` (also `/orgs/{org}/`, `/repos/{o}/{r}/`, `/user/actions/jobs`) takes a `status` filter (requested, pending, queued, in_progress, …).
  - `GET /admin/actions/runners` returns `ActionRunner{busy, disabled, ephemeral, id, labels, name, status}`.
  - `ActionWorkflowJob` has `labels`, `runner_id` and `status`.
  — [gitea.com swagger.v1.json](https://gitea.com/swagger.v1.json)
- Forgejo API (code.forgejo.org swagger, 17.0.2):
  - `GET /admin/actions/runners/jobs?labels=a,b` ("Get action run jobs", search by labels; returns `ActionRunJob{runs_on, status, task_id, …}`).
  - `POST /admin/actions/runners` ("Register a new global runner"), with `RegisterRunnerOptions{name, description, ephemeral}` returning `{id, token, uuid}`.
  - The `ActionRunner` schema has `ephemeral`, `status` and `version` but no `busy` field.
  — [code.forgejo.org swagger.v1.json](https://code.forgejo.org/swagger.v1.json)
- Defaults for comparison:
  - act_runner `fetch_interval` 2s (main adds `fetch_interval_max` backoff, default 5s).
  - KEDA `pollingInterval` 30s.
  - HPA sync 15s, scale-down stabilization 300s.
  - ARC uses a long-poll listener with sequenced patch IDs.
  — [act_runner config.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/pkg/config/config.go), [KEDA ScaledJob spec](https://keda.sh/docs/latest/reference/scaledjob-spec/), [HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/), [ARC controller](https://raw.githubusercontent.com/actions/actions-runner-controller/master/controllers/actions.github.com/ephemeralrunnerset_controller.go)
- act_runner v0.6.1 metrics (when `metrics.enabled`) export a running-jobs gauge and capacity. Main adds a state metric (busy, idle or unavailable) and a readiness endpoint. The default listen address is localhost, so the operator must set e.g. `:9101` to read it from outside the pod. — [v0.6.1 config.example.yaml](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/pkg/config/config.example.yaml), [main daemon.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/cmd/daemon.go)

### Inferences
- Loop sketch, per Runner CR:
  1. `RequeueAfter` 15–30s, plus watch-triggered reconciles from pods.
  2. Fetch the queued/pending jobs that match the Runner's labels and scope (repo/org/global, following how the CR is scoped), and the forge's runner list.
  3. `desired = clamp(ceil(queued / capacity) + busyRunners + minIdle, min, max)`.
  4. Scale up immediately.
  5. Scale down only after `desired` has stayed below current for a cooldown (for example 5 minutes, HPA's default), removing only runners that are idle on both the forge (`busy=false`) and the pod (running-jobs gauge 0). Disable or deregister on the forge first, re-check, then delete the pod.
  6. Scale to zero falls out naturally when min is 0.
- Label matching is the hard part of queue-depth scaling. A queued job is only relevant if its `runs-on` labels are a subset of this Runner's labels, and several Runner CRs may compete for the same job. ARC avoids this through GitHub's server-side scale-set assignment; Gitea and Forgejo have no equivalent, so double-counting across CRs is possible. Cap with `max` and accept some over-provisioning.
- Forgejo lacks `busy`, so a pod-level signal is needed on Forgejo. Options are the metrics endpoint, or jobs with `status=running` joined via `task_id`/runner name if the API exposes it. Gitea's `busy` plus `runner_id` on jobs is enough by itself.
- Polling the forge per Runner CR every 15–30s adds a small API load. Shared caching per Gitea instance would reduce it.

### Gaps
- Whether Gitea's `/admin/actions/jobs` accepts a labels filter was not confirmed; the swagger shows only `status`, page, limit, sort and order, so label matching would be client-side.
- Which Gitea release first shipped the `busy` field and the jobs-list endpoints was not checked (gitea.com runs a dev build).
- Whether Forgejo's job list exposes which runner holds a running job was not confirmed.

## 4. Dropping per-replica PVCs for ephemeral pods

### Takeaway
Ephemeral runners can keep their `.runner` registration in a Secret, or register into an emptyDir at start-up. Forgejo can mint runner credentials through `POST /admin/actions/runners`; Gitea uses a registration token plus `register --ephemeral`. The real cost of going ephemeral is losing dind's `/var/lib/docker` image cache and act_runner's tool and action caches. Mitigations are a pull-through registry mirror for dockerd (`--registry-mirror`) and an external act cache server.

### Cited Findings
- act_runner v0.6.1 supports `register --ephemeral`, and in daemon mode an ephemeral registration (or `--once`) uses `PollOnce`, which runs a single task then exits. If Gitea is too old to support ephemeral registration, it logs "cannot register new runner as ephemeral upgrade Gitea to gain security, run-once will be used automatically". Main removes the spent registration file after the job (`removeEphemeralRegistration`). — [v0.6.1 register.go](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/app/cmd/register.go), [v0.6.1 daemon.go](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/app/cmd/daemon.go), [main daemon.go](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/cmd/daemon.go)
- forgejo-runner's daemon refuses ephemeral connections ("requires an ephemeral runner, which is not supported in daemon-mode"); the `one-job` command is the ephemeral path. — [forgejo runner daemon.go](https://code.forgejo.org/forgejo/runner/raw/branch/main/internal/app/cmd/daemon.go), [KEDA forgejo-runner scaler](https://keda.sh/docs/2.21/scalers/forgejo/)
- Forgejo API registers runners directly (`POST /admin/actions/runners`, returning `{id, token, uuid}`, with an `ephemeral` option). That lets an operator create credentials, put them in a Secret, and mount them, with no register step in the pod. — [code.forgejo.org swagger.v1.json](https://code.forgejo.org/swagger.v1.json)
- act_runner has a built-in cache server (`cache.enabled`, `cache.port`), and main adds `cache.external_server`, "URL of a shared `gitea-runner cache-server` to forward cache calls to". — [act_runner config.example.yaml (main)](https://gitea.com/gitea/act_runner/raw/branch/main/internal/pkg/config/config.example.yaml)
- KEDA's Forgejo example and ARC's dind mode both run dind inside short-lived pods. ARC adds a `startupProbe: docker info` gate before the runner starts. — [KEDA forgejo-runner scaler](https://keda.sh/docs/2.21/scalers/forgejo/), [GitHub Docs](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/deploy-runner-scale-sets)

### Inferences
- Credential storage options:
  - For long-lived autoscaled pods, a Secret per runner identity, created by the operator, replaces the PVC. The operator becomes the owner of registration and can deregister on delete through a finalizer.
  - For one-job pods, register into an emptyDir at start-up, or have the operator pre-register (on Forgejo) and inject the credentials.
  - Each ephemeral registration creates a forge runner row. The operator's existing offline-registration pruning becomes essential, and Gitea's `ephemeral` registrations should remove themselves.
- Cache loss is the main performance cost. Every new pod has an empty dockerd store, so job containers (e.g. `node:20`, the act runner images) and `docker build` layers are pulled again. Mitigations:
  - Run dockerd with `--registry-mirror=<in-cluster pull-through cache>`.
  - Use an external cache server for `actions/cache`.
  - Optionally keep a PVC-backed warm pool for min-idle runners and make only burst capacity ephemeral.
- Startup latency is pod scheduling, plus the dind image pull (cached on the node), plus dockerd start (seconds), plus act_runner declare and first poll (2s fetch interval), plus the job image pull. The last is usually the largest without a mirror.

### Gaps
- No quantitative measurements of dind pod startup latency were found or verified; benchmark this on the user's minikube environment.
- Not checked: whether rootless dind honours `--registry-mirror` identically, and how `docker-data` emptyDir vs PVC affects overlay2 performance.

## 5. KEDA as a dependency vs built-in; CRD autoscaling API shape; `/scale` subresource

### Takeaway
Exposing the `/scale` subresource (`specReplicasPath: .spec.replicas`, `statusReplicasPath: .status.replicas`, `labelSelectorPath: .status.selector`) costs one kubebuilder marker and a status field. It lets `kubectl scale`, HPA, VPA, KEDA ScaledObject and PDBs target a Runner CR. It is only safe if the operator's own scale-down picks idle pods. A built-in `spec.autoscaling {minRunners, maxRunners, idle...}` loop gives job-aware scaling (queue depth from the forge) with no extra dependency, which KEDA cannot do for Gitea today. Making KEDA mandatory would add an operator, CRDs and webhooks for a feature that only Forgejo supports natively.

### Cited Findings
- Scale subresource: `specReplicasPath` (required, under `.spec`), `statusReplicasPath` (required, under `.status`, defaults to 0 if missing), and `labelSelectorPath` (optional, but "must be set to work with HPA and VPA"; must be a string holding a serialized selector). `kubectl scale` works on CRs that have it, and "You can use a PodDisruptionBudget to protect custom resources that have the scale subresource enabled." — [CustomResourceDefinitions](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/)
- HPA acts on any resource with a `scale` subresource ("an interface that allows you to dynamically set the number of replicas"); scale-to-zero needs object or external metrics. — [HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)
- ARC exposes `minRunners`/`maxRunners` in its scale-set values, with job-driven scaling done by a listener; there is no HPA involvement. — [GitHub Docs](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/deploy-runner-scale-sets)
- KEDA (v2.21 current, v2.22 unreleased) ships a `forgejo-runner` scaler (v2.18+, community-maintained) and a `github-runner` scaler, but no Gitea scaler was found. — [KEDA ScaledJob spec](https://keda.sh/docs/latest/reference/scaledjob-spec/), [KEDA forgejo-runner scaler](https://keda.sh/docs/2.21/scalers/forgejo/), [KEDA github-runner scaler](https://keda.sh/docs/2.20/scalers/github-runner/)

### Inferences
- Recommended API layering:
  1. Add `+kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas,selectorpath=.status.selector` to `Runner`, so users can bring their own HPA or KEDA ScaledObject (for example KEDA's `forgejo-runner` trigger, or a Prometheus trigger on act_runner metrics).
  2. Add an optional `spec.autoscaling {minRunners, maxRunners, minIdle?, scaleDownDelay?}`. When it is set, the operator owns `spec.replicas` semantics: it ignores or overwrites `spec.replicas`, or rejects both being set via CEL.
  3. Under either path, make scale-down idle-aware (section 2) and drain-safe (section 1).
- Conflict hazard: if both an external HPA and the built-in loop write replicas they will fight. Document this as mutually exclusive and enforce it with a CEL rule or a condition.
- A KEDA dependency would conflict with the repo's "Cilium model" of self-contained installs and would still need a Gitea scaler. The operator already holds a forge API client (`internal/client`), so a built-in loop reuses existing code. An optional KEDA ScaledJob recipe in docs for Forgejo users would cost little.
- Note: the CRD path is `.status.selector` here; the repo's `api/v1/runner_types.go` would need such a string field if it doesn't have one.

### Gaps
- No survey of other operators' `spec.autoscaling` shapes beyond ARC was completed (e.g. Strimzi, CloudNativePG, GitLab Runner operator); the tool-call budget ran out.
- Not verified whether KEDA ScaledObject against a CR's `/scale` triggers any idle-aware behaviour. By design it does not; it only patches the replica count.
