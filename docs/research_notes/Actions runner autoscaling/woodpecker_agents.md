# Woodpecker agents: ephemeral mode, drain and queue signals

Research date: 2026-12-03. Primary sources: woodpecker-ci/woodpecker at tag
`v3.21.0` (2026-11-25, the version `WoodpeckerAgent` pins in #777) and `main`
at 578fa611, woodpecker-ci/autoscaler at `main` 52ac673 (release 2.1.0,
2026-11-16), and kedacore/keda `pkg/scalers`. Read by cloning and grepping
the source, plus `gh` for issues. Links point at the `v3.21.0` tag unless
noted.

Context: #777 adds `Woodpecker` (server) and `WoodpeckerAgent` (a StatefulSet
of agents with the Kubernetes backend, `agent.conf` kept on a small PVC,
connecting with the shared agent secret or, for remote agents, an individual
agent token).

## 1. The agent is a dispatcher, not an executor

### Takeaway
With the Kubernetes backend, the agent process runs no job code. It pulls a
workflow from the server and creates one Pod per step, plus a PVC and a
headless Service per workflow, in the pipeline namespace. Isolation per job,
which is the main reason for ephemeral runners on Gitea and Forgejo, already
exists at the step level. What an agent replica contributes is
`maxWorkflows` concurrency slots; the compute cost is in the step Pods, which
node autoscaling (Cluster Autoscaler, Karpenter) already reacts to.

### Cited Findings
- Each step is started as a Pod labelled `woodpecker-ci.org/step` and
  `woodpecker-ci.org/task-uuid`; the workflow gets a volume and headless
  Service, removed by `DestroyWorkflow` at the end. —
  [pipeline/backend/kubernetes/pod.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/pipeline/backend/kubernetes/pod.go);
  [kubernetes.go `DestroyWorkflow`](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/pipeline/backend/kubernetes/kubernetes.go)
- The agent starts `maxWorkflows` runner goroutines, each looping on
  `client.Next`. —
  [cmd/agent/core/agent.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/core/agent.go)
- Step Pods carry no ownerReference to the agent; cleanup is only the
  agent's own `DestroyStep`/`DestroyWorkflow` calls. I found no garbage
  collection of leftovers in the backend. — same files.
- `WOODPECKER_BACKEND_K8S_NAMESPACE_PER_ORGANIZATION` puts each org's step
  Pods in `<namespace>-<org>`. —
  [kubernetes/flags.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/pipeline/backend/kubernetes/flags.go)

### Inferences
- Per-job agent Pods would add a scheduling hop and a gRPC handshake per
  workflow and buy no isolation. Scaling agent replicas only changes how many
  workflows may run at once.
- An agent killed hard leaves step Pods, the PVC and the Service behind. The
  `task-uuid` label is enough for the operator to find and delete them.

## 2. One-shot agents exist, but only client-side

### Takeaway
Woodpecker 3.14.0 added `WOODPECKER_AGENT_SINGLE_WORKFLOW`: the agent runs
one workflow and exits, forcing `maxWorkflows` to 1. The server does not know
the agent is single-use, so this is Gitea's `--once`, not its `--ephemeral`.
Separately, a **stateless** agent (empty `WOODPECKER_AGENT_CONFIG_FILE`)
registered with the shared secret deletes its own server record when it shuts
down cleanly.

