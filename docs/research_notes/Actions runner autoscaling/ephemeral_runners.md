# Ephemeral (one-job) Actions runners for Gitea and Forgejo

Research date: 2026-12-03. Primary sources: go-gitea/gitea source and PRs (via `gh`), gitea.com/gitea/runner source and releases (cloned `main`), code.forgejo.org/forgejo/runner source and releases (cloned `main`), codeberg.org/forgejo/forgejo PRs and the live Codeberg swagger (Forgejo 17.0.0-121), forgejo.org docs.

**Version landscape correction (important for the report writer):**
- Gitea is no longer on 1.27.x. Gitea 1.27.0 shipped 2026-07-13 (last 1.27.3 on 2026-08-29), then Gitea switched to a new version scheme: v28.0.0 (2026-09-29) through v28.4.0 (2026-11-15, latest). Milestone 29.0.0 exists on main. — [go-gitea/gitea releases](https://github.com/go-gitea/gitea/releases)
- act_runner was renamed to **gitea/runner** (binary `gitea-runner`, image `gitea/runner`, e.g. `gitea/runner:latest-dind`). The operator's `gitea/act_runner:0.6.1` was released 2026-04-30; v1.0.0 followed on 2026-05-05 and the series is now at v6.1.0 (2026-11-27). — [gitea/runner releases](https://gitea.com/gitea/runner/releases); [gitea/runner README](https://gitea.com/gitea/runner/src/branch/main/README.md)
- Forgejo latest is v17.0.2 (2026-11-18); LTS v15.0.12; v18.0.0 is the next milestone. forgejo-runner latest is v13.3.0 (2026-12-01), with v12.13.3 (2026-12-02) still maintained for Forgejo v15 LTS. — [Forgejo releases](https://codeberg.org/forgejo/forgejo/releases); [forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)

## 1. Gitea runner (act_runner / gitea-runner): `--ephemeral`, `--once`, versions and behaviour

### Takeaway
Gitea supports server-enforced ephemeral runners since Gitea 1.24 (PR #33570, merged 2025-03-14) with act_runner 0.2.12+ (`register --ephemeral`); the operator's act_runner 0.6.1 already has the flag. An ephemeral runner gets exactly one task, the daemon exits after it, and Gitea deletes the runner row when the task finishes. There is also a weaker client-side `daemon --once`.

### Cited Findings
- Gitea PR #33570 "Feature: Ephemeral action runners", milestone 1.24.0, merged 2025-03-14; it hardens `PickTask` and pairs with the runner flag from act_runner PR #649. — [go-gitea/gitea#33570](https://github.com/go-gitea/gitea/pull/33570)
- act_runner PR #649 "ephemeral act runner" added the `--ephemeral` registration flag; Gitea docs state "act_runner 0.2.12+ required" and give `./act_runner register --ephemeral` (plus `--instance --token --name --labels` non-interactive). — [act_runner commit b1ae30dd (#649)](https://gitea.psi.ch/gitea/act_runner/src/commit/b1ae30dda8292b255ba8e6d230817e4ca949090d); [Gitea 1.23 act runner docs](https://docs.gitea.com/1.23/usage/actions/act-runner)
- Current runner flags (gitea/runner `main`): `register --ephemeral` = "Configure the runner to be ephemeral and only ever be able to pick a single job (stricter than --once)"; `daemon --once` = "Run one job then exit". — [gitea/runner cmd.go](https://gitea.com/gitea/runner/src/branch/main/internal/app/cmd/cmd.go)
- The Docker entrypoint maps env vars: `GITEA_RUNNER_EPHEMERAL` adds `--ephemeral` to `register`, `GITEA_RUNNER_ONCE` adds `--once` to `daemon`; it only registers when the `.runner` state file is missing/empty, and supports `GITEA_RUNNER_REGISTRATION_TOKEN_FILE` and `GITEA_MAX_REG_ATTEMPTS`. — [gitea/runner scripts/run.sh](https://gitea.com/gitea/runner/src/branch/main/scripts/run.sh)
- Daemon behaviour: `if daemArgs.Once || reg.Ephemeral { go poller.PollOnce(...) }` — an ephemeral registration automatically runs one job and exits, then deletes its spent `.runner` file ("removed the spent ephemeral registration"). If registering as ephemeral against a Gitea that doesn't support it, the runner logs "cannot register new runner as ephemeral upgrade Gitea to gain security, run-once will be used automatically". — [gitea/runner daemon.go](https://gitea.com/gitea/runner/src/branch/main/internal/app/cmd/daemon.go); [register.go](https://gitea.com/gitea/runner/src/branch/main/internal/app/cmd/register.go)
- Server enforcement (Gitea `main`): in `PickTask`, if the runner is ephemeral and already has any task, it returns no task while that task is waiting/running/blocked/cancelling; once finished, it deletes the runner and returns "runner has been removed". `models/actions/task.go` also deletes the ephemeral runner when its task is done. — [services/actions/task.go](https://github.com/go-gitea/gitea/blob/main/services/actions/task.go); [models/actions/task.go](https://github.com/go-gitea/gitea/blob/main/models/actions/task.go)
- Gitea PR #34447 "Fix ephemeral runner deletion" (1.25.0, merged 2025-05-20): deletes ephemeral runners once the task status is done, on repo deletion and user deletion; "if you see one the cron job takes care of it" (`CleanupEphemeralRunners`). — [go-gitea/gitea#34447](https://github.com/go-gitea/gitea/pull/34447); [services/actions/cleanup.go](https://github.com/go-gitea/gitea/blob/main/services/actions/cleanup.go)
- gitea/runner v4.1.0 (2026-10-01): "Clear consumed ephemeral registration state to prevent it from being reused (#1256)" and adds a Kubernetes backend (#1260). — [gitea/runner v4.1.0](https://gitea.com/gitea/runner/releases/tag/v4.1.0)
- Restart/compat gotcha: Gitea PR #39599 (28.1.0, 2026-10-05) reverted a change returning 401 for unregistered runners because gitea-runner v4.1.0 only recognized the old error, so "an ephemeral runner keeps its spent registration file and fails on every restart instead of registering again"; runner fix is gitea/runner PR #1287; the 401 change stays on main for v29. — [go-gitea/gitea#39599](https://github.com/go-gitea/gitea/pull/39599)
- Gitea PR #39725 (29.0.0, merged 2026-11-13) keeps `runner_name` on the task after ephemeral runner removal, because GARM ignored completed `workflow_job` webhooks without a name. — [go-gitea/gitea#39725](https://github.com/go-gitea/gitea/pull/39725)
- gitea/runner v6.0.0 (2026-11-11) requires Gitea 1.26.2+ (`MinGiteaVersion = "1.26.2"`) and removed `builtin:checkout`; v5.0.0 requires Git 2.34.1+ on PATH and expands `${NAME}` in config values. — [v6.0.0](https://gitea.com/gitea/runner/releases/tag/v6.0.0); [v5.0.0](https://gitea.com/gitea/runner/releases/tag/v5.0.0); [ver/version.go](https://gitea.com/gitea/runner/src/branch/main/internal/pkg/ver/version.go)
- The original feature request was act_runner issue #19 ("oneshot"/ephemeral runners), opened by GARM's maintainer. — [act_runner#19](https://gitea.com/gitea/act_runner/issues/19)

### Inferences
- The operator can switch today: with act_runner 0.6.1 and any Gitea >= 1.24 (better >= 1.25 for prompt deletion), setting `GITEA_RUNNER_EPHEMERAL=1` on a fresh (no-PVC) pod gives register-ephemeral → one job → exit. With a Deployment/StatefulSet the container restart would hit a deleted registration; the pod must be a Job (restartPolicy Never) or the `.runner` file must be in an emptyDir so re-registration happens on a new pod.
- Prefer `--ephemeral` over `--once`: `--once` is purely client-side, so a compromised job (host mode, or a job that reads the runner's credentials) could reuse the runner token; `--ephemeral` is enforced by the server.
- Upgrading from `gitea/act_runner:0.6.1` to `gitea/runner:6.x` raises the minimum Gitea to 1.26.2 and changes image names; the operator would need to track the rename.

### Gaps
- Exact release date of act_runner 0.2.12 not confirmed.
- Whether gitea/runner PR #1287 (registration-rejected fix) has shipped in a tagged release was not verified.

## 2. forgejo-runner: `one-job`, `--ephemeral`, `create-runner-file`, offline `--secret`, REST registration, autoscaling features

### Takeaway
Forgejo has server-enforced ephemeral runners since **Forgejo v15.0** (PR #9962, merged 2026-02-16) plus a REST API to create runners and get back UUID+token directly (v15.0). forgejo-runner 12.7.0 introduced ephemeral support, 12.8.0 (2026-04-03) added `one-job --handle` and connection-declaring flags and deprecated `register`/`create-runner-file`. `daemon` refuses ephemeral runners; `one-job` is the autoscaling command.

### Cited Findings
- Forgejo PR #9962 "Implement Ephemeral runners", milestone v15.0.0, merged 2026-02-16: prevents a runner token from receiving a second job and removes finished runners promptly; credits ChristopherHX's Gitea work. — [forgejo/forgejo#9962](https://codeberg.org/forgejo/forgejo/pulls/9962)
- History: an earlier GitHub-modelled runner REST API (#9409, Sept 2025) was reverted before v14 (#10463, 2025-12-19) and redesigned in #10450 (v15.0.0, 2025-12-21): `/runners` returns a list with `x-total-count`, `status` enum (busy folded in), labels as strings, new `uuid`, `version`, `description`, `owner_id`, `repo_id`; POST alias for `/registration-token` removed (GET only). #11350 (v15.0.0) removed `ephemeral` from the registration response. — [#10463](https://codeberg.org/forgejo/forgejo/pulls/10463); [#10450](https://codeberg.org/forgejo/forgejo/pulls/10450); [#11350](https://codeberg.org/forgejo/forgejo/pulls/11350)
- Live Forgejo 17 API (Codeberg, `17.0.0-121-39320c0+gitea-1.22.0`): `POST /orgs/{org}/actions/runners` "Register a new organization-level runner" (also `/admin/actions/runners`, repo and user scopes) with body `RegisterRunnerOptions {name, description, ephemeral}` returning `RegisterRunnerResponse {id, uuid, token}`; `GET/DELETE /orgs/{org}/actions/runners/{runner_id}`; `GET /orgs/{org}/actions/runners/registration-token` (GET only); `GET /orgs/{org}/actions/runners/jobs?labels=...` to search waiting jobs. — [Codeberg swagger](https://codeberg.org/swagger.v1.json)
- Forgejo registration docs (v17): three methods — UI (copy UUID+token), HTTP API, or offline `forgejo forgejo-cli actions register --name runner-name --scope myorganization --secret <40 hex chars>` (prints UUID; not for hosted services). `forgejo-runner register` is deprecated. "Ephemeral runners can run at most one job before Forgejo deletes them"; enable with `--ephemeral` on `forgejo-cli actions register` or the API's `ephemeral` property; "Ephemeral mode is enforced by Forgejo and cannot be disabled or ignored." Config is `server.connections.<name>: {url, uuid, token}`. — [Forgejo docs: Registration](https://forgejo.org/docs/latest/admin/actions/registration/)
- forgejo-runner connection config also accepts `token_url` (mutually exclusive with `token`) and per-connection `labels` and `fetch_interval`; `token_url` currently supports only `file:` URLs (with `$CREDENTIALS_DIRECTORY` substitution for systemd credentials). — [forgejo/runner config.go](https://code.forgejo.org/forgejo/runner/src/branch/main/internal/pkg/config/config.go)
- forgejo-runner flags (`main`): `register --ephemeral` ("instruct Forgejo to delete this runner after it has run one job"); `one-job --wait/-w` ("waits until task has been assigned"), `one-job --handle` ("request the job attempt with the given handle (Forgejo >= 15)"), `--token-url` on `daemon` and `one-job`. `daemon` returns "connection %q requires an ephemeral runner, which is not supported in daemon-mode". — [forgejo/runner cmd.go](https://code.forgejo.org/forgejo/runner/src/branch/main/internal/app/cmd/cmd.go); [daemon.go](https://code.forgejo.org/forgejo/runner/src/branch/main/internal/app/cmd/daemon.go)
- Release timeline: v12.7.0 "introducing ephemeral-runners" (#1122); v12.8.0 (2026-04-03) "enable `one-job` to request a particular job" (#1443), "add options for declaring a connection to `daemon`, `one-job`" (#1457), "deprecate `register`, `create-runner-file`" (#1459), "quit in daemon-mode when runner should be ephemeral" (#1471); v12.8.2 "return error when `one-job` receives no task" (#1477); v13.1.0 (2026-08-31) "add experimental gRPC v1alpha plugin backend support" (#1500), further plugin fixes in v13.2.0/v13.3.0. — [forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)
- Autoscaling guide (A. Ahlenstorf, 2026-04-12; targets Forgejo 15.0 + runner 12.8+): `one-job` "is purpose-built for autoscaling"; options `--url --uuid --token-url --label --handle --wait`; flow is list jobs → `POST .../actions/runners {"name":..., "ephemeral":true}` → start `one-job` with returned uuid/token; `--handle` returns only that specific job attempt, avoiding label races; `--wait` needed because some waiting jobs are blocked by concurrency groups; don't pre-warm, since the handle isn't known before the job exists; deleting a runner is a soft delete (record stays in DB). — [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- Forgejo docs for ephemeral runners were merged 2026-05 (forgejo/docs #1926, backport #1927 to v15.0). — [Codeberg issue search](https://codeberg.org/forgejo/docs/pulls/1926)
- Ecosystem: fj-bellows (requires Forgejo v15.0+, runner > 12.5) registers a fresh ephemeral runner per job on cloud VMs; forgejo-autoscale-runner; runner-incus; KEDA has a Forgejo scaler that uses a pre-registered runner. — [fj-bellows](https://hub.docker.com/r/henrystern/fj-bellows); [forgejo-autoscale-runner](https://codeberg.org/benoitc/forgejo-autoscale-runner); [KEDA Forgejo scaler](https://keda.sh/docs/2.21/scalers/forgejo/)

### Inferences
- On Forgejo >= 15 an operator has a JIT-like path without a registration token: `POST /orgs/{org}/actions/runners {"ephemeral":true}` → put `uuid` in config and `token` in a Secret mounted as a file → `forgejo-runner one-job --url ... --uuid ... --token-url file:///secret/token [--handle <job handle>] --wait`. This is the cleanest fit for a Kubernetes Job per workflow job.
- `forgejo-cli actions register --secret` lets an operator pre-compute a runner token offline, but it requires exec into the Forgejo pod (CLI on the server); the anvil sidecar could run it, but the REST API is simpler.

### Gaps
- Exact date of forgejo-runner v12.7.0 not captured (between v12.6.4 and v12.7.1; released ~Feb–Mar 2026).
- The Forgejo docs page doesn't spell out runner minimum versions; "runner 12.8 + Forgejo 15" comes from the blog post.
- Status of the feature request to auto-delete ephemeral runners that never got a job ([forgejo-actions-feature-requests#109](https://code.forgejo.org/forgejo/forgejo-actions-feature-requests/issues/109)) not confirmed.

## 3. Runner registration via REST / JIT config equivalent

### Takeaway
Forgejo (>= v15) has a REST "create runner" endpoint returning UUID+token — effectively JIT config. Gitea (through v28.4 and `main`) has no such endpoint and no `generate-jitconfig`: runners must self-register with a registration token over the runner gRPC/Connect protocol.

### Cited Findings
- Gitea `main` swagger runner endpoints per scope (admin/org/repo/user): `GET .../actions/runners`, `POST .../actions/runners/registration-token`, `GET/DELETE/PATCH .../actions/runners/{runner_id}`. No POST to create a runner; runner objects expose `busy, disabled, ephemeral, id, labels, name, status`. — [Gitea swagger (main)](https://github.com/go-gitea/gitea/blob/main/templates/swagger/v1-swagger.generated.json)
- Gitea has jobs APIs usable for queue-driven scaling: `GET /admin/actions/jobs`, `/orgs/{org}/actions/jobs`, `/repos/{owner}/{repo}/actions/jobs` with `status` filter; plus a `workflow_job` webhook since 1.24 (PR #33694, merged 2025-03-11). — [Gitea swagger (main)](https://github.com/go-gitea/gitea/blob/main/templates/swagger/v1-swagger.generated.json); [go-gitea/gitea#33694](https://github.com/go-gitea/gitea/pull/33694)
- A Gitea PR to set a predefined registration token via CLI/API (#32878) was closed unmerged 2024-12-22. — [go-gitea/gitea#32878](https://github.com/go-gitea/gitea/pull/32878)
- act_runner project note: jitconfig support for the daemon would be a further improvement since "the registration token became reusable" after Gitea Actions changes. — [act_runner#19](https://gitea.com/gitea/act_runner/issues/19) (via search snippet; not fully read)
- Forgejo: see section 2 (`POST /orgs/{org}/actions/runners` → `{id, uuid, token}`). — [Codeberg swagger](https://codeberg.org/swagger.v1.json)
- The operator currently fetches registration tokens with POST then falls back to GET because Gitea 1.26 routes GET to the runner-by-ID path (404) while Forgejo only serves GET. — `internal/controller/runner_controller.go` (`requestRegistrationToken`)

### Inferences
- For Gitea, per-pod ephemeral identity means: the operator gives each pod the (reusable, org-scoped) registration token and the pod runs `register --ephemeral` itself. The token therefore sits in every runner pod; it lets anyone holding it register new runners in that org, so it must be a Secret and ideally passed via `GITEA_RUNNER_REGISTRATION_TOKEN_FILE` (run.sh unsets the env vars before `daemon`).
- For Forgejo, the operator can create the runner identity centrally and hand the pod only a single-use runner token — strictly better isolation.

### Gaps
- No evidence of a planned Gitea JIT/"create runner" API found in open PRs (search for "jitconfig" and runner-register titles returned nothing relevant).

## 4. Label matching, pod death mid-job, registration cleanup

### Takeaway
Both forges match jobs by label at fetch time: an ephemeral runner only receives a job whose `runs-on` labels its declared labels cover; Forgejo additionally lets `one-job --handle` pin a specific job. If a pod dies mid-job the task stays "running" until Gitea's zombie timeout (default 10m) fails it; finished ephemeral runners are deleted server-side, but ephemeral runners that never got a job are not, so the operator must still prune.

### Cited Findings
- Forgejo: runner labels must cover the job's `runs_on`; when filtering the jobs API by label, include all `runs_on` labels or the job is filtered out; `--handle` returns only the specified attempt, preventing label-based races. — [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- Gitea: `PickTask` returns nothing for an ephemeral runner with an active task, deletes it once its task finished; `CleanupEphemeralRunners` (cron) only deletes ephemeral runners joined to a task in a terminal state. — [services/actions/task.go](https://github.com/go-gitea/gitea/blob/main/services/actions/task.go); [services/actions/cleanup.go](https://github.com/go-gitea/gitea/blob/main/services/actions/cleanup.go)
- Gitea timeouts: `ZOMBIE_TASK_TIMEOUT` default 10m (running/cancelling tasks not updated are stopped), `ENDLESS_TASK_TIMEOUT` 3h, `ABANDONED_JOB_TIMEOUT` 24h. — [modules/setting/actions.go](https://github.com/go-gitea/gitea/blob/main/modules/setting/actions.go); [services/actions/clear_tasks.go](https://github.com/go-gitea/gitea/blob/main/services/actions/clear_tasks.go)
- Gitea PR #37275 (merged 2026-05-17): execute post-run cleanup when a workflow is cancelled. — [go-gitea/gitea#37275](https://github.com/go-gitea/gitea/pull/37275)
- Forgejo: runner deletion is a soft delete; record remains in DB. — [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- forgejo-runner 12.8.2: `one-job` returns an error when it receives no task. — [forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)
- Open Forgejo request to delete ephemeral runners that fail to fetch a job. — [forgejo-actions-feature-requests#109](https://code.forgejo.org/forgejo/forgejo-actions-feature-requests/issues/109)

### Inferences
- A pod killed mid-job: the job fails after ~10 min (Gitea zombie timeout; Forgejo likely similar, inherited code) — not retried automatically. The ephemeral runner then is in a terminal-task state and gets deleted by Gitea's cron. The operator's existing offline-runner pruning remains necessary for runners that registered but never picked a job (e.g. pod evicted while idle, or label mismatch).
- Label races on Gitea: with N ephemeral pods sharing a label set, any pod may take any matching job; scaling should be driven by queued job counts per label set (jobs API or `workflow_job` webhook). Forgejo's `--handle` removes this race.

### Gaps
- Forgejo's zombie/endless task timeout defaults not verified separately.

## 5. Which runner for which forge; cross-compatibility

### Takeaway
Use gitea/runner (formerly act_runner) for Gitea and forgejo-runner for Forgejo. Ephemeral features in each runner target its own forge's API (`--handle`, `token_url`, REST-created runners are Forgejo-only; gitea/runner v6 requires Gitea 1.26.2). Cross-use is not documented as supported going forward.

### Cited Findings
- Forgejo docs: other runners work "As long as they can connect to a Forgejo instance using the same protocol"; no explicit statement on act_runner. — [Forgejo runner installation](https://forgejo.org/docs/latest/admin/actions/runner-installation/)
- Forgejo reports its version as `17.0.0-...+gitea-1.22.0` (Gitea compatibility version frozen at 1.22). — [Codeberg swagger](https://codeberg.org/swagger.v1.json)
- gitea/runner v6.0.0 requires Gitea 1.26.2 for log archiving; the check is only a message when `Declare` is unimplemented. — [v6.0.0](https://gitea.com/gitea/runner/releases/tag/v6.0.0); [daemon.go](https://gitea.com/gitea/runner/src/branch/main/internal/app/cmd/daemon.go)
- gitea/runner has a native Kubernetes backend (`kubernetes://<image>` labels, job pods, no Docker daemon; K8s 1.30+; RBAC on pods, pods/exec, pods/log, secrets) since v4.1.0; Docker actions, `docker://` steps, and container `options`/`volumes`/`credentials` are unsupported there. — [gitea/runner docs/kubernetes.md](https://gitea.com/gitea/runner/src/branch/main/docs/kubernetes.md)
- forgejo-runner: Kubernetes delegation is unlikely to be built in; an experimental gRPC v1alpha plugin backend landed in v13.1.0; prototypes include a Kubernetes-native runner and a Firecracker backend. — [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner); [forgejo/runner releases](https://code.forgejo.org/forgejo/runner/releases)

### Inferences
- Since Forgejo's runner protocol is frozen around Gitea 1.22 semantics, gitea/runner >= 6 (requires 1.26.2 behaviour) on Forgejo is at risk; the operator's act_runner 0.6.1 probably still works on Forgejo (it is what the operator ships today), but ephemeral on Forgejo also needs the Forgejo v15+ server side, and the best flow (REST create + `one-job --handle`) needs forgejo-runner.
- Recommended split: Gitea → `gitea/runner` (`register --ephemeral` with registration token, optional `kubernetes://` backend to avoid DinD); Forgejo → `forgejo-runner one-job` with REST-created ephemeral runners.

### Gaps
- No primary source found testing gitea/runner 5.x/6.x against Forgejo 17, or forgejo-runner 13.x against Gitea 28; treat both as unverified.

## 6. Security benefits and costs

### Takeaway
Ephemeral runners give one-job credentials and fresh job environments (limiting blast radius of a compromised job, especially in host mode), at the cost of cold start (DinD daemon boot, image pulls), no persistent image/tool cache, and needing a controller to create runners on demand.

### Cited Findings
- Gitea docs: ephemeral runners are a hardening mechanism to enable org/instance-wide runners without requiring full trust in every user. — [Gitea 1.23 act runner docs](https://docs.gitea.com/1.23/usage/actions/act-runner)
- Forgejo PR #9962: one-job runners "are not secure when running in host mode"; ephemeral prevents a runner token from receiving a second job, rendering a compromised token useless. — [forgejo/forgejo#9962](https://codeberg.org/forgejo/forgejo/pulls/9962)
- Blog: in host mode a job can read the runner token; with an ephemeral token an attacker can only get the same already-compromised job, limiting damage to one repository. — [Autoscaling Forgejo Runner](https://aahlenst-dev.pages.dev/blog/autoscaling-forgejo-runner)
- gitea/runner DinD StatefulSet example: if the Docker data root is ephemeral "every job re-pulls its images"; README says the volumes "keep the registration and the image cache across container recreation". — [statefulset-dind.yaml](https://gitea.com/gitea/runner/src/branch/main/examples/kubernetes/statefulset-dind.yaml); [README](https://gitea.com/gitea/runner/src/branch/main/README.md)
- gitea/runner Kubernetes backend: job pods mount no SA token unless templated; job pods/Secrets labeled with runner UUID and swept by idle cleanup. — [docs/kubernetes.md](https://gitea.com/gitea/runner/src/branch/main/docs/kubernetes.md)

### Inferences
- Mitigations for cold start: a pull-through registry mirror for DinD, pre-pulled job images on nodes, or the gitea/runner `kubernetes://` backend (no DinD; images cached by kubelet on nodes). Ephemeral pods lose the PVC-backed `/data/.runner`, which is the point — the operator's PVC per replica becomes unnecessary.
- A middle ground: keep long-lived runner pods but register each run ephemerally (pod restarts → re-register), retaining a node-local cache volume for Docker images while still getting one-job credentials. The Docker cache shared across jobs is itself a cross-job contamination vector, though.

### Gaps
- No measured DinD cold-start numbers found.
