# Scale runners per job, not per replica

The operator should autoscale `Runner` with its own reconcile loop, not KEDA. That loop polls each forge's job queue and launches **one ephemeral, one-job runner Pod per queued job**. It should not resize the StatefulSet it runs today. Both forges now support ephemeral runners that the server enforces: Gitea since 1.24 with `register --ephemeral`, and Forgejo since v15 with REST-created ephemeral runners plus `forgejo-runner one-job`. Both also expose a queued-jobs REST endpoint the operator can poll with the client it already has. They differ in almost every detail, so the work splits into a Gitea path and a Forgejo path behind `isForgejo`. A StatefulSet always removes its highest ordinal, busy or not, and today every pod deletion cancels in-flight jobs, so putting HPA or KEDA in front of `spec.replicas` would turn every scale-down into failed CI. That drain bug is the first thing to fix. The research also shows the operator's runner image is out of date: `gitea/act_runner:0.6.1` has become `gitea/runner` v6.x, and Forgejo's best autoscaling path needs `forgejo-runner` (v13.x). The plan therefore runs in this order: make pods drain-safe, pick the runner image per forge, observe the queue, add an ephemeral autoscaling mode, and only then add webhooks and `/scale` as optional extras.

## The current pod shape fails in-flight jobs on every scale-down

