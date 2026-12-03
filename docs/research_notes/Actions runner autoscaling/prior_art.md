# Prior art: autoscaling Gitea/Forgejo Actions runners

Research date: 2026-12-03. About 17 tool calls. Some sites could not be fetched (403s, or a self-hosted site that refused the connection). Those items are listed under Gaps.

## KEDA: is there a Gitea or Forgejo scaler?

### Takeaway
Yes for Forgejo, no for Gitea. KEDA has shipped a `forgejo-runner` trigger since **v2.18**, and it is documented through v2.21. It counts the jobs returned by Forgejo's `.../actions/runners/jobs` endpoint for a set of labels. The documented example is a ScaledJob that runs `forgejo-runner one-job`. I found no Gitea scaler. Gitea 1.25+ seems to expose a similar jobs API, so the Forgejo trigger *may* work against Gitea, but nobody has verified that.

### Cited Findings
- **Trigger type `forgejo-runner`, "Availability: v2.18+".** It "scales based on the amount of jobs pending in given runner labels". The docs pages exist for 2.18, 2.19, 2.20 and 2.21. — [KEDA 2.21 Forgejo scaler](https://keda.sh/docs/2.21/scalers/forgejo/); [2.18](https://keda.sh/docs/2.18/scalers/forgejo/)
- **Metadata fields:**
  - `name` (required): the registered runner name.
  - `address` (required): the Forgejo URL.
  - `labels` (required): comma-separated.
  - Scope, one of: `global` (default `"true"`), `owner`, `owner`+`repo`, or `org`. The `org` field is mentioned in the prose but missing from the parameter table.
  - If no scope is set, the scaler counts the jobs of the user who owns the token.
  - Auth is a `token` (PAT) supplied through a TriggerAuthentication `secretTargetRef`.
  - Docs bug: the example sets both `global: "true"` and `owner`, which the parameter table says are mutually exclusive.
  - [KEDA 2.21 Forgejo scaler](https://keda.sh/docs/2.21/scalers/forgejo/)
- **The only documented example is a ScaledJob.**
  - Settings: `minReplicaCount: 0`, `maxReplicaCount: 20`, `pollingInterval: 30`.
  - The job runs the forgejo runner image (6.3.1) with `one-job` and a DinD sidecar.
  - The docs ask for a runner release newer than 6.1.
  - There is no ScaledObject example, although KEDA triggers generally work with both.
  - [KEDA 2.21 Forgejo scaler](https://keda.sh/docs/2.21/scalers/forgejo/)
- **Polled endpoints, from the scaler source.** All are `GET` with the header `Authorization: token <Token>`:
  - repo scope: `/api/v1/repos/{owner}/{repo}/actions/runners/jobs`
  - org scope: `/api/v1/orgs/{org}/actions/runners/jobs`
  - global scope: `/api/v1/admin/runners/jobs`
  - user scope: `/api/v1/user/actions/runners/jobs`

  Each URL gets `?labels=<labels>` appended. The labels are not URL-escaped.
  - The metric is `len(jobList)`, with no client-side filtering by status. The trigger is active when that count is above 0.
  - Precedence when several scopes are set: repo, then org, then global, then user.
  - [kedacore/keda pkg/scalers/forgejo_runner_scaler.go](https://raw.githubusercontent.com/kedacore/keda/main/pkg/scalers/forgejo_runner_scaler.go)
- **No Gitea scaler.** Searching for KEDA plus Gitea turned up only the `github-runner` and `forgejo` scalers. — [search result: KEDA github-runner scaler](https://keda.sh/docs/2.20/scalers/github-runner/)
- **A `metrics-api` adapter exists as a workaround.** `forgejo-keda-adapter` (carverauto) converts Forgejo runner jobs into a single number for KEDA's `metrics-api` scaler. According to the search snippet, the author says it "currently works best for a single runner pool". I could not fetch the site. — [code.carverauto.dev/carverauto/forgejo-keda-adapter](https://code.carverauto.dev/carverauto/forgejo-keda-adapter)
- **The GitHub analogue is the `github-runner` scaler.** It queries the GitHub API for queued jobs in the listed repos, filters them by label, and scales on queue length. — [KEDA github-runner scaler](https://keda.sh/docs/2.20/scalers/github-runner/)

### Inferences
- **Gitea compatibility is plausible, not proven.** bapung's gitea-runner-operator polls Gitea for queued jobs by scope and labels and requires Gitea >= 1.25, which suggests Gitea has an equivalent `/actions/runners/jobs` endpoint. If the path and response shape match Forgejo's, the KEDA `forgejo-runner` trigger may work against Gitea 1.27 unchanged. This needs testing.
- **The count is a coarse signal.** `len(jobList)` comes from an endpoint that returns "active jobs (ready to run, or running)" (aahlenst, below). With a ScaledObject, running jobs inflate the count. That is fine for ScaledJob semantics but not for steady-state replicas.
- **Fit for this operator.** It could create KEDA ScaledJob/ScaledObject objects when KEDA is installed. However, polling the same endpoint itself in the `Runner` reconciler avoids a hard dependency on KEDA and avoids keeping a PAT in a TriggerAuthentication.

### Gaps
- The exact KEDA 2.18 release date, and the PR that added the scaler. Not fetched.
- Whether the trigger has been tested against Gitea. No source found.
- No license check was needed for KEDA: it is Apache-2.0, a CNCF graduated project. This comes from general knowledge, not fetched this session.

## Community projects, official charts and forge-side plans

### Takeaway
The ecosystem is young and fragmented. There are several small autoscalers, but no project with significant adoption. The most important upstream developments are:
- **Forgejo** has a documented autoscaling API set (job queue, ephemeral runner registration, `one-job --handle --wait`) as of Forgejo 15 / runner 12.8. It merged an experimental gRPC v1alpha backend-plugin interface (Aug 2026) as its route to Kubernetes-native execution.
- **Gitea** has ephemeral runners (act_runner >= 0.2.12) and points to the `workflow_job` webhook for autoscaling.

The official Gitea chart (`gitea-charts/actions`) is a static StatefulSet with DinD.

### Cited Findings
**Forgejo upstream: APIs and guidance.** The source is a blog post by Andreas Ahlenstorf, a Forgejo runner maintainer, dated 2026-04-12. It requires Forgejo 15.0 and Runner 12.8+.
- An external autoscaler must watch the queue, create runners, launch `forgejo-runner one-job`, and remove runners that are no longer needed. — [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **Endpoints**, under `/api/v1` in admin, org, repo and user scopes:
  - `GET .../actions/runners/jobs` returns active jobs, meaning ready or running. A label filter must include *all* the `runs_on` labels.
  - Each job has an `id`, an `attempt`, and a `handle` that identifies one run attempt.
  - `POST .../actions/runners` with `"ephemeral":true` registers a runner and returns its `id`, `uuid` and `token`.
  - `GET` and `DELETE .../actions/runners/{id}` read or remove a runner. Adding `visible=false` to the list call restricts it to the current scope.
  - [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **`one-job`.**
  - It is "purpose-built for autoscaling" and is the only command that supports ephemeral mode; `daemon` refuses ephemeral mode.
  - `--handle` binds the runner to a specific job attempt, which avoids races such as a `[debian]` runner taking a `[debian,gpu]` job. This only works if every runner in the scope uses `--handle`.
  - `--wait` keeps polling until the job becomes runnable, for example while it is held by a concurrency group.
  - Pre-warming is possible, but the runner can only start once the handle exists.
  - [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **Why ephemeral runners.** In host mode a job can read the runner token. A persistent token lets an attacker pull jobs and secrets from other repositories; an ephemeral token limits the damage to one job. — [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **Known gaps as of April 2026:**
  - There are no workflow_run/job webhooks yet; the PR was "close to the finish line".
  - Deleted runners are only soft-deleted.
  - A `waiting` job may still be blocked by a concurrency group; a `ready` status is proposed.
  - Tokens have no fine-grained scope like `write:repository:runners`, and there are no org tokens, only PATs.
  - There are no queue metrics.
  - [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **Rejected ideas:**
  - JIT config was rejected because it couples the runner to Forgejo, and Forgejo does not know the runner's label config.
  - Native Kubernetes in core was not adopted; the project is "investigating a plug-in interface for back-ends" instead.
  - [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **Forgejo runner PR #1472**, "Kubernetes backend for native pod-based job execution", by eleboucher.
  - Opened 2026-04-03 and **closed unmerged** on 2026-08-16. A plugin interface (#1500) was adopted instead.
  - Design: one Pod per job, with steps run via `kubectl exec`. Services run as sidecars on localhost. A label maps to a PodSpec template, for example `ubuntu-latest:k8spod:///config/podspec.yaml`.
  - Limits: `docker://` actions need a DinD sidecar, and image ENV cannot be read ahead of time.
  - Maintainers (mfenniak) want the maintenance burden of extra backends to sit outside the project.
  - The author kept a fork and opened forgejo-actions-feature-requests#107.
  - [Forgejo runner PR #1472](https://code.forgejo.org/forgejo/runner/pulls/1472)
- **Forgejo runner PR #1500**, "experimental gRPC v1alpha plugin backend support".
  - **Merged 2026-08-16.**
  - It covers plugin lifecycle, start/stop of job containers, remote exec, and copying files into containers.
  - Plugins are configured by address (for example a Unix socket) and options under `plugins:`.
  - It is explicitly "subject to change with no stability guarantees", and the team has not committed to keeping the feature permanently.
  - Its stated targets include Firecracker, QEMU, nspawn and Kubernetes pods.
  - [Forgejo runner PR #1500](https://code.forgejo.org/forgejo/runner/pulls/1500)
- **Firecracker backend prototype**: Forgejo runner PR #1382, mentioned in the aahlenst blog. — [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)

**Gitea upstream:**
- Ephemeral runners need **act_runner >= 0.2.12** and are registered with `--ephemeral`. They handle one job and exit.
- The docs say: "To automate the registration and startup of new runners when a job is queued, use the workflow_job webhook".
- The docs frame ephemeral runners as hardening for org- and instance-wide runners.
- [Gitea runner docs (search snippet)](https://docs.gitea.com/runner/next). Fetching the page returned a 404.
- An act_runner commit adds `GITEA_RUNNER_EPHEMERAL=1` and `GITEA_RUNNER_ONCE=1` environment variables. An earlier commit notes that "removing a runner and failing a job seems not possible at the current API level". These come from commit messages only. — [act_runner mirror commits](https://gitea.psi.ch/gitea/act_runner/commits/branch/main?page=1)
- **`gitea-charts/actions`** (repo gitea/helm-actions) deploys act_runner as a **StatefulSet with a DinD sidecar**:
  - The token comes from a Secret.
  - `statefulset.dind.rootless` is optional.
  - Image tags vary by fork; act_runner 0.2.13 and 0.3.1 have been seen.
  - There is no autoscaling.
  - [gitea/helm-actions](https://gitea.com/gitea/helm-actions/src/); [fork README](https://gitea.com/jtatum/helm-actions)
- **Official act_runner Kubernetes examples** are static Deployments. One uses privileged DinD, one rootless DinD. — [act_runner examples/kubernetes](https://gitea.psi.ch/gitea/act_runner/src/branch/main/examples/kubernetes/rootless-docker.yaml)
- **A Gitea forum thread asked for pod-per-job execution instead of DinD.** The replies only suggested raising task capacity. — [discourse.gitea.io "Parallel action runners?"](https://discourse.gitea.io/t/parallel-action-runners/7192)

**Community autoscalers and controllers:**
- **bapung/gitea-runner-operator**, MIT license.
  - CRD `RunnerGroup` (`gitea.bpg.pw/v1alpha1`). Fields: `giteaURL`, `scope` (global, org, user, repo), `labels`, `maxActiveRunners`, and Secret refs for `registrationToken` and `authToken`.
  - It polls the Gitea API for queued jobs. On a match below the maximum, it creates a Kubernetes **Job** whose pod registers act_runner as ephemeral, runs one job, and exits.
  - Requirements: Gitea >= 1.25, Kubernetes >= 1.23.
  - DinD needs `privileged: true`, and the README reports trouble getting `docker` working.
  - The repository is hosted on a personal tailnet, which suggests a small hobby project.
  - [README](https://gitea.taile191c7.ts.net/bapung/gitea-runner-operator/raw/branch/helm-charts/README.md)
- **rustunit/gitea-ci-autoscaler** works at the node level, not the pod level.
  - It adds and removes **Hetzner Cloud nodes** based on Gitea CI demand.
  - It polls the Gitea API every 5s by default, with a default maximum of 5 nodes.
  - Runner pods are labelled `app=gitea-actions-runner` and pinned with a nodeSelector `node-role=ci-runner`. It needs a ClusterRole.
  - Source: search snippet; the page returned 403. — [ecosyste.ms entry](https://awesome.ecosyste.ms/projects/github.com%2Frustunit%2Fgitea-ci-autoscaler)
- **benoitc/forgejo-autoscale-runner** (Codeberg) provisions **cloud VMs** on demand.
  - Per the search snippet, its README says it is "live-validated end to end against Forgejo 15 + forgejo-runner 12.11.1".
  - Recent commits cover pool isolation and lifecycle.
  - [codeberg.org/benoitc/forgejo-autoscale-runner](https://codeberg.org/benoitc/forgejo-autoscale-runner)
- **fj-bellows** (Docker Hub `henrystern/fj-bellows`) requires Forgejo >= 15.0 and forgejo-runner > 12.5 for ephemeral `one-job` registration. Source: search snippet only. — [hub.docker.com/r/henrystern/fj-bellows](https://hub.docker.com/r/henrystern/fj-bellows)
- **devthefuture/forgejo-runner-autoscaler** is a Docker Hub image. I found no details. — [hub.docker.com](https://hub.docker.com/r/devthefuture/forgejo-runner-autoscaler)
- **jkline/forgejo-runner** is a Helm chart on Codeberg.
  - It is based on a code.forgejo.org chart and targets codeberg.org by default.
  - It exposes **HPA** settings, including scale-down behaviour. That is CPU or metric HPA, not queue-aware.
  - [codeberg.org/jkline/forgejo-runner](https://codeberg.org/jkline/forgejo-runner)
- **scovillo/codeberg-kubernetes-runner** runs Forgejo Runner 13.1.0 on Kubernetes with DinD. It has no autoscaling. — [codeberg.org/scovillo/codeberg-kubernetes-runner](https://codeberg.org/scovillo/codeberg-kubernetes-runner)
- **Kubernetes-native runner prototype** by Erwan Leboucher, hosted at git.erwanleboucher.dev. This is the fork behind PR #1472. — [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **aahlenst/autoscaling-example** on Codeberg is an example repository. — [issue #1](https://codeberg.org/aahlenst/autoscaling-example/issues/1)

### Inferences
- **No project is mature enough to adopt as a dependency.** Each one is a single-maintainer tool. The reusable assets are the *upstream APIs*: the jobs list, ephemeral registration, and `one-job --handle`.
- **A design that serves both forges:**
  1. The `Runner` reconciler polls `.../actions/runners/jobs` per scope and labels.
  2. For each new job, it creates a Kubernetes Job or Pod running an ephemeral runner. On Forgejo that runner should use `one-job --handle`.
  3. On Gitea, `act_runner` with `--ephemeral` (and possibly `GITEA_RUNNER_ONCE`) is the equivalent.
- **Forgejo's `--handle` is the race-avoidance primitive** that ARC gets from JIT config. Gitea has no equivalent I found, so Gitea ephemeral runners can pick up any job matching their labels.
- **The operator is already in the pod, which helps.** anvil runs in the forge pod and talks to the database, so it can register runners or read queue state. That avoids the PAT-scope problem the blog notes, though it couples the operator to the forge schema.

### Gaps
- Stars, last-release dates and licenses for rustunit, benoitc, fj-bellows, devthefuture and carverauto. The pages returned 403 or refused the connection, or I did not fetch them.
- Whether Forgejo workflow_job webhooks have merged since April 2026, and which forgejo-runner release first shipped the #1500 plugin interface.
- Whether the Forgejo upstream Helm chart (code.forgejo.org) and a Forgejo 17-era runner support autoscaling. Not checked.
- The exact Gitea version that added `/actions/runners/jobs`, and whether Gitea supports `workflow_job` webhooks in 1.27. The 1.25 figure is inferred from bapung's stated requirement.
- I found no Kubernetes backend or plugin interface for Gitea's act_runner.

## GitHub actions-runner-controller (ARC) runner scale sets

### Takeaway
ARC's scale-set mode has four parts:
- A per-scale-set **listener pod** that holds an HTTPS long poll to GitHub.
- An **EphemeralRunnerSet** whose replica count the listener patches.
- **EphemeralRunner** pods, each registered with a single-use **JIT config**.
- Deletion only after the runner has finished and GitHub confirms it can be deleted.

The transferable lessons:
- Use event-driven, server-side assignment rather than counting.
- Create one ephemeral pod per job.
- Never shrink a pool by deleting arbitrary pods. Only reap runners that are finished or idle-and-unassigned.

### Cited Findings
- The listener runs in its own pod, created by the AutoScalingListener controller. It "stays idle until it receives a `Job Available` message".
- When it can scale, it acknowledges the message and patches the EphemeralRunnerSet's desired replicas, using a ServiceAccount and Role.
- [GitHub Docs: ARC](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller)
- The EphemeralRunner controller "requests a Just-in-Time (JIT) configuration token to register these runners". The runner uses that token, then opens its own long poll for job details.
- Failed pods are retried up to 5 times. GitHub unassigns a job if no runner accepts it within 24h.
- [GitHub Docs: ARC](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller)
- **Scale-down.** After a job completes, the controller "checks with the GitHub Actions Service to see if runner can be deleted", and only then deletes it. The docs do not detail anything beyond this. — [GitHub Docs: ARC](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller)
- **Container modes:**
  - `dind`.
  - `kubernetes`: the runner image includes runner-container-hooks under `/home/runner/k8s`, and the chart creates a kube-mode Role and ServiceAccount, so job containers become separate pods.
  - [GitHub Docs: ARC](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller)
- **Forgejo rejected JIT config** for the runner because of coupling. Its `--handle` is the partial substitute. — [aahlenst blog](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- **GitHub's original autoscaling primitives** were ephemeral runners plus the `workflow_job` webhook, introduced 2021-09-20. Gitea's docs copy this pattern. — [GitHub changelog](https://github.blog/changelog/2021-09-20-github-actions-ephemeral-self-hosted-runners-new-webhooks-for-auto-scaling/)

### Inferences
- **Lessons that transfer to the operator:**
  1. Separate "desired count" from "runner pods". The ARC pattern is a reconciler-owned set of ephemeral pods, never `kubectl scale` on a StatefulSet. Scaling down a StatefulSet kills the highest ordinal even if it is busy.
  2. Delete runners only after their process exits, or after an API check shows they are idle and unassigned. With ephemeral one-job runners this is automatic: the pod completes.
  3. Bound the work with retries and a maximum.
  4. Garbage-collect registered-but-unused runners. Forgejo soft-deletes them, so `DELETE` stale ones.
- **The listener long poll has no Gitea/Forgejo equivalent.** The closest are polling the jobs API or, where available, `workflow_job` webhooks.
- **ARC's code is Apache-2.0 and Go/controller-runtime.** The license comes from general knowledge, not fetched here. Its EphemeralRunner and EphemeralRunnerSet controllers are a structural template for a `Runner` reconciler.

### Gaps
- ARC's current release and version as of Dec 2026, and its exact license file. Not fetched.

## GitLab Runner Kubernetes executor and the Woodpecker autoscaler

### Takeaway
- **GitLab's Kubernetes executor** creates **one pod per job**: a build container, a helper container (clone, cache, artifacts) and service sidecars on a shared localhost. The long-lived runner is only a dispatcher.
- **Woodpecker** has the same idea in its Kubernetes backend. Its separate autoscaler provisions *VM agents* by load.
- **act_runner has no such backend.** forgejo-runner could gain one through the experimental gRPC plugin interface (merged August 2026, v1alpha). The direct Kubernetes backend PR, modelled on GitLab and Woodpecker, was closed in favour of plugins.

### Cited Findings
- **GitLab:**
  - The runner creates one pod per job through the Kubernetes API, with `build`, `helper` and one container per service. Services share localhost and cannot reuse ports.
  - Stages: prepare (create pod), pre-build in the helper, build, post-build in the helper.
  - It needs `pods/exec` and `pods/attach` RBAC; attach is the default strategy.
  - `concurrent` caps parallel jobs. `poll_timeout` defaults to 180s and `poll_interval` to 3s.
  - [GitLab Kubernetes executor](https://docs.gitlab.com/runner/executors/kubernetes/)
- **Woodpecker autoscaler:**
  - Scales agents with min and max counts and a workflows-per-agent setting, on a reconcile interval.
  - Providers: DigitalOcean, OpenStack, Oracle (experimental); also mentioned are Hetzner, AWS, Scaleway, Linode and Vultr.
  - Idle teardown is billing-aware. Per-second billing uses an idle timeout. Hourly billing removes idle agents only in the last ~3 minutes of a paid hour, and busy agents "roll into the next paid hour".
  - Apache-2.0, 58 stars, 41 forks.
  - [woodpecker-ci/autoscaler](https://github.com/woodpecker-ci/autoscaler)
- **PR #1472 cited GitLab's Kubernetes executor and Woodpecker's Kubernetes backend as its models.** Its design mirrors GitLab's: pod per job, exec steps, service sidecars, and a PodSpec template per label. — [Forgejo runner PR #1472](https://code.forgejo.org/forgejo/runner/pulls/1472)
- **The forgejo-runner plugin interface** covers start/stop of job containers, exec, and copying files in. Kubernetes pods are a named target. — [Forgejo runner PR #1500](https://code.forgejo.org/forgejo/runner/pulls/1500)

### Inferences
- **Near term for this operator**, keeping act_runner and forgejo-runner as-is, means a Job per queued job with an ephemeral runner plus DinD, or rootless DinD, sidecar. This is the KEDA ScaledJob and bapung model.
- **Pod-per-job without DinD:**
  - **Forgejo:** possible by shipping a Kubernetes plugin for the v1alpha gRPC interface, or by adopting Leboucher's. Expect protocol churn.
  - **Gitea:** would need an upstream act_runner change. I found no evidence of one.
- **Woodpecker's billing-aware idle teardown** matters only for node autoscaling. In-cluster, Cluster Autoscaler or Karpenter handles node scale-out once runner pods are pending.

### Gaps
- Woodpecker Kubernetes backend docs and the autoscaler's latest release date. Not fetched.
- GitLab exec-vs-attach details were in the truncated part of the page.