### Cited Findings
- PR #6150 "Support one-shot agent execution mode" (2026-03-31, first in
  v3.14.0): "Configures the agent to exit (shutdown) after executing one
  workflow. When configured, `WOODPECKER_MAX_WORKFLOWS` is forced to 1 …
  useful in ephemeral environments that are provisioned on demand by external
  automation." —
  [woodpecker#6150](https://github.com/woodpecker-ci/woodpecker/pull/6150);
  [docs 30-agent.md](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/docs/docs/30-administration/10-configuration/30-agent.md)
- Implementation: after `runner.Run` returns the runner cancels the agent
  context; on a runner error in single-workflow mode it also exits. Nothing is
  sent to the server. —
  [cmd/agent/core/agent.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/core/agent.go)
- `agent-config` flag: "agent config file path, if set empty the agent will
  be stateless and unregister on termination". On shutdown the agent calls
  `UnregisterAgent` when its config was not persisted. —
  [cmd/agent/core/flags.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/core/flags.go);
  [agent.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/core/agent.go)
- The server only honours that for system agents: "registered with
  individual agent token -> do not unregister". —
  [server/rpc/rpc.go `UnregisterAgent`](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/rpc/rpc.go)

### Inferences
- #777's docs say scaled-down agents stay listed offline. That follows from
  persisting `agent.conf`; stateless agents would remove themselves on a clean
  exit (not after SIGKILL or node loss).
- Remote agents with an individual token cannot be made disposable this way,
  since one token is one agent record.

## 3. SIGTERM cancels running workflows; there is no drain

### Takeaway
This is the same bug the report's Phase 0 fixes for act_runner, but with no
setting to fix it. On SIGTERM the agent cancels every running workflow's
context with `ErrCancel`, reports the workflows as canceled, and gives cleanup
5 s. A longer `terminationGracePeriodSeconds` changes nothing. Upstream
tracks it as an open feature request filed a week ago.

### Cited Findings
- `main` wraps the root context in `WithContextSigtermCallback`; each
  workflow context is wrapped again so that SIGTERM calls
  `cancelWorkflowCtx(pipeline_errors.ErrCancel)`. A canceled workflow is
  reported with `state.Canceled = true`. —
  [cmd/agent/main.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/main.go);
  [agent/runner.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/agent/runner.go)
- `const shutdownTimeout = time.Second * 5` bounds the final `Done` report
  and log upload after the runner context is gone. —
  [agent/runner.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/agent/runner.go)
- No commit on `main` after v3.21.0 touches this path. —
  `git log v3.21.0..origin/HEAD -- agent cmd/agent`
- Issue #7652 "Support graceful shutdown of agents" (open, 2026-11-28): a
  Helm rollout of the agent kills the deploy job that triggered it; asks for
  SIGTERM to "let them finish with a generous (configurable) timeout". —
  [woodpecker#7652](https://github.com/woodpecker-ci/woodpecker/issues/7652)
- The agent image is `FROM scratch` with only `/bin/woodpecker-agent`, so an
  exec `preStop` hook can't run a shell or curl. —
  [docker/Dockerfile.agent.multiarch](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/docker/Dockerfile.agent.multiarch)
- The agent's health server (default `:3000`) serves `/varz` with
  `polling_count`, `running_count` and the running workflows. —
  [cmd/agent/core/health.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/agent/core/health.go);
  [agent/state.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/agent/state.go)

### The server-side drain primitive
- `PATCH /api/agents/{id}` with `no_schedule: true` (admin) makes `Next`
  return no work to that agent: `if agent.NoSchedule { time.Sleep(1s); return
  nil, nil }`. Added in 2023 (#1567). Org agents have the same under
  `/api/orgs/{org}/agents/{id}`. —
  [server/rpc/rpc.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/rpc/rpc.go);
  [server/router/api.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/router/api.go)
- `DELETE /api/agents/{id}` returns **409 "Agent has running tasks"** while
  the agent holds any running task. —
  [server/api/agent.go `DeleteAgent`](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/api/agent.go)
- `GET /api/agents/{id}/tasks` lists an agent's tasks; `Agent.LastWork` is
  documented in the model as "used by the autoscaler". —
  [server/model/agent.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/model/agent.go)

### Losing an agent requeues, unlike Gitea
- The queue gives each running task a lease of `WOODPECKER_TASK_TIMEOUT`
  (default 3 × 20 s = 60 s); agents renew it every 20 s. An expired task is
  pushed back to the front of the pending list ("queue: resubmitting expired
  task"). —
  [server/queue/fifo.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/queue/fifo.go);
  [cmd/server/flags.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/server/flags.go);
  [shared/constant/constant.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/shared/constant/constant.go)

### Inferences
- A clean SIGTERM is the worst case: the job is reported canceled and not
  retried. A SIGKILL (or node loss) gets the job requeued after ~60 s but
  leaves its step Pods behind.
- Without an upstream change, the only safe scale-down is the autoscaler's:
  set `no_schedule`, wait until the agent has no tasks, then remove it. That
  needs an admin API credential (section 5).
- The cleanest fix is upstream: on SIGTERM stop calling `Next`, let running
  workflows finish up to a configurable timeout, then cancel. That is what
  #7652 asks for and what act_runner's `shutdown_timeout` does.

## 4. The queue is visible through the API and Prometheus

### Takeaway
`GET /api/queue/info` returns every pending, waiting-on-deps and running task
with its labels, so label-aware counting is possible client-side, like
Gitea. Prometheus has the same totals with no labels. Both overstate demand
in one case: tasks held back by a concurrency limit stay in `pending`.

### Cited Findings
- `/api/queue/info` (admin) returns `pending`, `waiting_on_deps`, `running`
  (each a task with `labels`, `agent_id`, `concurrency_group`,
  `concurrency_limit`, `created`), `stats` (`worker_count`, `pending_count`,
  `waiting_on_deps_count`, `running_count`) and `paused`. —
  [server/api/queue.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/api/queue.go);
  [server/model/queue.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/model/queue.go);
  [server/model/task.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/model/task.go)
- `worker_count` is `len(q.workers)`: runner goroutines currently blocked in
  `Next`, i.e. idle slots. A queue task is a workflow, not a step. —
  [server/queue/fifo.go `Info`](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/queue/fifo.go)
- `assignToWorker` skips pending tasks that would exceed their concurrency
  limit, leaving them in `pending`. —
  [server/queue/fifo.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/queue/fifo.go)
- Matching rule: every non-empty, non-internal task label must be present on
  the agent with an equal value or `*` (or as `!key`, a label the agent
  requires); tasks of orgs requiring org agents only match that org's agents.
  The best score wins. —
  [server/scheduler/filter.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/scheduler/filter.go)
- Prometheus gauges, refreshed every 500 ms: `woodpecker_pending_steps`,
  `woodpecker_waiting_steps`, `woodpecker_running_steps`,
  `woodpecker_worker_count`. Despite the names they count queue tasks
  (workflows). Served at `/metrics` behind `WOODPECKER_PROMETHEUS_AUTH_TOKEN`
  (or `_FILE`; 404 when unset), or unauthenticated on a separate listener at
  `WOODPECKER_METRICS_SERVER_ADDR`. —
  [server/metric/metrics_server.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/metric/metrics_server.go);
  [server/api/metrics/prometheus.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/api/metrics/prometheus.go);
  [cmd/server/server.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/cmd/server/server.go)

### Inferences
- The operator can turn on the metrics listener itself (it renders the
  server's environment) and read it without any user credential. That gives
  global demand, enough for one agent pool, not for several pools with
  different labels.
- Per-pool demand needs `/api/queue/info` and the matching rule above,
  discounting tasks whose concurrency group is already at its limit.

## 5. The operator has no Woodpecker API credential

### Takeaway
Everything above except Prometheus needs a Woodpecker admin. Woodpecker API
tokens are per-user JWTs; there are no service accounts. #777's
`WoodpeckerReconciler` makes no API calls today.

### Cited Findings
- `/api/queue`, `/api/agents` and their PATCH/DELETE are behind
  `session.MustAdmin()`. —
  [server/router/api.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/server/router/api.go)
- Tokens are HS256 JWTs signed with a per-user secret. —
  [shared/token/token.go](https://github.com/woodpecker-ci/woodpecker/blob/v3.21.0/shared/token/token.go)
- The official autoscaler takes a user's personal access token
  (`WOODPECKER_TOKEN`) from the UI. —
  [autoscaler README](https://github.com/woodpecker-ci/autoscaler/blob/main/README.md)

### Inferences
- Options: (a) a user-supplied admin token in a Secret, as the autoscaler
  does; (b) Prometheus only, no drain; (c) mint a token from the user hash in
  the database the operator provisions. (c) depends on Woodpecker's internal
  token format and is not worth it.

## 6. Prior art: the official autoscaler, and KEDA

### Cited Findings
- woodpecker-ci/autoscaler 2.1.0 (2026-11-16) has VM providers only: aws,
  digitalocean, hetznercloud, linode, openstack, oracle, scaleway, vultr.
  There is no Kubernetes provider. —
  [providers/](https://github.com/woodpecker-ci/autoscaler/tree/main/providers);
  [CHANGELOG](https://github.com/woodpecker-ci/autoscaler/blob/main/CHANGELOG.md)
- Its algorithm (rewritten in 2.0.0, #581): group pending and running tasks
  into label buckets; per bucket `required = ceil((Pending + Running) /
  workflowsPerAgent)`; warn on unmatched pending. Scale-down marks an agent
  `NoSchedule`, then removes it once `AgentTasksList` is empty and
  `LastWork` is older than the idle timeout; agents that never connected are
  removed after a creation timeout; drained agents can be reactivated. —
  [engine/plan.go](https://github.com/woodpecker-ci/autoscaler/blob/main/engine/plan.go);
  [engine/agents.go](https://github.com/woodpecker-ci/autoscaler/blob/main/engine/agents.go);
  [engine/cleanup.go](https://github.com/woodpecker-ci/autoscaler/blob/main/engine/cleanup.go)
- Each agent gets its own token created through the API, and providers
  black-hole cloud metadata endpoints to protect it (#688). — CHANGELOG.
- KEDA has no Woodpecker scaler: `pkg/scalers` has `forgejo_runner_scaler.go`
  and nothing for Woodpecker or Gitea. Its `prometheus` scaler on
  `woodpecker_pending_steps`, or `metrics-api` on `/api/queue/info`
  (`stats.pending_count`, admin token), would work for one global pool. —
  [kedacore/keda pkg/scalers](https://github.com/kedacore/keda/tree/main/pkg/scalers)

## Gaps

- Whether the SIGTERM path finishes deleting step Pods, the PVC and the
  Service within the 5 s shutdown context, or leaves them behind.
- Whether a requeued task (after SIGKILL) collides with leftover objects
  from its first attempt; names derive from the task UUID.
- Whether a stateless system agent re-registers cleanly when its container
  restarts in place (same hostname, new record).
- No upstream design or PR yet for #7652.