Fix this before anything else. act_runner v0.6.1 ships `shutdown_timeout: 0s`, which means "any running jobs … will be cancelled" as soon as SIGTERM arrives ([act_runner v0.6.1 config](https://gitea.com/gitea/runner/raw/tag/v0.6.1/internal/pkg/config/config.example.yaml)). Kubernetes gives the pod only the **default 30 s grace period**, and it sends SIGTERM to every container "at different times and in an arbitrary order" unless sidecars are declared ([Pod termination](https://kubernetes.io/docs/concepts/workloads/pods/pod-termination/)). In the operator's pods, dind is a regular container, so dockerd and act_runner receive SIGTERM together and the job's containers die with the daemon. Your source check confirms none of `shutdown_timeout`, `terminationGracePeriodSeconds` or `preStop` is set. As a result, every scale-down, config-hash roll and node drain fails whatever jobs are running at the time.

The fix has three parts, and each one depends on the others. First, render `runner.shutdown_timeout` from a new `spec.shutdownTimeout` field, defaulting to roughly the forge's job timeout. Second, set `terminationGracePeriodSeconds` 30–60 s above that value, so the runner can cancel jobs and report final status before SIGKILL. Third, move dind into `initContainers` with `restartPolicy: Always` and a `docker info` startup probe. Native sidecars are **stable since Kubernetes 1.33**, and "the kubelet postpones terminating sidecar containers until the main application container has fully stopped" ([Sidecar containers](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/)). ARC's dind mode uses this exact shape on 1.29 and later ([GitHub Docs](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/deploy-runner-scale-sets)). A preStop hook is unnecessary: the runner already stops polling on SIGTERM and waits for running jobs ([act_runner poller](https://gitea.com/gitea/act_runner/raw/branch/main/internal/app/poll/poller.go)). The rootless variant runs dockerd and the runner in one container, so sidecar ordering cannot help it. Its entrypoint has to forward SIGTERM to the runner and keep dockerd alive until the runner exits.

The native sidecar also matters for the ephemeral design below. In a one-job Pod with `restartPolicy: Never`, a dind sidecar declared as a regular container would keep the Pod `Running` after the runner exits. A native sidecar is shut down once the main container stops, so the Pod reaches a terminal phase and the operator can reap it. A long grace period has a cost: node drains and cluster upgrades now wait up to `shutdownTimeout` for each busy pod. That is the price of not killing CI, and the docs should state it.

## Both forges expose a queue, through incompatible APIs

Neither forge exports an Actions queue metric. Gitea 1.27.3, Gitea v28.4.0 and Forgejo 17.0.2 expose only the generic `gitea_*` collector ([Gitea collector v28.4.0](https://github.com/go-gitea/gitea/blob/v28.4.0/modules/metrics/collector.go)). Prometheus-driven HPA therefore has nothing to read unless the operator exports a metric itself. The REST APIs carry the signal, and they look different on each forge:

| | Gitea 1.25+ (incl. v28) | Forgejo 17 |
|---|---|---|
| Queue endpoint | `GET /orgs/{org}/actions/jobs?status=queued` (also admin/repo/user) | `GET /orgs/{org}/actions/runners/jobs[?labels=a,b]` |
| Label filter | None; client-side subset match on each job's `labels` | Server-side, using the same `ItRunsOn` rule as runner pickup |
| Statuses returned | As filtered; `queued` = internal Waiting | Waiting **and** running together; `status` uses internal names |
| Pagination | Yes, plus `X-Total-Count` | None; returns a bare array (O(queue)) |
| Runner list | `busy` and `status` (online/offline) | `status` offline/idle/active, no `busy` |
| Job → runner link | `runner_id`, `runner_name` on in-progress jobs | `task_id` only |
| Webhook | `workflow_job` (1.24+), action `queued` | `workflow_job_waiting` etc. (v17+) |

Gitea's endpoints arrived with PR #33964 in 1.25, whose checklist includes "Verify Keda Compatibility" ([PR #33964](https://github.com/go-gitea/gitea/pull/33964)). Gitea has a naming trap: the API value `queued` maps to the internal `StatusWaiting`, while `waiting` and `pending` map to *blocked* jobs, so an autoscaler that asks for `?status=waiting` counts the wrong thing ([shared/action.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/shared/action.go)). Gitea v28 added a persisted `pending` status, but `queued` still maps to Waiting in v28.4.0 ([PR #39376](https://github.com/go-gitea/gitea/pull/39376); [shared/action.go v28.4.0](https://github.com/go-gitea/gitea/blob/v28.4.0/routers/api/v1/shared/action.go)). Forgejo's `runners/jobs` endpoint loads every waiting and running job in scope and keeps those where `job.ItRunsOn(labels)`. That is the same predicate the runner pickup path uses, so the filter answers exactly "jobs a runner with these labels could take" ([shared/runners.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/shared/runners.go); [services/actions/task.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/services/actions/task.go)).

Runner `busy` state is a heuristic, not an assignment record. In Gitea, `busy` means "`last_active` within 10 s", based on recent log and task updates, and a runner counts as offline after one minute without contact ([models/actions/runner.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/models/actions/runner.go)). Forgejo uses the same constants. The reliable way to tell which runner holds a job is the job list itself: on Gitea, in-progress jobs carry `runner_name`, which the operator can set to the Pod name. On Forgejo, a runner bound with `--handle` belongs to a known job by construction.

The operator should poll the REST API, not the database. anvil could run `SELECT … FROM action_run_job WHERE status=<Waiting> AND task_id=0`, but the status enum and table layout are internal and change between releases: Gitea v28 added `StatusPending`, and Forgejo added `priority`. Polling also fits the repo's convention, because a forge API has no watch, which is the documented exception where `RequeueAfter` is acceptable. One call per Gitea CR and org every 15–30 s, grouped locally across all of that org's `Runner` CRs, costs little next to runners' own `FetchTask` polling. Each runner polls every 2 s, and Gitea has fought a "thundering herd" from exactly that traffic ([PR #38150](https://github.com/go-gitea/gitea/pull/38150)). Webhooks (Gitea `workflow_job` since 1.24, Forgejo `workflow_job_*` since v17.0) are worth adding later to cut latency, with the poll kept as the source of truth ([PR #33694](https://github.com/go-gitea/gitea/pull/33694); [Forgejo v17.0 release](https://forgejo.org/2026-10-release-v17-0/)).

There is one hard problem in queue counting. A queued job counts for a `Runner` only if its `runs-on` labels are a subset of that Runner's labels, and several Runner CRs in the same org can all match the same job. KEDA ignores this, and its Forgejo scaler simply returns `len(jobList)`, running jobs included ([KEDA forgejo_runner_scaler.go](https://github.com/kedacore/keda/blob/main/pkg/scalers/forgejo_runner_scaler.go)). The operator can do better because it sees every Runner CR. Per org, it should assign each queued job to exactly one matching CR: the one with the smallest matching label set, with ties broken by name. Jobs that match no CR should produce a condition or event, the operator-side version of the forge UI's "No matching online runner" message, which neither forge stores ([Gitea view.go](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/web/repo/actions/view.go)).

## Ephemeral one-job Pods fit both forges, with different mechanics

Ephemeral runners are the right mode, and they also solve the scale-down problem. Once a pod can never take a second job, the only pods the operator ever deletes are ones that have not picked up work. Finished pods remove themselves, which is the lesson from ARC, whose EphemeralRunnerSet skips any runner where `HasJob()` is true and deletes only after the service confirms ([ARC controller](https://raw.githubusercontent.com/actions/actions-runner-controller/master/controllers/actions.github.com/ephemeralrunnerset_controller.go)). The alternatives are weaker. A StatefulSet "would terminate web-2 first" regardless of load ([StatefulSet](https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/)). Pod-deletion-cost on a Deployment is "best-effort" and should not be updated "based on a metric value" ([ReplicaSet](https://kubernetes.io/docs/concepts/workloads/controllers/replicaset/)). Ephemerality also hardens security. A job running in host mode can read its runner's token, and an ephemeral token becomes useless after one job ([Forgejo PR #9962](https://codeberg.org/forgejo/forgejo/pulls/9962)). Gitea's own docs present ephemeral runners as the way to run org-wide runners without trusting every user ([Gitea act runner docs](https://docs.gitea.com/1.23/usage/actions/act-runner)).

**On Gitea**, the server has enforced ephemeral runners since 1.24 (PR #33570). `PickTask` refuses a second task, and the runner row is deleted when the task finishes, with a cleanup cron for stragglers since 1.25 ([PR #33570](https://github.com/go-gitea/gitea/pull/33570); [PR #34447](https://github.com/go-gitea/gitea/pull/34447)). The runner image's entrypoint turns `GITEA_RUNNER_EPHEMERAL=1` into `register --ephemeral`. It accepts the token from `GITEA_RUNNER_REGISTRATION_TOKEN_FILE`, and an ephemeral registration runs exactly one job and exits ([run.sh](https://gitea.com/gitea/runner/src/branch/main/scripts/run.sh); [daemon.go](https://gitea.com/gitea/runner/src/branch/main/internal/app/cmd/daemon.go)). The operator's act_runner 0.6.1 already supports this. Gitea has no endpoint to create a runner directly, and nothing like `generate-jitconfig` ([Gitea swagger](https://github.com/go-gitea/gitea/blob/main/templates/swagger/v1-swagger.generated.json)). Each pod therefore registers itself, using the org's **reusable** registration token mounted as a file, which means that token is present in every runner pod. Gitea also has no handle-binding, so any ephemeral pod can take any job its labels match. Per-CR job assignment, as described above, keeps those races limited to over-provisioning rather than wrong placement. The registration has to live in an emptyDir on a Pod with `restartPolicy: Never`. If a container restart reuses a spent `.runner` file, the runner fails on every restart; Gitea had to revert a 401 change in 28.1 for exactly this reason ([PR #39599](https://github.com/go-gitea/gitea/pull/39599)).

**On Forgejo** (v15 or later), the flow is cleaner. The operator calls `POST /orgs/{org}/actions/runners {"name":…, "ephemeral":true}` and receives `{id, uuid, token}`. It puts the token in a per-pod Secret and starts `forgejo-runner one-job --uuid … --token-url file:///… --handle <job handle> --wait` ([Codeberg swagger](https://codeberg.org/swagger.v1.json); [Forgejo registration docs](https://forgejo.org/docs/latest/admin/actions/registration/)). `--handle` binds the pod to one specific job attempt, which removes label races entirely. `--wait` covers jobs that show as waiting but are held by a concurrency group. forgejo-runner's `daemon` refuses ephemeral connections, so `one-job` is the only option ([forgejo/runner daemon.go](https://code.forgejo.org/forgejo/runner/raw/branch/main/internal/app/cmd/daemon.go); [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)). The pod never holds a registration token. The flow also replaces the `GET …/registration-token` call the operator uses today, which Forgejo deprecated in v15 ([api.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/api.go)). Handle-binding has one downside: pre-warming is impossible, because no handle exists before the job does. On Forgejo, `minIdle` should therefore be fixed at 0 in ephemeral mode.

Both forges leave gaps the operator must cover. A pod killed mid-job leaves its task running until Gitea's `ZOMBIE_TASK_TIMEOUT` (default 10 min) fails it, and the job is not retried ([modules/setting/actions.go](https://github.com/go-gitea/gitea/blob/main/modules/setting/actions.go)). An ephemeral runner that registered but never got a job is not deleted by either forge, and Forgejo's deletes are soft ([cleanup.go](https://github.com/go-gitea/gitea/blob/main/services/actions/cleanup.go); [forgejo-actions-feature-requests#109](https://code.forgejo.org/forgejo/forgejo-actions-feature-requests/issues/109)). The operator's existing pruning of offline registrations remains necessary. For ephemeral mode it should also delete runners whose Pod no longer exists.

The main cost is cold start. Each new pod starts with an empty dockerd store and pulls every job image again. The upstream example says outright that with an ephemeral data root "every job re-pulls its images" ([statefulset-dind.yaml](https://gitea.com/gitea/runner/src/branch/main/examples/kubernetes/statefulset-dind.yaml)). No measured cold-start figures exist. The mitigations are a dockerd `--registry-mirror` pointing at an in-cluster pull-through cache and an external `actions/cache` server, both of which belong in docs. Keep the persistent StatefulSet mode for anyone who prefers a warm cache to isolation.

## Runner images have drifted, and cross-forge runners are a gamble

The operator pins software that upstream has moved past. Gitea switched to v28.x (v28.4.0, 2026-11-15) after 1.27.3. act_runner was renamed `gitea/runner`, and its version went from 0.6.1 through v1.0.0 to **v6.1.0** in seven months ([Gitea releases](https://github.com/go-gitea/gitea/releases); [gitea/runner releases](https://gitea.com/gitea/runner/releases)). gitea/runner v6.0.0 requires Gitea ≥ 1.26.2 and removed `builtin:checkout`, and v5.0.0 needs Git 2.34.1 on PATH ([v6.0.0](https://gitea.com/gitea/runner/releases/tag/v6.0.0); [v5.0.0](https://gitea.com/gitea/runner/releases/tag/v5.0.0)). The operator's default Gitea 1.27.3 meets that floor, so the Gitea path should move to `gitea/runner:6.x`. Anyone pinning an older `spec.image` needs a documented minimum. v4.1.0 also added a native Kubernetes backend (`kubernetes://<image>` labels, one Pod per job, no Docker daemon), but it does not support Docker actions or `docker://` steps ([docs/kubernetes.md](https://gitea.com/gitea/runner/src/branch/main/docs/kubernetes.md)). That is a promising later option for removing privileged dind on Gitea, not a default.

Registration endpoints are changing on both forges. Gitea PR #36801 "Remove API registration-token" merged in March 2026 ([PR #36801](https://github.com/go-gitea/gitea/pull/36801)), yet the current swagger still lists `POST …/actions/runners/registration-token`. The likely reading is that the old GET form was removed and POST kept, which matches the operator's existing POST-then-GET fallback. This needs a check against Gitea 28. Gitea v28.2.0 also tightened runner-management routes to repo owners and site admins, and a scoped "dynamic runner token" is only a proposal so far ([issue #40193](https://github.com/go-gitea/gitea/issues/40193)). On Forgejo, `GET registration-token` and `forgejo-runner register` are deprecated, and `POST /actions/runners` replaces both ([Forgejo registration docs](https://forgejo.org/docs/latest/admin/actions/registration/)).

Running act_runner on Forgejo is an open question. Forgejo reports its Gitea-compatibility version as frozen at **1.22** ([Codeberg swagger](https://codeberg.org/swagger.v1.json)), while gitea/runner v6 expects 1.26.2 behaviour. Its version check only logs a message when `Declare` is unimplemented, so it might degrade rather than fail, but that is unverified. No source tests gitea/runner 5.x or 6.x against Forgejo 17, or forgejo-runner against Gitea 28. Forgejo's docs say only that other runners work "as long as they can connect … using the same protocol" ([Forgejo runner installation](https://forgejo.org/docs/latest/admin/actions/runner-installation/)). Whatever works today with 0.6.1 on Forgejo is not a contract. The Forgejo ephemeral flow (REST-created runner, `one-job --handle`, `token_url`) exists only in forgejo-runner. The recommendation is therefore **gitea/runner v6.x for Gitea and forgejo-runner v13.x for Forgejo 17**, or v12.x for anyone pinned to Forgejo v15 LTS ([forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)). This is the operator's first forge-specific runner code, and forgejo-runner's config format (`server.connections.<name>: {url, uuid, token|token_url}`) differs from act_runner's, so `spec.config` has to be documented per forge.

## KEDA is optional for Forgejo and missing for Gitea

KEDA has a `forgejo-runner` scaler (v2.18+, community maintained), and its only documented example is a ScaledJob running `one-job` ([KEDA Forgejo scaler](https://keda.sh/docs/2.21/scalers/forgejo/)). The scaler has four weaknesses. It counts running jobs as well as waiting ones. It hard-codes the deprecated `/api/v1/admin/runners/jobs` admin path. It keeps a PAT in a TriggerAuthentication. It cannot use `--handle`, because KEDA launches generic Jobs. **KEDA has no Gitea scaler**, so issue #754's metrics-api route would mean the operator serving a metrics endpoint for KEDA to read back. At that point the operator has already done the hard part (counting, label assignment) and only hands off the easy part. Requiring KEDA would add an operator, CRDs and webhooks to a project that deliberately ships self-contained (the Cilium model). The community projects are all single-maintainer tools with no significant adoption: bapung's gitea-runner-operator, fj-bellows and forgejo-autoscale-runner ([bapung README](https://gitea.taile191c7.ts.net/bapung/gitea-runner-operator/raw/branch/helm-charts/README.md)). Their design matches this recommendation, though: poll the queue and create a Job per match whose pod registers ephemerally.

KEDA and HPA still have a role. The operator can expose the `/scale` subresource (`specReplicasPath: .spec.replicas`, `statusReplicasPath`, and `labelSelectorPath` pointing to a new `.status.selector` string, which HPA requires). That lets users scale the **persistent** mode with `kubectl scale`, HPA or a KEDA ScaledObject ([CRD scale subresource](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/)). Once the drain fixes from the first section are in, that path is safe but slow: a busy top ordinal blocks scale-down. It is not idle-aware, and the docs should say so. The built-in autoscaler and an external HPA must never both own replicas. Enforce that with a CEL rule.

### Proposed CRD shape

```yaml
apiVersion: hyperspike.io/v1
kind: Runner
spec:
  # existing: labels, rootless, userNamespaces, storage, resources, daemonResources, config
  mode: Persistent            # Persistent (today, StatefulSet) | Ephemeral (one Pod per job)
  replicas: 2                 # Persistent only; CEL rejects it with mode: Ephemeral
  shutdownTimeout: 1h         # drives runner.shutdown_timeout and terminationGracePeriodSeconds
  autoscaling:                # Ephemeral only
    maxRunners: 10            # hard cap on concurrent Pods for this CR
    minIdle: 0                # Gitea only: pre-registered warm pods; forced to 0 on Forgejo (handle-bound)
    pollInterval: 20s         # forge queue poll (shared per Gitea+org)
    idleTimeout: 5m           # reap unused ephemeral pods (Gitea warm pool) after this
status:
  replicas: 2                 # /scale statusReplicasPath
  selector: "app=runner,…"    # /scale labelSelectorPath
  queuedJobs: 3               # jobs assigned to this CR by the label-assignment pass
  activeRunners: 2
  idleRunners: 0
  conditions: [Ready, Scaling, JobsUnmatched]
```

Gate `mode: Ephemeral` on forge capability, Gitea ≥ 1.24 or Forgejo ≥ v15. Report an unsupported combination through a `Ready=False` condition rather than failing silently. Per-replica PVCs disappear in ephemeral mode, where registration lives in an emptyDir on Gitea and a Secret on Forgejo, so `storage` applies only to persistent mode, or later to a shared cache. The reconcile loop should compute `toCreate = min(maxRunners − livePods, assignedQueued + minIdle − unassignedPods)`. It should create Pods immediately, never delete a Pod that has a job (on Gitea, `runner_name` on an in-progress job; on Forgejo, any handle-bound Pod), and reap only pods that have stayed unassigned past `idleTimeout` with no matching queued work. Forgejo pods whose `one-job` returned "no task" exit on their own ([forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)).

## Conclusion

The issue asked whether to use KEDA or the operator's own polling, but the research points to a different decision: whether runners are a replica count or a function of the queue. Treating them as a replica count makes every scaler, HPA or KEDA alike, inherit the StatefulSet's blind ordinal deletion and the current pods' cancel-on-SIGTERM behaviour. Ephemeral pods remove the scale-down problem rather than mitigating it. The operator is the only component that sees every Runner CR in an org, so it is also the only place where exclusive per-CR job assignment, and therefore accurate counts, can live. The drain fix is worth shipping on its own: it already stops config rolls and node drains from failing CI on the existing StatefulSet. Forgejo is the better-served forge, with handle-binding, REST-minted single-use credentials and a server-side label filter. On Gitea, the operator has to make up for the missing pieces with client-side label matching and a shared registration token.

### Phased plan for #754

```markdown
Runner autoscaling (#754 item 4) — phased plan

Phase 0 — fix(runner): drain-safe runner pods (prerequisite; ship on its own)
- Add spec.shutdownTimeout (default ~1h); render runner.shutdown_timeout; set
  terminationGracePeriodSeconds = shutdownTimeout + 60s.
- Move privileged dind to a native sidecar (initContainers, restartPolicy: Always,
  startupProbe `docker info`); K8s >= 1.33 (stable). Document the minimum.
- Rootless: make the entrypoint forward SIGTERM to the runner and keep dockerd alive until it exits.
- Docs: drains/upgrades now wait up to shutdownTimeout per busy runner.

Phase 1 — feat(runner): per-forge runner images
- Gitea: gitea/act_runner:0.6.1 -> gitea/runner:6.x (needs Gitea >= 1.26.2; Git on PATH;
  builtin:checkout removed). Verify registration-token POST on Gitea 28.
- Forgejo: forgejo-runner 13.x (12.x for v15 LTS); register via POST /orgs/{org}/actions/runners
  instead of deprecated GET registration-token; translate config to server.connections.
- Branch on isForgejo; docs for spec.config per forge.

Phase 2 — feat(runner): queue observation (no scaling yet)
- One poller per Gitea CR+org (RequeueAfter ~20s): Gitea /orgs/{org}/actions/jobs?status=queued
  (paginate, client-side label subset); Forgejo /orgs/{org}/actions/runners/jobs (status==waiting).
- Assign each queued job to exactly one matching Runner CR (smallest label superset, then name).
- status.queuedJobs, JobsUnmatched condition/event, operator metric
  gitea_operator_runner_queued_jobs{runner}.

Phase 3 — feat(runner): mode: Ephemeral with autoscaling
- Operator-owned Pods (restartPolicy: Never, native dind sidecar, emptyDir, no PVC).
- Gitea: GITEA_RUNNER_EPHEMERAL=1, registration token via *_FILE Secret, runner name = Pod name;
  optional minIdle warm pool; never delete a Pod whose name is runner_name of an in-progress job.
- Forgejo (>= v15): POST ephemeral runner -> per-Pod Secret -> one-job --handle --wait --token-url;
  minIdle forced 0.
- maxRunners cap, idleTimeout reaping, prune runners whose Pod is gone; CEL: replicas XOR Ephemeral.
- Docs: docs/resources runner guide (modes, cold start, registry mirror, cache server).

Phase 4 — feat(runner): webhook trigger (latency)
- Gitea workflow_job (action=queued), Forgejo v17 workflow_job_waiting -> immediate reconcile;
  polling stays source of truth.

Phase 5 — optional
- /scale subresource (status.selector) for Persistent mode, documented as drain-safe, not idle-aware.
- Evaluate gitea/runner kubernetes:// backend (no dind) and Forgejo's v1alpha plugin backend.
- Docs recipe: KEDA forgejo-runner ScaledJob for users who already run KEDA.
```

### Open questions to settle by experiment

The following need experiments on the minikube kvm2 environment, and none is answered by the sources:

| Question | Why it matters |
|---|---|
| Does act_runner 0.6.1 or gitea/runner 6.x work against Forgejo 17, including `register --ephemeral`? | Decides whether Phase 1 must split images or can defer |
| Does Gitea 28 still serve `POST …/runners/registration-token` to the operator's token after PR #36801 and v28.2's owner/admin tightening? | Gitea registration path |
| What does Gitea's `DELETE /runners/{id}` do to a busy runner? | Whether the operator has an ARC-style "remove only if idle" guard |
| Has gitea/runner PR #1287 (spent-registration restart fix) shipped in a tagged release? | Ephemeral pod restart safety on Gitea |
| How long does a dind ephemeral pod take from creation to job start, with and without a registry mirror? | Sets expectations and the value of `minIdle` |
| Does the rootless dind image exit cleanly when the runner exits, and does it honour `--registry-mirror`? | Rootless ephemeral mode |
| What are Forgejo's zombie/endless task timeouts, and do Gitea system webhooks fire `workflow_job` for all repos? | Failure handling, Phase 4 scope |
| Does Forgejo's `waiting` include concurrency-held jobs (making `--wait` mandatory), and does `one-job` without a handle race in practice? | Forgejo pod lifecycle |
| Which forge token scope does the operator need for queue reads and runner creation at org scope (org owner vs site admin)? | RBAC and docs |
