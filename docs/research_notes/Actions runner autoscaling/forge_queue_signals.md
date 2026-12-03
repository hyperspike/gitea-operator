# Forge-side signals for Actions queue depth and runner state (Gitea 1.27 / 28, Forgejo 17)

Method: mostly primary source. Gitea v1.27.3 was read from the local Go module cache
(`~/go/pkg/mod/code.gitea.io/gitea@v1.27.3`, module path `gitea.dev`). Forgejo v17.0.2 was read from the
anvil checkout (`anvil/backends/forgejo/.forgejo-src`, tag v17.0.2, commit eea4b00). Gitea v28.4.0 was
spot-checked through the GitHub API. Source links below point at the upstream files and tags. PR and
milestone data came from `gh` against go-gitea/gitea.

**Important context: Gitea has moved past 1.27.** Releases are v28.0.0 (2026-09-29), v28.1.0,
v28.2.0, v28.3.0 and v28.4.0 (2026-11-15, latest). v1.27.3 (2026-08-29) is the last 1.27 release
([gitea releases](https://github.com/go-gitea/gitea/releases)). Forgejo v17.0 shipped in October 2026
([Forgejo v17.0 release post](https://forgejo.org/2026-10-release-v17-0/)).

## 1. REST endpoints for listing jobs/runs by status, and runners (Gitea 1.27 vs Forgejo 17)

### Takeaway
The two forges have different, incompatible APIs. Gitea (1.25+) has GitHub-style `/actions/jobs` and
`/actions/runs` lists at admin, org, user and repo scope, with `?status=queued` and pagination, but **no label
filter**. Each entry carries `labels` (the job's `runs-on`), so filtering happens on the client. Forgejo has
its own `/actions/runners/jobs?labels=a,b` at admin, org, user and repo scope. It is unpaginated, returns
waiting **and** running jobs, and filters by labels on the server using the same subset rule the runner
pickup uses. Runner lists exist in both, but their fields differ: Gitea has `busy` and `status`
online/offline, and Forgejo has `status` offline/idle/active.

### Cited Findings

**Gitea 1.27.3: job/run listing**
- Routes (v1.27.3 `routers/api/v1/api.go`):
  - Admin: `GET /api/v1/admin/actions/jobs` and `GET /api/v1/admin/actions/runs`.
  - Org and repo, via the shared `addActionsRoutes`: `GET /api/v1/orgs/{org}/actions/jobs|runs` and
    `GET /api/v1/repos/{owner}/{repo}/actions/jobs|runs`, both with `reqToken(), reqReaderCheck`.
  - User: `GET /api/v1/user/actions/jobs|runs`.
  - Per-run: `GET /repos/{o}/{r}/actions/runs/{run}/jobs`.
  — [api.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/api.go)
- These came from PR #33964 "Add workflow_run api + webhook" (milestone 1.25.0, merged 2025-06-20). It
  added "`/actions/runs` for global + user + org (Gitea only)" and "`/actions/jobs` for global + user + org +
  repository (Gitea only)". Its TODO list includes "Verify Keda Compatibility", meaning KEDA's GitHub runner
  scaler pointed at Gitea. — [PR #33964](https://github.com/go-gitea/gitea/pull/33964)
- `admin/actions/jobs` query parameters:
  - `status`: swagger says "workflow status (pending, queued, in_progress, failure, success, skipped)".
  - `page` and `limit`.
  - `sort`: only `id` is supported.
  - `order`: asc or desc.
  
  `runs` additionally takes `event`, `branch`, `actor` and `head_sha`. There is **no `labels` /
  `runs-on` parameter.** — [admin/action.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/admin/action.go)
- Implementation (`shared.ListJobs`):
  - It uses `db.FindAndCount` with `FindRunJobOptions{OwnerID, RepoID, Statuses}`.
  - It returns `{total_count, jobs:[...]}` and sets the `Link` and `X-Total-Count` headers. `status` is
    repeatable.
  - Org-scoped calls by a non-admin are restricted to the repos the caller can read. A site admin skips
    that filter unless the token is public-only.
  
  — [shared/action.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/shared/action.go)
- **Status-name trap (Gitea 1.27):** `convertToInternal` maps API names to internal statuses as follows:

  | API status name(s) | Internal status |
  |---|---|
  | `queued` | `StatusWaiting` (in the queue, needs a runner) |
  | `pending`, `waiting`, `requested`, `action_required` | `StatusBlocked` (blocked on `needs`, concurrency or approval) |
  | `in_progress` | `StatusRunning` |

  So an autoscaler must ask for `?status=queued`, **not** `waiting`. —
  [shared/action.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/shared/action.go)
- Output mapping in `ToActionsStatus`: Waiting becomes `"queued"`. The source comment reads ""waiting" is a
  naming conflict of the webhook between Gitea and GitHub Actions". Blocked becomes `"waiting"`, and
  Running/Cancelling become `"in_progress"`. —
  [convert.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/services/convert/convert.go)
- Job entry fields (`api.ActionWorkflowJob`):
  - `id`, `url`, `html_url`, `run_id`, `run_url`, `name`.
  - **`labels`**, which is `job.RunsOn`.
  - `run_attempt`, `head_sha`, `head_branch`, `status`, `conclusion`.
  - `runner_id` and `runner_name`.
  - `steps`, `created_at`, `started_at`, `completed_at`.
  
  — [modules/structs/repo_actions.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/modules/structs/repo_actions.go)
- **Gitea v28.0.0 changed statuses** (PR #39376, milestone 28.0.0, merged 2026-09-27):
  - It adds a persisted `pending` status for jobs that wait on unfinished `needs`.
  - API: "pending jobs report `requested`, jobs and runs held by concurrency report `pending` instead of
    `waiting`… Neither gets a `workflow_job` webhook until queued… existing status filters return the same
    results".
  - In v28.4.0 the `pending/waiting/requested/action_required` filter maps to Blocked+Pending, and
    `queued` still maps to Waiting.
  
  — [PR #39376](https://github.com/go-gitea/gitea/pull/39376);
  [shared/action.go v28.4.0](https://github.com/go-gitea/gitea/blob/v28.4.0/routers/api/v1/shared/action.go);
  [convert.go v28.4.0](https://github.com/go-gitea/gitea/blob/v28.4.0/services/convert/convert.go)

**Gitea 1.27.3: runner listing**
- Routes:
  - `GET /api/v1/admin/actions/runners` and `GET /api/v1/admin/actions/runners/{id}`.
  - `GET /api/v1/orgs/{org}/actions/runners`, `GET /api/v1/repos/{o}/{r}/actions/runners` and
    `GET /api/v1/user/actions/runners`.
  - Each also has `PATCH {id}` (body `{disabled}`) and `DELETE {id}`.
  - The org/repo list and get require `reqOwnerCheck`.
  
  The list filter is `?disabled=` plus pagination only. There is no label or status filter. —
  [api.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/api.go);
  [shared/runners.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/shared/runners.go)
- These were added by PR #33873 "Actions Runner rest api" (milestone 1.24.0, merged 2025-04-18), which
  introduced `status` and `busy`. — [PR #33873](https://github.com/go-gitea/gitea/pull/33873)
- Response: `{runners:[...], total_count}`. Each runner has `id`, `name`, `status`, `busy`, `disabled`,
  `ephemeral` and `labels:[{id,name,type}]`.
  - `status` is only `"online"` or `"offline"`.
  - `busy` is `RunnerStatus == ACTIVE`.
  - Offline means `last_online` is older than 1 minute (`RunnerOfflineTime`). Active means `last_active` is
    within 10 s (`RunnerIdleTime`). `last_online` is persisted at most every 30 s
    (`RunnerHeartbeatInterval`), and `last_active` every 5 s while the runner streams logs.
  - **So "busy" is a 10-second heuristic based on recent UpdateTask/UpdateLog calls, not a task assignment
    flag.**
  
  — [models/actions/runner.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/models/actions/runner.go);
  [convert.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/services/convert/convert.go)
- The runner registration token via API was removed in Gitea by PR #36801 "Remove API registration-token"
  (merged 2026-03-02). — [PR #36801](https://github.com/go-gitea/gitea/pull/36801)
- Open proposal (2026-11-03): issue #40193 "Scoped credentials for dynamic runner management".
  - It notes that in v28.2.0, repo runner-management routes "require repository-owner or site-administrator
    access".
  - It proposes a "dynamic runner token" that can register, list and delete only its own runners.
  - It is not implemented. — [issue #40193](https://github.com/go-gitea/gitea/issues/40193)

**Forgejo 17.0.2: job search (`/actions/runners/jobs`)**
- Routes (v17.0.2 `routers/api/v1/api.go`):
  - In `addActionsRoutes` for repo, org and user: `GET .../actions/runners/jobs`.
  - Admin: `GET /api/v1/admin/actions/runners/jobs` (`adminGetActionRunJobs`).
  - Admin: the older `GET /api/v1/admin/runners/jobs` (`adminSearchRunJobs`), which is **"deprecated in
    Forgejo 15. Use `/admin/actions/runners/jobs` instead."**
  
  — [api.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/api.go);
  [admin/runners.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/admin/runners.go)
- Org route: `GET /orgs/{org}/actions/runners/jobs` (`orgSearchRunJobs`) with query `labels`, "a comma
  separated list of run job labels to search for". It requires `reqOrgOwnership()`. — [org/action.go
  v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/org/action.go)
- Implementation (`shared.GetActionRunJobs`):
  - It runs `db.Find[ActionRunJob]` with `Status: [StatusWaiting, StatusRunning]` and filters by
    OwnerID/RepoID. **No pagination and no `total_count`**: it returns a bare JSON array.
  - It then keeps only jobs where `job.ItRunsOn(labels)`.
  - Edge case: `labels=` (empty) returns only jobs with an empty `runs-on`. If `labels` is omitted, all
    waiting and running jobs are returned.
  
  — [shared/runners.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/shared/runners.go)
- `ItRunsOn(labels)` is true when every entry of the job's `RunsOn` is among the supplied labels, that is,
  the job could run on a runner with that label set. The runner pickup path uses the same function:
  `j.ItRunsOn(runner.AgentLabels)` in `services/actions/task.go`. The API filter therefore answers "jobs a
  runner with these labels could take". —
  [run_job.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/models/actions/run_job.go);
  [services/actions/task.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/services/actions/task.go)
- Entry fields (`structs.ActionRunJob`):
  - `id`, `run_id`, `attempt`, `handle`, `repo_id`, `owner_id`, `name`, `html_url`.
  - `needs`, **`runs_on`**, `task_id`.
  - `status`, which is the internal name: `waiting`, `running`, `blocked` and so on.
  
  — [modules/structs/action.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/modules/structs/action.go)
- Origin: Forgejo PR #6300 "Add search action jobs for API routes, repo, org and global level", around
  January 2025, which would be Forgejo v10. I have this only from a mirror commit, not from official
  release notes. — [mirror commit](https://git.fb1.uni-bremen.de/davrot/forgejo_backup/commit/9f842f0dec6a20edcaae47d91b78028e52ad24f3)

**Forgejo 17.0.2: runner listing and registration**
- Runner routes:
  - `GET /admin/actions/runners`, with `?visible=` to include all visible runners rather than only those
    the instance owns directly.
  - `GET /orgs/{org}/actions/runners`, `/repos/{o}/{r}/actions/runners` and `/user/actions/runners`.
  - `GET /{id}` and `DELETE /{id}` on each.
  - **`POST .../actions/runners`** (`RegisterRunner`) creates a runner and returns `{id, uuid, token}`. It
    takes `name`, `description` and `ephemeral`.
  - `GET .../runners/registration-token` is "deprecated in Forgejo 15. Use the web UI or RegisterRunner
    instead."
  
  — [api.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/api.go);
  [shared/runners.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/shared/runners.go)
- Runner fields: `id`, `uuid`, `owner_id`, `repo_id`, `name`, `version`, `labels` (a string array),
  `description`, `ephemeral`, and `status` (one of offline, idle or active). There is **no `busy` field**:
  "active" plays that role. Offline means no contact for 1 min, and idle means no activity for 10 s, the same
  constants as Gitea. The list returns a bare array, with `Link` and `X-Total-Count` headers. —
  [modules/structs/repo_actions.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/modules/structs/repo_actions.go);
  [models/actions/runner.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/models/actions/runner.go)

### Inferences
- **Gitea autoscaler recipe (1.27 and 28):**
  1. Call `GET /api/v1/orgs/{org}/actions/jobs?status=queued&limit=50&page=N`. Use
     `/admin/actions/jobs` for instance runners.
  2. Page through the results.
  3. Group locally by `labels`. Count a job toward a Runner CR when `labels ⊆ runnerLabels`, which mirrors
     `CanMatchLabels`.
  
  `X-Total-Count` gives the total queue cheaply if label grouping is not needed. Org scope covers only jobs
  from repos owned by that org, and an org runner only picks jobs from that org's repos, so the scopes line up.
- **Forgejo autoscaler recipe:**
  1. Call `GET /api/v1/orgs/{org}/actions/runners/jobs?labels=<runner labels csv>`.
  2. Count the entries with `status=="waiting"`, or count everything to get the waiting+running total.
  
  Pass the label **names** only. Runner labels like `ubuntu:docker://node:20` are registered by name, and
  `runs_on` holds names.
- Neither forge's runner-list endpoint can show which job a runner holds. Gitea jobs carry
  `runner_id`/`runner_name` for in-progress jobs. Forgejo carries `task_id`, not the runner.
- The routes differ, so the operator needs per-forge code. `isForgejo` already exists in `anvil.go`.

### Gaps
- I did not verify the exact Forgejo version that introduced the `/actions/runners` list and the POST
  `RegisterRunner`. Deprecation comments say "Forgejo 15", so they are probably v15.
- I did not confirm from official Forgejo notes whether #6300 shipped in v10.0.
- Gitea's swagger for `/orgs/{org}/actions/jobs` was not read separately. It uses the same shared handler.

## 2. Forgejo's own autoscaler endpoint and the Gitea equivalent

### Takeaway
Yes. Forgejo's `GET .../actions/runners/jobs?labels=` is the autoscaler endpoint, and KEDA's built-in
`forgejo-runner` scaler (KEDA 2.18+) uses it. Gitea has no label-filtered equivalent. Its intended path is the
GitHub-compatible `/actions/jobs` plus the `workflow_job` webhook, and PR #33964 says it verified KEDA
compatibility with KEDA's GitHub runner scaler.

### Cited Findings
- KEDA's `forgejo_runner_scaler.go` hard-codes these paths:
  - `/api/v1/admin/runners/jobs`, which is the **deprecated** admin path.
  - `/api/v1/orgs/%s/actions/runners/jobs`.
  - `/api/v1/repos/%s/%s/actions/runners/jobs`.
  - `/api/v1/user/actions/runners/jobs`.
  
  It appends `?labels=<csv>`, and the metric is `len(jobList)`, so it **counts waiting and running jobs
  together**. — [keda forgejo_runner_scaler.go](https://github.com/kedacore/keda/blob/main/pkg/scalers/forgejo_runner_scaler.go)
- KEDA Forgejo scaler metadata: `name`, `address`, `global` (default true), `owner`, `repo`, `labels` and
  `token`. "Availability: v2.18+", community maintained. — [KEDA Forgejo scaler docs](https://keda.sh/docs/2.21/scalers/forgejo/)
- Gitea PR #33964 TODO: "[x] Verify Keda Compatibility". — [PR #33964](https://github.com/go-gitea/gitea/pull/33964)
- Gitea v28.0.0 adds a read-only "build queue view" in the web UI. It shows running jobs first, then waiting
  jobs "in the order a runner picks them up", admin-wide and per repo. It also adds DB indexes for the runner
  pickup query. This is UI only and the PR does not mention an API. — [PR #38585](https://github.com/go-gitea/gitea/pull/38585)

### Inferences
- Because KEDA counts waiting and running jobs together, its desired replica count equals "jobs in flight".
  That works for one runner per job with capacity 1, but an operator that wants precise behaviour should
  count only `status=="waiting"` and add busy runners itself.
- Gitea runner groups (PR #39284, open) could change label semantics later. Watch it.

### Gaps
- I found no Gitea endpoint that filters jobs by labels server-side in 1.27 or v28.4.0.

## 3. Webhooks: `workflow_job` / `workflow_run`

### Takeaway
Gitea has GitHub-shaped `workflow_job` (since 1.24) and `workflow_run` (since 1.25) events. The
`action` is one of queued, waiting, in_progress or completed, and `workflow_job.labels` carries `runs-on`.
Forgejo added its own, differently shaped per-status events in **v17.0** (`workflow_job_waiting`,
`workflow_job_running` and others) with a payload of `{action, job, run}`. Its older `action_run_*`
events are deprecated.

### Cited Findings
- Gitea PR #33694 "Add workflow_job webhook": milestone 1.24.0, merged 2025-03-11. — [PR #33694](https://github.com/go-gitea/gitea/pull/33694)
- Gitea PR #33964, milestone 1.25.0, added the `workflow_run` webhook. PR #36979 (1.26.0) added the
  `in_progress` event to `workflow_run`. — [PR #33964](https://github.com/go-gitea/gitea/pull/33964);
  [PR #36979](https://github.com/go-gitea/gitea/pull/36979)
- Gitea 1.27.3 payload `WorkflowJobPayload`:
  - `action`, `workflow_job` (the same `ActionWorkflowJob` as the API, including `labels`, `runner_id` and
    `runner_name`), `pull_request`, `organization`, `repository` and `sender`.
  - `action` comes from `ToActionsStatus(job.Status)`: queued, waiting, in_progress or completed.
  - Event types are the `workflow_job` and `workflow_run` hook events.
  
  — [hook.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/modules/structs/hook.go);
  [webhook/notifier.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/services/webhook/notifier.go);
  [webhook/type.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/modules/webhook/type.go)
- Gitea v28: jobs pending on `needs` and those held by concurrency get **no** `workflow_job` webhook "until
  queued". — [PR #39376](https://github.com/go-gitea/gitea/pull/39376)
- Forgejo 17.0.2 event types:
  - Runs: `workflow_run_blocked`, `_cancelled`, `_failure`, `_running`, `_skipped`, `_success`, `_waiting`.
  - Jobs: `workflow_job_blocked`, `_cancelled`, `_failure`, `_running`, `_skipped`, `_success`, `_waiting`.
  - Deprecated: `action_run_failure`, `action_run_success` and others.
  - Payload: `WorkflowJobPayload{action: new_job_attempt|job_status_changed|job_completed, job: ActionRunJob
    (with runs_on), run: ActionRun}`.
  
  — [webhook/type.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/modules/webhook/type.go);
  [hook.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/modules/structs/hook.go)
- Forgejo v17.0 release: "Webhooks can now be triggered when the status of a Forgejo Actions workflow job
  changes", and users can choose statuses such as "waiting" (!14334). Workflow run events replace action run
  events (!14351), which are "deprecated for removal in a future Forgejo version". — [Forgejo v17.0 release
  post](https://forgejo.org/2026-10-release-v17-0/)

### Inferences
- Webhooks are per repo, org or system, so the operator would need to create a hook and receive it, which
  requires an ingress or Service reachable from the forge pod. That is feasible because both live in the
  cluster. Use the webhooks as a low-latency trigger to reconcile immediately, and keep a periodic API
  count as the source of truth, because webhook delivery can be lost.

### Gaps
- I did not check whether Gitea system webhooks (admin `/admin/hooks`) fire `workflow_job` for all repos. The
  generic `PrepareWebhooks` path implies they do, but I did not verify it.

## 4. Prometheus `/metrics`

### Takeaway
Neither forge exports any Actions or runner queue metric. Gitea 1.27.3, Gitea v28.4.0 and Forgejo 17.0.2 all
expose only the generic `gitea_*` stats collector.

### Cited Findings
- The Gitea 1.27.3 `modules/metrics/collector.go` descriptors are Accesses, Attachments, BuildInfo,
  Comments, Follows, HookTasks, Issues…, LoginSources, Milestones, Mirrors, Oauths, Organizations,
  Projects, PublicKeys, Releases, Repositories, Stars, Teams, UpdateTasks, Users, Watches and Webhooks. None
  is Actions-related. The collector is registered at `/metrics` in `routers/web/web.go`. —
  [collector.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/modules/metrics/collector.go)
- Gitea v28.4.0 `collector.go` contains no "action", "runner" or "queue" identifiers (grep). —
  [collector.go v28.4.0](https://github.com/go-gitea/gitea/blob/v28.4.0/modules/metrics/collector.go)
- In Forgejo 17.0.2, a grep finds no action or runner metrics in `modules/metrics/collector.go`, and the only
  Prometheus registration is in `routers/web/web.go`. `[metrics]` in `app.example.ini` offers only
  issue-by-label and issue-by-repo toggles. —
  [app.example.ini v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/custom/conf/app.example.ini)

### Inferences
- An operator that wants Prometheus or HPA metrics must export them itself: for example
  `gitea_operator_runner_queued_jobs{runner=...}` computed from the API or the DB.

### Gaps
- None. The absence was confirmed by grep across both trees.

## 5. Runner protocol and DB-level queue

### Takeaway
A queued job is a row in `action_run_job` with `status = StatusWaiting` (internal enum)
and `task_id = 0`, with `runs_on` stored as a JSON list. A polling runner's `FetchTask` picks the oldest
matching row. In Forgejo, higher `action_run.priority` is picked first. A row is assigned when it gets a
`task_id`, after which it becomes Running. There is **no persisted "no matching runner" state** in either
forge. The UI computes it on the fly by comparing `runs_on` with the labels of online runners.

### Cited Findings
- Gitea 1.27.3 `CreateTaskForRunner`:
  - The base condition is `task_id = 0 AND status = StatusWaiting AND is_reusable_caller = false`.
  - Scope: the runner's repo, or the repos of its owner where Actions is enabled. Global runners see
    everything.
  - It orders by `updated, id` ascending in batches (`pickTaskBatchSize`) and keeps jobs where
    `runner.CanMatchLabels(v.RunsOn)`.
  - `CanMatchLabels` returns `runnerLabelSet.Contains(jobRunsOn...)`, a "match all labels" rule.
  
  — [models/actions/task.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/models/actions/task.go);
  [models/actions/runner.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/models/actions/runner.go)
- Forgejo 17.0.2: `task_id=? AND action_run_job.status=? AND repo_unit.type=?` with
  `(0, StatusWaiting, TypeActions)`, ordered by `action_run.priority DESC, updated ASC, id ASC`. Labels are
  matched in Go with `ItRunsOn(runner.AgentLabels)`. —
  [models/actions/task.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/models/actions/task.go);
  [services/actions/task.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/services/actions/task.go)
- "No matching runner" is computed only in the web UI:
  - In Gitea, `routers/web/repo/actions/view.go` uses `hasOnlineRunner` and `hasMatchingRunner`, and shows
    the locale string "No matching online runner with label: %s".
  - In Forgejo, `routers/web/repo/actions/actions.go` shows `actions.runs.no_matching_online_runner.helper`.
  
  — [view.go v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/web/repo/actions/view.go);
  [actions.go v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/web/repo/actions/actions.go)
- Gitea issue context:
  - PR #38150 (closed unmerged, 2026-06) describes every `FetchTask` poll causing an `UPDATE action_runner SET
    last_online`, and a "global-version thundering herd": each job state change bumps the global
    tasks-version, so all global runners re-scan "every waiting job (unbounded)".
  - It proposed a normalized `action_run_job_label` table and `MAX_CONCURRENT_TASK_PICKS`. The 30 s
    heartbeat debounce appears in 1.27.3 (`RunnerHeartbeatInterval`), so parts of it landed separately.
  - PR #39480 (merged 2026-10-01, v28) "reject jobs without `runs-on`".
  
  — [PR #38150](https://github.com/go-gitea/gitea/pull/38150); [PR #39480](https://github.com/go-gitea/gitea/pull/39480)

### Inferences
- The operator could count queued jobs directly in the DB with
  `SELECT runs_on, count(*) FROM action_run_job WHERE status=<Waiting> AND task_id=0 GROUP BY runs_on`, and
  anvil already has DB access. But the status enum values and table layout are internal and change across
  versions: Gitea v28 added `StatusPending` and Forgejo added `priority`. The REST API is the safer contract.
  Use the DB only as an anvil-side optimisation if API polling cost matters.
- "Waiting with no matching runner" for a Runner CR can be derived as: queued jobs whose `labels/runs_on` is
  a subset of that CR's labels. If no CR matches, the operator can surface it as a condition or event.
  Scale-from-zero needs this because zero online runners means the forge itself shows "no matching online
  runner".
- With scale-to-zero, the runner StatefulSet's registered runners go offline after 1 minute. Jobs stay
  Waiting indefinitely, and there is no forge timeout for a waiting job in this code path that I could see, so
  scaling up later picks them up.

### Gaps
- I did not check the numeric value of `StatusWaiting` in the DB enum. Read it from
  `models/actions/status.go` if the DB approach is pursued.
- I did not verify whether a job-level waiting timeout exists in either forge (for example
  `[actions] ABANDONED_JOB_TIMEOUT` in Gitea, which applies to jobs that are not picked up).

## 6. Rate and scale concerns of polling

### Takeaway
Gitea's jobs list is a paginated, indexed `FindAndCount`, so it is cheap at `limit=1` for a total. With label
grouping, the cost scales with queue length. Forgejo's runners/jobs endpoint loads every waiting and running
job in scope into memory with no pagination. That is fine for small instances but O(queue) per call. Neither
API is rate-limited by default for authenticated tokens as far as the source shows. The bigger forge-side load
comes from runners polling `FetchTask`, which scales with replicas, not from an autoscaler's API calls.

### Cited Findings
- Gitea `ListJobs` uses `db.FindAndCount` with pagination and sets `X-Total-Count`. — [shared/action.go
  v1.27.3](https://github.com/go-gitea/gitea/blob/v1.27.3/routers/api/v1/shared/action.go)
- Forgejo `GetActionRunJobs` uses `db.Find` with no `ListOptions`, then loops over every job, filters by
  label and converts each (`convert.ToActionRunJob`). — [shared/runners.go
  v17.0.2](https://codeberg.org/forgejo/forgejo/src/tag/v17.0.2/routers/api/v1/shared/runners.go)
- Gitea v28 PR #38585 adds indexes "for the runner pickup query and repository-scoped status lookups". —
  [PR #38585](https://github.com/go-gitea/gitea/pull/38585)
- Runner polling load: each runner poll used to write `last_online`, and N global runners re-scan waiting
  jobs on every version bump. — [PR #38150](https://github.com/go-gitea/gitea/pull/38150)

### Inferences
- A poll every 10–30 s per scope (one org or admin call per Gitea CR, not per Runner CR) is negligible
  compared with runner `FetchTask` traffic. On Gitea, make one call and group locally. On Forgejo, make one
  call per distinct label set, or a single call without `labels` and group on `runs_on` locally. That gives
  the same O(queue) cost with fewer requests.
- Pair the API with webhooks to cut latency without polling faster.

### Gaps
- I did not inspect API rate-limit settings in either forge (no general API rate limiter was found in the
  routes read).
