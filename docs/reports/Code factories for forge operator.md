# Turn forge-operator into a self-hosted code factory

"Code factories" are platforms in which AI coding agents, not humans, produce most branches and pull requests. They come in two layers. **Execution platforms** (GitHub Copilot cloud agent, OpenAI Codex cloud, Cursor cloud agents and Automations, GitLab Duo Agent Platform, Factory, Devin, Jules) run an agent in an ephemeral sandbox and hand back a branch or PR. **Agent-native git hosting** (Cursor Origin, Pierre Code Storage, Cloudflare Artifacts, and OpenAI's internal Pando backend) exists because classic forges buckled under agent volume or went down too often. All of them converge on the same seven forge-side primitives: a non-human identity, scoped short-lived credentials, an ephemeral sandbox with an egress allowlist, a pre-baked environment, event and schedule triggers, PR hand-back under branch protection, and MCP tool access with audit attribution. No commercial vendor offers a *self-hosted* agent-native forge, so a Kubernetes operator for Gitea and Forgejo is unusually well placed to fill the gap. forge-operator already covers more of this than it might seem: it has `User` access tokens, `Repo` branch protections and webhooks, and Ephemeral `Runner`s with a Kubernetes backend and job webhooks. The highest-value additions are bot identities with rotating, repo-scoped tokens; an agent profile on `Runner` with Cilium FQDN egress and a RuntimeClass; a managed MCP server; audit logging; and, later, an `AgentRun` CRD built on kubernetes-sigs/agent-sandbox. Gitea is now the more agent-friendly upstream: it has bot accounts, OSS audit logging and an official MCP server, and Actions OIDC is merged for 29.0. Forgejo is ahead on identity, with repo-scoped tokens and JWT "Authorized Integrations". Its governance rejects AI-authored contributions, so Forgejo parity will mostly have to come from the operator and anvil.

## Agent volume split the market into executors and new git hosts

The execution layer has standardised on "task in, sandbox, PR out". **GitHub's Copilot cloud agent** runs either in an Actions-based environment with a **59-minute hard cap** that supports self-hosted runners, or in a newer cloud sandbox that honours repo and org firewall allowlists. It is triggered from issues, PRs, security alerts and scheduled or event "Automations", it opens one PR per task, and it supports repo-level MCP servers ([GitHub docs](https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent)). **GitLab Duo Agent Platform** went GA on 15 Jan 2026 ([GitLab](https://about.gitlab.com/press/releases/2026-01-15-gitlab-announces-duo-agent-platform-general-availability/)). Its design is the closest template for a self-hosted forge: flows commit through **service accounts**, run as CI jobs on **runners tagged `gitlab-duo`**, and stall if push rules block the service account ([GitLab docs](https://docs.gitlab.com/administration/gitlab_duo/configure/transition-to-the-agent-platform/)). Scheduled automations each get a dedicated service account so that audit events separate agent from human activity ([iTWire](https://itwire.com/business-it-news/security/new-gitlab-agentic-automations-clear-the-security-backlog-and-do-up-to-twice-the-work-for-the-same-cost)). **OpenAI Codex cloud** runs setup scripts with internet access, then blocks the agent phase's internet by default, with per-environment domain and HTTP-method allowlists enforced through a proxy ([OpenAI](https://developers.openai.com/codex/cloud/agent-internet)). **Cursor Automations** start an agent in a fresh VM on schedules or on GitHub, GitLab, Slack, Linear or webhook events ([Cursor](https://cursor.com/docs/cloud-agent/automations)); Enterprise customers can back them with their own Vercel microVMs ([Vercel](https://vercel.com/docs/sandbox/ecosystem/cursor)).

On self-hosting, the execution vendors run from partial to full. Factory Private claims VPC, on-prem and air-gapped deployment ([AlphaSignal](https://alphasignal.ai/news/factory-private-brings-autonomous-coding-droids-inside-enterprise-networks)). Devin offers a single-tenant VPC, but its reasoning layer stays in Cognition's cloud ([Warp](https://www.warp.dev/articles/reliable-software-factory-vendors-at-scale)). Both claims come from secondary sources the researchers did not check against vendor docs.

The hosting layer is newer and entirely SaaS. **Cursor Origin** launched in early beta during the week of 18 Aug 2026, on the same day as a six-hour GitHub outage ([TechCrunch](https://techcrunch.com/2026/08/18/cursor-capitalizes-on-github-frustration-launches-rival-hosting-platform/)). Its docs cover repos, PRs, "Code Tours" for reviewers and an app ecosystem. They say nothing about branch protection, merge queues, webhooks, audit or self-hosting, and the promised "agent native" features are still unannounced ([Origin docs](https://docs.grok.com/build/agents-window/origin)). **Pierre Code Storage** sells white-label git storage that claims "millions of new repos a day" ([Pierre](https://code.storage/changelog/introducing-code-storage)). OpenAI has announced it is acquiring Pierre, but the closing date is unconfirmed. **Cloudflare Artifacts** makes every repo a Durable Object, targets "tens of millions of repos" (one per session or fork), and mints per-repo tokens and read-only review forks ([Cloudflare](https://blog.cloudflare.com/artifacts-git-for-agents-beta/)).

The best-documented account of agent scale breaking git is **OpenAI's Pando**. Codex-driven work pushed monorepo merge reliability **below 90%** at times. Pando answered with blob-stored packfiles, per-branch compare-and-swap refs, trunk-only ref advertisement and regional caches. It cut median push latency by about 80% and serves about 1 PB a day; it is internal, with no product announced ([OpenAI](https://openai.com/index/scaling-git-at-openai/)). The secondary claims of 99.99% merge reliability and a 2,442% rise in commits did not come from OpenAI's post and should be treated as unverified ([The New Stack](https://www.thenewstack.io/openai-pando-git-backend/)). Separately, an **OpenAI public GitHub competitor** remains a March 2026 rumour from The Information that Reuters could not verify ([Tom's Hardware](https://www.tomshardware.com/tech-industry/openai-building-github-alternative-after-outages-disrupted-engineers)).

| Platform | Layer | Agent identity | Sandbox and egress | Self-host | Evidence quality |
|---|---|---|---|---|---|
| Copilot cloud agent | Execution | Copilot bot, co-authored commits, `copilot/*` branches | Actions (59 min) or cloud sandbox with firewall | Self-hosted runners only | Verified (identity details from 2025 docs, not re-fetched) |
| GitLab Duo flows | Execution | Per-flow service account, composite identity | CI job on `gitlab-duo` runners | Yes (self-managed) | Search summaries |
| Codex cloud | Execution | GitHub app via `@codex` | Container, internet off by default, proxy allowlist | No | Search summary |
| Cursor Automations | Execution | Cursor app | VM per run; BYO Vercel microVM (Enterprise) | Compute only | Search summary |
| Factory / Devin | Execution | Vendor app | VM per session | VPC / air-gapped (Factory) | Secondary |
| Cursor Origin | Hosting | Undocumented | n/a | No | Verified |
| Pierre / Cloudflare Artifacts | Git substrate | Per-repo tokens | n/a | No | Verified |
| OpenAI Pando | Internal backend | n/a | n/a | Internal only | Verified |

What the commercial field shows is that **the forge, not the agent product, is the policy enforcement point**. No platform lets agents merge to protected branches unreviewed by default; GitHub even forbids the requesting human from approving the agent's PR ([GitHub risks doc](https://docs.github.com/en/copilot/concepts/agents/coding-agent/risks-and-mitigations), from prior knowledge, not re-fetched). That is good news for forge-operator, because identity, branch protection, runners and webhooks are exactly the surfaces it already reconciles.

## Only three open-source projects speak Gitea or Forgejo natively

The open-source agent ecosystem is large but GitHub-shaped. Of more than twenty projects catalogued, only **OpenHands** (a Forgejo provider, merged in [PR #11111](https://github.com/OpenHands/OpenHands/pull/11111) in Dec 2025), **PR-Agent** (a native [`gitea_provider.py`](https://github.com/The-PR-Agent/pr-agent/tree/main/pr_agent/git_providers), which reviews PRs but does not turn issues into PRs) and **Renovate** (separate [`gitea` and `forgejo` platforms](https://github.com/renovatebot/renovate/tree/main/lib/modules/platform)) integrate with these forges natively. OpenHands' provider has needed a year of fixes, for plain-HTTP hosts, subpath installs and PR lists sent to `api.github.com` ([PR #17486](https://github.com/OpenHands/OpenHands/pull/17486)). That suggests it works but sees little use. Whether Gitea, as opposed to Forgejo, works through it is unconfirmed: a separate Gitea request was closed by a stale bot without a maintainer reply ([#12351](https://github.com/OpenHands/OpenHands/issues/12351)).

The blockers for everyone else are small and specific. claude-code-action [#1601](https://github.com/anthropics/claude-code-action/issues/1601) lists them. The action relies on GraphQL, and Forgejo has none (`/api/v1/graphql` returns 404). It checks a `userData.type` field that Forgejo's user API lacks. It also accepts only the `admin` and `write` permissions, while Forgejo returns `owner`. A working Codeberg fork exists, and its author reportedly runs it in production on Forgejo 15.0.3; that claim comes from a search summary. Forgejo also emits `label_updated` and `pull_request_comment` where GitHub emits `labeled` and comment events. That too comes from the same issue and a summary, not from Forgejo's docs. Forgejo and Gitea runners set `GITHUB_ACTIONS`, which misleads tools that detect the forge from the environment ([fullsend #9891](https://github.com/fullsend-ai/fullsend/pull/9891), search summary only). Codex and opencode have open or auto-closed requests, with workarounds through `gh-forgejo-shim`, `tea` or the Gitea MCP server ([codex #51474](https://github.com/openai/codex/issues/51474); [opencode #1883](https://github.com/anomalyco/opencode/issues/1883)).

| Project | Licence | Maturity (Dec 2026) | Gitea/Forgejo status | Runtime model |
|---|---|---|---|---|
| [OpenHands](https://github.com/OpenHands/OpenHands) | MIT | Very active, v1.48.0, ~95k stars, Helm chart | Native Forgejo provider; Gitea unconfirmed | Server plus sandboxes |
| [PR-Agent](https://github.com/The-PR-Agent/pr-agent) | MIT | Active, v0.51.0 | Native Gitea provider (review) | Webhook server or CI step |
| [Renovate](https://github.com/renovatebot/renovate) | AGPL-3.0 | Very active | Native `gitea` and `forgejo` | Bot, prior art for PAT scopes |
| [kagent](https://github.com/kagent-dev/kagent) | Apache-2.0 | 1.0 GA 10 Nov 2026, CNCF Sandbox | No forge integration | CRDs; gVisor or microVM actors on warm pools |
| [Coder](https://github.com/coder/coder) | AGPL-3.0 | Active | Gitea accepted but no provider ([#32588](https://github.com/coder/coder/issues/32588)) | Workspaces plus agents |
| [Claude Code](https://github.com/anthropics/claude-code) | No OSS licence | Very active | Feature requests only | CLI, headless `-p` |
| [claude-code-action](https://github.com/anthropics/claude-code-action) | MIT | Active | GitHub only; Codeberg fork works | Actions step |
| [Codex CLI](https://github.com/openai/codex) | Apache-2.0 | Very active | Feature requests only | CLI, `exec` |
| [opencode](https://github.com/anomalyco/opencode) | MIT | Very active, ~231k stars | Community Forgejo Action | CLI |
| [goose](https://github.com/aaif-goose/goose), [Gemini CLI](https://github.com/google-gemini/gemini-cli), [Cline](https://github.com/cline/cline), [Continue](https://github.com/continuedev/continue) | Apache-2.0 | Active | Forge-agnostic | CLI |
| [Dagger container-use](https://github.com/dagger/container-use) | Apache-2.0 | v0.4.2, Aug 2025 | n/a | MCP sandbox |
| [Aider](https://github.com/Aider-AI/aider), [SWE-agent](https://github.com/SWE-agent/SWE-agent) | Apache-2.0 / MIT | Releases stalled since 2025 | Git-only / none | CLI |
| [Roo Code](https://github.com/RooCodeInc/Roo-Code), [Sweep](https://github.com/sweepai/sweep), [Plandex](https://github.com/plandex-ai/plandex) | Apache / NOASSERTION / MIT | Archived, pivoted, or cloud wound down | None | Avoid |

Two conclusions follow. First, **any headless CLI agent already runs as a step on act_runner or forgejo-runner**, because both runners are workflow-compatible with GitHub Actions. What is missing is the forge-facing glue: reading the triggering issue, posting results and opening the PR. That glue can come from `tea`, a vendored shim or an MCP server baked into the runner image. Second, **kagent is the natural runtime partner, not a competitor**. It owns `Harness`, `SandboxTemplate`, `EgressPolicy` and `ModelConfig` ([kagent CRDs](https://github.com/kagent-dev/kagent/tree/main/helm/kagent-crds/templates); [Solo.io](https://www.solo.io/blog/announcing-kagent-1-0-ga)), but it has no forge integration, and nobody provides the webhook-to-agent-to-PR bridge.

On licensing, deploying MIT, Apache-2.0 or AGPL projects as unmodified images from an Apache-2.0 operator is low-risk. Claude Code itself reports no SPDX licence, so the operator should not bake it into a published image; it should install it at runtime or let users supply the image. This is an inference, not legal advice.

## Gitea leads on agent features, Forgejo leads on workload identity

The forges diverged sharply in 2026. **Gitea 28.0** (Sep 2026) added **bot accounts**, which authenticate only with tokens, cannot log in interactively and receive no notifications ([linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/)). It also added repo-scoped HTTPS **deploy tokens** (#37306), PAT regeneration (#38907) and **OSS audit logging** (#38189), which used to be Enterprise-only ([v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0)). Gitea's official **gitea-mcp** v1.13.0 exposes 48 scope-tagged tools over stdio or stateless HTTP and accepts a PAT, a per-request bearer token or OAuth 2.1 ([gitea-mcp](https://gitea.com/gitea/gitea-mcp)). Actions **OIDC workload identity** is merged for 29.0.0 but not yet released ([PR #39052](https://github.com/go-gitea/gitea/pull/39052)). Gitea PAT scopes remain coarse, per API area rather than per repo ([docs](https://docs.gitea.com/development/oauth2-provider)).

**Forgejo v15** (Apr 2026) added **repository-limited tokens**, Actions OIDC and single-job ephemeral runners ([v15](https://forgejo.org/2026-04-release-v15-0)). **v16** added **Authorized Integrations**, which accept JWTs from any `https` OIDC issuer, apply claim rules and grant token scopes, so no stored secret is needed ([v16](https://forgejo.org/2026-07-release-v16-0/); [docs](https://forgejo.org/docs/latest/user/api/authorized-integrations/)). **v17** added workflow-job webhooks and NDJSON per-step log APIs ([v17](https://forgejo.org/2026-10-release-v17-0/)). Forgejo, however, has no general audit log and only community MCP servers. Its **AI Agreement** refuses AI-generated contributions ([governance #325](https://codeberg.org/forgejo/governance/issues/325)), and Codeberg voted to ban projects that mostly consist of AI-written code ([LWN](https://lwn.net/Articles/1084404/)). Those policies bind contributions to Forgejo and use of Codeberg, not self-hosted instances. They do mean that upstream Forgejo features for agents are unlikely.

| Capability for agent workloads | Gitea (28.x; 29 pending) | Forgejo (v17) | Operator implication |
|---|---|---|---|
| Bot / non-human account | Native bot accounts (28.0) | Normal users only (not verified otherwise) | Gitea: create a bot type; Forgejo: a restricted user |
| Repo-scoped token | Deploy tokens only (git over HTTPS); PATs not repo-scoped | Repo-limited PATs (v15) | Forgejo gives true least privilege for API calls |
| Secretless auth from K8s | None confirmed | Authorized Integrations (v16), unverified with K8s SA issuer | Forgejo-first feature |
| Actions OIDC | Merged for 29.0, unreleased | Yes (v15, runner >= 12.5) | Cloud access from agent jobs |
| PAT expiry | Undocumented | Undocumented; admin can list and delete tokens (v16) | Operator must enforce rotation |
| Audit log | OSS since 28.0, off by default, 30 days, JSONL | None found | Gitea: enable and ship; Forgejo: derive via anvil |
| MCP server | Official gitea-mcp | Community forgejo-mcp | gitea-mcp against Forgejo untested |
| Merge queue | None | None | Third-party [gitea-mq](https://pkg.go.dev/github.com/Mic92/gitea-mq) or operator-built |
| Code-owner gating, auto-merge | Yes, hardened in 28.0 | Auto-merge yes | Expose in `BranchProtection` |
| Ephemeral runners | `--ephemeral` (act_runner >= 0.2.12) | `one-job` (v15) | Already used by `Runner` Ephemeral mode |
| Job-queued webhook | Not verified | Workflow-job webhooks (v17) | Already used by `Runner` |
| Checks API / annotations | No (statuses only) | No | Agents read logs, not annotations |
| Upstream stance on AI | No policy found; ships MCP | AI-authored contributions rejected | Implement Forgejo parity in operator |

One practical catch: forge-operator's default Gitea image is `gitea/gitea:1.27.3` (`api/v1/gitea_types.go`). **Bot accounts, deploy tokens and audit logging all need Gitea 28**, so a default bump is a prerequisite for most Gitea-side proposals. Gitea 28 also made `RUN_RETENTION_DAYS` a breaking default of 400 days.

## Kubernetes now has a standard sandbox, and the egress pattern is settled

**kubernetes-sigs/agent-sandbox** is the de facto primitive. It is a SIG Apps subproject under Apache-2.0, released roughly weekly (v1.0.13 on 3 Dec 2026), and its APIs are at `v1beta1` ([releases](https://github.com/kubernetes-sigs/agent-sandbox/releases)). The core `Sandbox` is one stateful pod. The extensions split responsibility: an admin owns `SandboxTemplate` and `SandboxWarmPool`, and each run gets a `SandboxClaim` with `shutdownTime`, `shutdownPolicy: Delete` and `ttlSecondsAfterFinished` ([AWS EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)). Isolation is delegated to a RuntimeClass, and the clouds differ in what they supply: GKE uses gVisor (GA 20 May 2026), OpenShift uses Kata, and EKS uses Nitro Sandboxes ([Google](https://cloud.google.com/blog/products/containers-kubernetes/bringing-you-agent-sandbox-on-gke-and-agent-substrate); [Red Hat](https://developers.redhat.com/index%2ephp/articles/2026/07/15/red-hat-build-agent-sandbox-isolated-workload-management-kubernetes)).

Three caveats shape any integration. The **default NetworkPolicy permits public-internet egress**, so AWS recommends `networkPolicyManagement: Unmanaged` plus a cluster-wide deny-all. **Pooled sandboxes all run as the template's ServiceAccount**, so per-run forge credentials must be injected after a sandbox is claimed. **Suspend terminates the pod**, and only GKE Pod Snapshots preserve memory. Open issue [#1045](https://github.com/kubernetes-sigs/agent-sandbox/issues/1045) records a startup window with open egress and **DNS exfiltration through cluster DNS**. That argues for Cilium's DNS-proxy L7 rules rather than plain CIDR rules, which forge-operator is unusually well placed to write.

The credential consensus is equally clear. The agent sends requests without credentials, and a proxy outside the sandbox attaches them, with default-deny egress making the proxy unavoidable. The IETF credential-broker draft prefers minting a short-lived scoped token ("Model B"). agentgateway argues proxy injection ("Model A") is stronger, and supports RFC 8693 token exchange ([agentgateway](https://agentgateway.dev/blog/2026-07-27-credential-injection-ai-agent-egress-cb4a/)). For forge-operator the answer is both. The forge is the one egress target it controls, so it can mint per-run, repo-scoped forge tokens natively (Model B). LLM keys should go through a gateway such as agentgateway or LiteLLM outside the sandbox namespace (Model A). Two design lessons apply to the CRDs themselves. ToolHive cut its `MCPServer` CRD from about **9,500 lines to 651** by not embedding a full PodTemplateSpec ([PR #2015](https://github.com/stacklok/toolhive/pull/2015)). kagent separates `Agent` from `ModelConfig` ([API ref](https://www.kagent.dev/docs/kagent/resources/api-ref)). The OpenTelemetry GenAI agent conventions are still in "Development" status and moved to a separate repo in June 2026, so any telemetry should pin a version ([dash0](https://www.dash0.com/knowledge/opentelemetry-genai-semantic-conventions-explained)).

## agentgateway is the front door for model and tool traffic

The egress pattern above needs a proxy outside the sandbox that holds the model keys. **agentgateway** is the strongest open-source candidate, and the facts below were checked at its `v1.8.1` tag (1 Dec 2026):

- **Governance and licence.** A Linux Foundation project under Apache-2.0, with about 6.6k stars. It releases roughly monthly (v1.7.0 on 27 Oct 2026, v1.8.0/v1.8.1 on 1 Dec 2026).
- **Architecture and images.** A Rust data plane plus a Kubernetes controller. Images are `cr.agentgateway.dev/agentgateway` and `cr.agentgateway.dev/controller`, and Helm charts are `agentgateway`, `agentgateway-crds` and `agentgateway-standalone`.
- **arm64.** `release.yml` builds both `linux/amd64` and `linux/arm64`, which meets this repo's rule that default images publish arm64.
- **CRDs.** `AgentgatewayBackend`, `AgentgatewayPolicy`, `AgentgatewayModel` and `AgentgatewayParameters` in group `agentgateway.dev`. The policy and model CRDs are still `v1alpha1`, so expect churn.
- **What it does.** It is a Gateway API implementation (`gatewayClassName: agentgateway`) that proxies LLM, MCP, A2A, HTTP and gRPC traffic. It supports JWT, RBAC and mTLS, and per-call access logs (new in 1.8). RFC 8693 token exchange is in the open-source build; the per-user token store is enterprise.
- **Not the same as kgateway.** kgateway (`kgateway-dev/kgateway`, v2.5.x) is a separate API and AI gateway. The `agentgateway.dev/docs/kubernetes/2.2.x` paths that searches return don't match agentgateway's own release numbers, so pin to release tags, not documentation paths.

agentgateway does two jobs for forge-operator:

1. **It holds the model credentials.** Agent pods send model requests with no key, and agentgateway, running outside the sandbox namespace, attaches the provider key ("Model A" above). Cilium is what forces the traffic there: the runner's egress policy allows only the forge and the gateway, and the gateway holds the keys. A proxy that agents can route around protects nothing.
2. **It fronts MCP.** `Gitea.spec.mcp` can be registered behind it, so agents reach forge tools and third-party tools through one policy point with JWT and RBAC.

It does **not** belong in the forge path. The forge is the one destination the operator controls, so forge access stays on the operator-minted, repo-scoped bot tokens ("Model B"), with no gateway hop.

**Integration shape.** The operator should **reference** agentgateway, not deploy it, the same way it uses CNPG, Zalando, Valkey and Prometheus without bundling them:

- **Phase 1:** `Runner.spec.agent.egress` takes the gateway as a Service reference.
- **Later:** a `modelGatewayRef` can accept a `Gateway` or `HTTPRoute`. The operator would create agentgateway routes only when it detects agentgateway's CRDs. Making them a hard dependency would tie the operator to a `v1alpha1` API.

Gateway access logs record model and tool calls per caller. Joined with the forge audit trail on the bot identity ([audit design](../design/anvil-forgejo-audit.md)), they show the whole chain of agent, model call and push.

## KV-cache-aware routing makes self-hosted models pay for agents

Coding agents are the best case for prefix caching. Every turn resends a large prefix that barely changes: system prompt, tool definitions, `AGENTS.md`, the file tree and the files read so far. Tasks on the same repo and commit share most of it. For self-hosted models, that only pays off if requests reach the model-server pod that already holds the prefix's KV blocks. The routing layer for this exists and has standardised:

- **Gateway API Inference Extension** (`kubernetes-sigs/gateway-api-inference-extension`, Apache-2.0, v1.6.2 on 17 Sep 2026). It defines `InferencePool` (`inference.networking.k8s.io/v1`) and an endpoint picker (EPP) that scores pods. Istio (1.27+), GKE Inference Gateway, NVIDIA Dynamo, kgateway and agentgateway implement it ([k8s blog](https://kubernetes.io/blog/2025/06/05/introducing-gateway-api-inference-extension/); [Istio](https://istio.io/latest/blog/2025/inference-extension-support/); [Dynamo](https://docs.nvidia.com/dynamo/integrations/kubernetes-integrations/gateway-api-inference-extension-gaie)). agentgateway v1.8.1 builds against the v1.6.2 API (`go.mod`, `controller/pkg/agentgateway/utils/inferencepool.go`). Its "custom" LLM provider can target an `InferencePool`, keeping token counting and prompt policies on that path ([agentgateway#1932](https://github.com/agentgateway/agentgateway/pull/1932), merged 3 Jun 2026).
- **llm-d** (`llm-d/llm-d` v1.0.0 on 20 Oct 2026; `llm-d-inference-scheduler` v1.0.0 on 16 Oct 2026, Apache-2.0) is the EPP with the routing logic. Checked at the scheduler's `v1.0.0` tag:
  - `prefix-cache-scorer` estimates each pod's cache from past routing decisions by default.
  - `precise-prefix-cache-producer` builds an index from vLLM's KV-block events over ZMQ; Red Hat says precise mode is expected to become the default ([Red Hat](https://developers.redhat.com/articles/2026/06/11/intelligent-inference-scheduling-llm-d-red-hat-ai)).
  - `prefix-cache-affinity-filter` keeps requests on the pods that hold the cache, but backs off when their TTFT degrades, which avoids hot-spotting.
  - `session-affinity-filter` with `strategy: session_id` binds a client-supplied ID (header `x-session-id` by default) to a pod, with a TTL (300s by default).
  - The repo ships an agentgateway `Gateway` manifest (`config/manifests/gateway/agentgateway/`).
  - Red Hat's reported TTFT and throughput gains are vendor benchmarks on shared-prefix workloads.

**llm-d already recognises coding agents.** Its `agent-identity` plugin (off by default) reads the session headers coding agents send: `x-claude-code-session-id` (Claude Code), `x-session-affinity` (OpenCode) and `session-id`/`session_id` (Codex), plus any `additionalSessionHeaders`. It stores the result as the `agent-identity` request attribute, which drives flow-control fairness. `session-affinity-filter` can then take that attribute as a fallback source (`sources: [{header: x-session-id}, {attribute: agent-identity}]`), so every turn of one agent session stays on one pod without a custom scorer. The header names come from llm-d's plugin README; we haven't checked them against each agent's own source.

The routing is not forge-operator's to build. The operator should never deploy vLLM, llm-d or `InferencePool`s, which belong to inference platforms with their own operators. What it controls is what makes routing work:

1. **Byte-identical prefixes.** The operator seeds the workflows and picks the runner image, so it can fix the order of the context: system prompt, then tool definitions, then repo context pinned to a commit, then the task. Agent runs on the same repo and commit then share one cached prefix instead of near-misses. The same ordering helps hosted APIs (Anthropic, OpenAI), which cache prompts on the provider's side and can't be routed to.
2. **Session and repo affinity keys.** Each runner job or `AgentRun` carries a session key (`x-session-id`), so a task's turns stay together, alongside whatever header the agent CLI sends itself. A second key for repo and commit (for example `x-forge-repo: platform/api@abc123`, read through `additionalSessionHeaders` or a fairness header) would group different tasks on one repo. Bot identities are the natural source: agentgateway can derive routing headers from the caller's JWT claims, so agents can't spoof them.
3. **Cache metrics.** Prefix-cache hit rate per repo and per bot, exposed as Prometheus metrics, makes it visible that an agent is expensive or that a repo's context isn't cacheable.

Still to verify in a spike:

- **Hit rates.** Whether the precise producer's hit rate on real agent traffic justifies its ZMQ and indexing cost over the default estimator.
- **Repo-level grouping.** Whether it helps or hurts once `prefix-cache-affinity-filter` is already grouping requests by content.
- **Header names.** Whether each agent CLI really sends the headers llm-d expects.

## Nine proposals, ordered by value per unit of risk

forge-operator's existing surface changes the starting line. `User.spec.tokens` already writes scoped PATs to Secrets. `Repo.spec.branchProtections` already has required approvals, status checks and allowlists, and `Repo.spec.webhooks` exists. `Runner` already offers `mode: Ephemeral` with `autoscaling.maxRunners` and `minIdle` (`minIdle` is Gitea only), a `Kubernetes` backend, a scale subresource and a job-queued org webhook (`api/v1/runner_types.go`). The Gitea NetworkPolicy restricts ingress only. The proposals below therefore extend existing CRDs wherever possible, and add new kinds only where a new lifecycle exists. Each must handle both forges (`isForgejo`), report a `Ready` condition through `finishStatus`, watch rather than poll, and, if new, be added to `internal/crds/apply.go`.

| # | Proposal | Shape | Priority | Effort | Risk | Gitea vs Forgejo |
|---|---|---|---|---|---|---|
| 1 | Bot identities with rotating, scoped tokens | Extend `User` | P0 | M | Low | Gitea 28 bot type; Forgejo repo-limited tokens |
| 2 | Agent runner profile: egress, RuntimeClass, timeouts, tool image | Extend `Runner` | P0 | M | Medium | Kubernetes backend not on Forgejo Ephemeral |
| 3 | Audit logging and agent attribution | `Gitea.spec.audit` + anvil | P1 | S (Gitea) / L (Forgejo) | Low / Medium | Native vs derived |
| 4 | Managed MCP server | `Gitea.spec.mcp` | P1 | S–M | Medium | gitea-mcp vs forgejo-mcp |
| 5 | Agent workflow templates seeded into repos | Extend `Repo` | P1 | S | Low | Event-name shims |
| 6 | Secretless workload identity | Extend `User` | P2 | M | High (unverified) | Forgejo v16 only today |
| 7 | Merge queue | New `MergeQueue` | P2 | L | Medium | Same on both |
| 8 | Agent-scale defaults on `Gitea` | Extend `Gitea` | P2 | S | Low | Both |
| 9 | `AgentRun` on agent-sandbox | New `AgentRun` (+ trigger) | P3 | L | High | Credential path differs |

### P0: bot identities with scoped, rotating tokens

Every commercial platform separates the agent's identity from the human who asked, and GitLab goes as far as one service account per flow. forge-operator's `User` already mints tokens. What it lacks is a non-interactive account type, expiry and rotation, and repository restriction. Gitea PATs do not document expiry, so the operator has to enforce it: a `rotateAfter` triggers rotation through the existing "delete the Secret, get a new token" path, and a grace period keeps the old token valid until consumers have rolled. On **Gitea 28+** the controller creates a native bot account. On older Gitea and on **Forgejo** it creates a user with a random, unexposed password and login disabled; anvil can enforce that directly in the DB. `repositories` maps to Forgejo v15 repo-limited tokens. On Gitea it is rejected by a status condition, or downgraded to deploy tokens for git-only access. Renovate's Forgejo PAT scope table is a ready-made least-privilege template ([Renovate](https://github.com/renovatebot/renovate/blob/main/lib/modules/platform/forgejo/readme.md)).

```yaml
apiVersion: hyperspike.io/v1
kind: User
metadata: {name: triage-bot}
spec:
  instance: {name: git}
  bot: true                       # Gitea 28: bot account; else login-disabled user
  email: triage-bot@noreply.local
  tokens:
  - name: agent
    scopes: [write:repository, write:issue, read:user]
    repositories: [platform/api]  # Forgejo v15+ only; Gitea -> condition TokenScopeUnsupported
    rotateAfter: 24h
    gracePeriod: 1h
```

The dependencies are a Gitea 28 default bump and per-forge version detection, which already exists in `runner_queue.go`. Effort is medium. The main risk is consumers that cache tokens, which the grace period mitigates.

### P0: an agent profile on `Runner`

GitHub and GitLab both run agents on their CI runner fabric, and the most transferable pattern is a runner label set aside for agents. `Runner` already does ephemeral, job-per-pod work; it is missing the security envelope that agent jobs need. The `agent` block below renders a **CiliumNetworkPolicy with `toFQDNs` and DNS L7 rules** that allow only the forge Service, an LLM gateway and named package mirrors. It sets a RuntimeClass (gVisor or Kata) on job pods and an active deadline, mirroring Copilot's 59-minute cap. It also uses a tools image preloaded with `tea`, an MCP client config and the user's chosen CLI agent; the operator never ships proprietary binaries. With a plain-NetworkPolicy fallback for non-Cilium clusters, this one extension makes forge-operator's runners as safe a home for agents as Codex cloud's proxy-gated containers.

```yaml
kind: Runner
spec:
  mode: Ephemeral
  backend: Kubernetes
  labels: ["agent:kubernetes://ghcr.io/acme/agent-tools:1.4"]
  agent:
    runtimeClassName: gvisor
    activeDeadlineSeconds: 3600
    egress:
      allowForge: true
      fqdns: ["llm-gateway.ai.svc", "proxy.golang.org"]
      dnsVisibility: true
    tokenFrom: {userRef: triage-bot, token: agent}   # injected per job
```

The forges behave differently here. On Forgejo, Ephemeral runners use forgejo-runner, which does not support the Kubernetes backend (`api/v1/runner_types.go`). The RuntimeClass and egress policy must therefore apply to the Docker-in-pod runner itself, a weaker boundary that the docs should state plainly. Effort is medium. The risk is medium, because a FQDN policy that is too strict breaks dependency installs.

### P1: audit logging and agent attribution

GitLab sells the separation of agent from human audit events as a feature.

**Gitea** ships audit logging in the open-source edition from 28.0.0. It was Enterprise-only before that, and is absent from the operator's current default, 1.27.3. [go-gitea/gitea#38189](https://github.com/go-gitea/gitea/pull/38189) was merged on 2026-09-12 with milestone 28.0.0. The `v28.4.0` tag carries `models/audit/` and `cmd/audit.go`, plus an `[audit]` section in `app.example.ini` (`RECORD_OUTPUT`, `RETENTION_DAYS`) with a `cron.delete_old_audit_events` task. It records admin, org, repo and user events, filterable by actor, action and origin, and exports JSONL. It is off by default. A `Gitea.spec.audit` block would turn it on through `app.ini`, set retention, and optionally send the output to stdout for a log pipeline.

**Forgejo** has no audit log as of v17. The feature request [forgejo#6982](https://codeberg.org/forgejo/forgejo/issues/6982) has been open since 2025-02-18. The only implementation, [forgejo#13118](https://codeberg.org/forgejo/forgejo/pulls/13118) (an opt-in `[audit]` section, an `audit_event` table and an admin page), was disclosed as AI-assisted, held under the AI Agreement, and closed as inactive on 2026-08-09. Upstream is unlikely to fill this soon, so anvil has to derive the trail. Three sources each cover a different part of it:

| Need | pgaudit | anvil reading the DB | Forgejo access log |
|---|---|---|---|
| What changed (token created, 2FA off, member added) | Raw SQL | Typed rows | Request path only |
| Which forge user did it | No: always the forge's DB role | Partly (owner columns, not always the doer) | Yes, `{{.Identity}}` in the default template |
| Source IP and user agent | No | No | Yes, given trusted reverse-proxy settings |
| Sign-ins | No | No (only `last_login_unix` changes) | Yes, `POST /user/login` and its status |
| Writes that bypass the forge (psql, anvil itself) | Yes | Yes | No |

The proposed design:

1. **What changed.** Logical decoding (pgoutput) in anvil, over an allowlist of security tables: `access_token`, `two_factor`, `webauthn_credential`, `user`, `email_address`, `org_user`, `team_user`, `collaboration`, `protected_branch`, `login_source`, `oauth2_application`, `public_key`. Logical decoding is used rather than polling, which misses rows created and deleted between polls.
2. **Who did it, and from where.** Forgejo's access log, enabled through the rendered `app.ini`. anvil reads it and correlates each request with the change it caused, by time and target.
3. **Writes that bypass the forge.** pgaudit, narrowed to role and DDL events or writes on the same tables. The operator's Zalando Postgres already preloads `pgaudit` (`internal/controller/gitea_controller.go`) but sets no `pgaudit.log`, so it records nothing today.
4. **Output.** JSONL in the shape of Gitea 28's export, so one consumer reads both forges, plus Prometheus counters labelled bot or human, with bot status taken from `User` CRs.

The design has these limits:

- **Correlation is best effort.** Matching a request to a change by time is uncertain for concurrent changes. Failed sign-ins and secret reads leave no row to match.
- **Logical decoding needs Postgres changes.** It requires `wal_level=logical` and a replication slot. The slot retains WAL while anvil is down, so cap it with `max_slot_wal_keep_size`.
- **Hashes must not reach the trail.** Token and password hash columns, and pgaudit parameter logging, must be redacted.
- **The forge's DB role is `superuser`,** so pgaudit cannot stop it from turning auditing off. Tightening the role is worth doing regardless.
- **External databases may lack these features.** With a database the operator doesn't manage, only the access-log source is guaranteed.

The Gitea path is small. The Forgejo path is large, and it tracks the Forgejo schema, which `make check-forgejo` already guards.

### P1: a managed MCP server per forge

MCP is the only cross-vendor agent interface the research found, and it gives agents a policy point instead of raw API access. A `Gitea.spec.mcp` block deploys **gitea-mcp** in stateless HTTP mode. Agents then present their own bot token on each request, so one shared server stays multi-tenant. The block also supports read-only mode, a cert-manager certificate, an ingress NetworkPolicy limited to agent namespaces, and an optional OAuth 2.1 mode. For **Forgejo**, the operator either packages the community forgejo-mcp, which publishes signed OCI images ([README](https://cdn.jsdelivr.net/gh/goern/forgejo-mcp@main/README.md)), or verifies gitea-mcp against Forgejo's mostly compatible API first. That compatibility is **unverified**, so it is the first spike to run. Following ToolHive's lesson, the spec should expose image, replicas, resources and `readOnly` only, never a PodTemplateSpec. Whether both images publish linux/arm64 was not checked; the repo requires that for any default image the operator deploys.

```yaml
kind: Gitea
spec:
  mcp:
    enabled: true
    readOnly: false
    oauth: false            # per-request bearer tokens from bot Users
    clientsFrom: [{namespaceSelector: {matchLabels: {agents: "true"}}}]
```

### P1: seeding agent workflows into repos

This is the cheapest path to a working issue-to-PR loop: a `Repo.spec.agentWorkflows` list that commits versioned workflow templates. One template handles issue-to-PR on `issues: labeled`. It must also handle Forgejo's `label_updated`, and use `tea` or MCP instead of GraphQL. Another runs PR review through PR-Agent's Gitea provider. Each template carries `runs-on: agent` and the bot token as an Actions secret, which `Repo` already manages. Effort is small. The risk is that the forges' event names drift; these were not checked against official docs.

### P2: secretless workload identity on Forgejo

Forgejo v16's Authorized Integrations accept JWTs from any `https` OIDC issuer under claim rules. The operator could register the cluster's ServiceAccount issuer for a bot `User`, pin `sub=system:serviceaccount:<ns>:<sa>`, and let agent pods call Forgejo with a projected token: no stored secret at all. This mirrors how forge-operator already binds IRSA, GKE and Azure workload identity to Gitea's ServiceAccount. The researchers did not verify that a Kubernetes SA token passes Forgejo's issuer checks, which require an `https` issuer and a `jwks_uri` on the same host. minikube in particular would need issuer work. On Gitea it is unavailable until an equivalent ships, and Actions OIDC in 29.0 covers only jobs, not arbitrary pods. Treat this as a spike before committing to an API.

### P2: a merge queue

Many concurrent agent PRs into one branch cause storms of serial rebases and CI runs, and **neither forge has a merge queue**. A `MergeQueue` CRD targeting a `Repo` and branch would serialize or batch PRs labelled `queue`. For each batch it would rebase onto the base branch, wait for the required statuses, then merge with auto-merge, which Gitea 28 hardened to validate the head commit. It would watch PR and status webhooks rather than poll. The cheaper alternative is to deploy [gitea-mq](https://pkg.go.dev/github.com/Mic92/gitea-mq), which already supports both forges but has only about 34 stars. Build a controller only if gitea-mq proves insufficient. Effort is large. The risk is medium: Gitea cannot resolve conflicts through its API ([forum](https://forum.gitea.com/t/can-i-resolve-pr-merge-conflicts-using-only-the-gitea-api-or-web-ui/12071)), so a conflicted PR has to be bounced back to its agent.

### P2: agent-scale defaults on `Gitea`

The research found no benchmarks of either forge under agent push rates, but anecdotal pain points line up with the inferred risks from Pando. The issue indexer queue backs up under bleve ([Cloudron forum](https://forum.cloudron.io/topic/8423/issue-indexer-queue-not-getting-processed-8000-unfinished-jobs)), and many short-lived branches inflate ref counts. A `Gitea.spec.profile: agents` preset could set Valkey-backed queues, an external or DB indexer, branch deletion after merge, Actions run retention and scheduled `git gc`, all through the existing `app.ini` passthrough. Effort is small. Its value is unmeasured, so pair it with a load test.

### P3: `AgentRun` on agent-sandbox

This is the full code-factory primitive: one task, one sandbox, one PR. The controller would create a `SandboxClaim` against an admin-owned `SandboxTemplate`, with `shutdownPolicy: Delete` and a TTL. It would mint a per-run repo-scoped token from a bot `User`: a Forgejo repo-limited token, or on Gitea a scoped PAT revoked when the run finishes, enforced through anvil if needed. That token would be injected after the claim, because pooled sandboxes share the template ServiceAccount. The controller would set `networkPolicyManagement: Unmanaged` and write its own CiliumNetworkPolicy. Finally, it would report `Ready` and `Succeeded` conditions with the PR URL. An `AgentTrigger` (or `Repo.spec.agentTriggers`) would turn forge webhooks such as labels, `@bot` mentions and schedules into `AgentRun`s. That is the event bridge neither kagent nor OpenHands provides. The agent itself should come from a referenced image or a kagent `Harness` rather than being owned by forge-operator, and the model from a gateway reference, following kagent's `ModelConfig` split.

```yaml
apiVersion: hyperspike.io/v1
kind: AgentRun
spec:
  repo: {name: api}
  issue: 4211
  identity: {userRef: triage-bot}
  sandboxTemplateRef: {name: agent-gvisor}     # agents.x-k8s.io
  image: ghcr.io/acme/agent-tools:1.4          # user-supplied harness
  modelGatewayRef: {name: llm-gateway}
  timeout: 1h
status:
  conditions: [{type: Ready}, {type: Succeeded}]
  pullRequest: https://git.example.com/platform/api/pulls/88
```

agent-sandbox is weekly-released `v1beta1` software, and vendors still ship `v1alpha1` skews, so pin the version and detect it at runtime. Effort is large and risk high. The P0 runner profile captures most of the value first, since job-per-pod on an ephemeral runner is already an agent sandbox. Ship `AgentRun` only once users need sessions longer or more interactive than a CI job allows.

## Claims to treat as unverified

Several load-bearing claims rest on secondary sources or were flagged by the researchers, and they should be checked before any design commits to them.

| Claim | Status in notes |
|---|---|
| OpenAI building a public GitHub competitor | Rumour (The Information via Reuters, unverified) |
| Pando 99.99% merge reliability; +2,442% commits | Secondary press, not in OpenAI's post |
| OpenAI acquiring Pierre; Lovable creates >8M repos/week | Search summary / company claim |
| Factory Private air-gapped; Devin VPC with cloud reasoning | Secondary comparison articles |
| Copilot `copilot/*` branches, approver restriction | Prior knowledge, not re-fetched |
| Jules GA date | Conflicting sources |
| Daytona went closed-core in June 2026 | Secondary only |
| Forgejo event names `label_updated`, `pull_request_comment` | From an issue thread, not official docs |
| claude-code-action fork in production on Forgejo 15.0.3 | Search summary |
| gitea-mcp works against Forgejo | Untested |
| Forgejo Authorized Integrations accept a K8s SA issuer | Unverified |
| Gitea 28 bot accounts restrictable per repo; PAT expiry on either forge | Docs silent |
| Gitea audit log API (configuration and cleanup cron confirmed in v28.4.0) | API unconfirmed |
| Forgejo access log identifies the user for API-token requests | Default template has `{{.Identity}}`; token requests not tested |
| kagent 1.0 API version; Agent Substrate licence | Unconfirmed |
| OpenHands Forgejo provider works with Gitea | Unconfirmed |
| Agent CLIs send `x-claude-code-session-id`, `x-session-affinity`, `session-id` | From llm-d's `agent-identity` README, not the agents' own source |
| llm-d prefix-caching TTFT and throughput gains | Vendor benchmarks on shared-prefix workloads |
| agentgateway caller identity in access logs | New in 1.8; untested with bot JWTs |

## Phase plan

Each phase ships on its own and is worth having even if later phases never land. Spikes come before the API they would shape. Each item is one PR, or a few, and follows the usual rules: per-forge handling, `finishStatus` conditions, watches rather than polling, docs in the same PR, and regenerated manifests, chart and API reference.

### Phase 0: prerequisites

- **Raise the default Gitea image to 28.x.** Bot accounts, deploy tokens and audit logging all need it. Check the 28.0 breaking changes: version scheme, `RUN_RETENTION_DAYS` defaulting to 400 days, and migration-proxy egress rules. Then update `docs/gitea/upgrading.md` and the anvil Gitea backend's schema check (`GITEA_IMAGE` integration run).
- **Forge feature detection.** Generalise the version detection in `runner_queue.go` into a capability set (bot accounts, repo-limited tokens, audit, OIDC) that controllers consult. Missing features are reported as conditions rather than errors.
- **Spike: gitea-mcp against Forgejo.** Run a tool-by-tool pass against Forgejo v17 and check arm64 images for gitea-mcp and forgejo-mcp. This decides how Phase 2's MCP work handles Forgejo.
- **Spike: Forgejo Authorized Integrations with the cluster's ServiceAccount issuer** on minikube and on one cloud cluster (EKS or GKE). This decides whether Phase 3's workload identity work goes ahead.
- **Spike: agentgateway in front of agent runners.** Run agentgateway v1.8.x on minikube with injected provider keys. Agent jobs get no key, and Cilium egress allows only the forge and the gateway. Confirm that the 1.8 access logs identify the caller's bot JWT. If an inference pool is available, add llm-d's EPP with `agent-identity` and `session-affinity-filter`, and measure prefix-cache hit rate across repeated agent runs on one repo.

### Phase 1: identities and a safe runner (P0)

- **Bot `User`s.** Add `bot`, `tokens[].repositories`, `rotateAfter` and `gracePeriod`. Gitea 28 uses a native bot account; Forgejo and older Gitea use a login-disabled user, enforced through anvil. Repo-limited tokens work on Forgejo v15+; on Gitea, the controller sets a `TokenScopeUnsupported` condition.
- **`Runner.spec.agent`.** A RuntimeClass, an active deadline, Cilium FQDN and DNS egress with a plain NetworkPolicy fallback, and token injection from a bot `User`. Document the weaker boundary for Forgejo Ephemeral runners, which have no Kubernetes backend.
- **Model gateway reference.** `Runner.spec.agent.egress.gateway` names the gateway Service. The egress policy allows it and the forge only, and job pods get its URL as the model base URL, with no provider key.
- **Docs.** A new `docs/gitea/agents.md`: bot users, the agent runner profile, and an agentgateway recipe outside the sandbox namespace (LiteLLM as an alternative).

Phase 1 is done when an issue-labelled workflow on an agent runner can push a branch and open a PR as a bot, and cannot reach anything but the forge and the gateway.

### Phase 2: audit, MCP and workflows (P1)

- **Gitea audit.** `Gitea.spec.audit` turns on the native log, sets retention and selects the output.
- **Forgejo audit in anvil.** Logical decoding over the table allowlist, access-log correlation, narrowed pgaudit, and JSONL in Gitea's export shape. This needs `wal_level=logical` and a slot cap on the managed Postgres, and redaction tests. Split it into two PRs: the change feed first, then correlation.
- **`Gitea.spec.mcp`.** Deploy gitea-mcp, or forgejo-mcp depending on the Phase 0 spike, in stateless HTTP mode with per-request bot tokens, cert-manager TLS and ingress limited to agent namespaces. Keep the spec small: no PodTemplateSpec.
- **`Repo.spec.agentWorkflows`.** Seed versioned issue-to-PR and PR-review templates. Verify Forgejo's event names against a live instance before writing them. The templates and runner image fix the prompt prefix order (system prompt, tools, repo context at a pinned commit, task) so prefix caching works, self-hosted or hosted.
- **MCP behind the gateway.** Document registering `Gitea.spec.mcp` behind agentgateway, so agents reach forge and third-party tools through one JWT/RBAC policy point.

### Phase 3: scale and secretless identity (P2)

- **Workload identity on Forgejo**, if the Phase 0 spike passed: register the ServiceAccount issuer and claim rules on a bot `User`.
- **Merge queue.** Document deploying gitea-mq first, and build a `MergeQueue` controller only if it falls short. Conflicted PRs go back to the agent.
- **`Gitea.spec.profile: agents`.** Valkey queues, a DB or external indexer, branch deletion after merge, run retention and scheduled `git gc`. Pair it with a load test (many small pushes and short-lived branches) on the minikube kvm2 environment, so the preset is backed by numbers.
- **Inference affinity.** Agent jobs send `x-session-id` per job, plus a repo-and-commit key. `modelGatewayRef` accepts a `Gateway` or `HTTPRoute`, and agentgateway routes are created only when its CRDs are present. Add cache hit-rate metrics per repo and bot. llm-d and `InferencePool`s stay the user's to run; the docs give an llm-d recipe.

### Phase 4: `AgentRun` (P3)

- **`AgentRun`.** Built on kubernetes-sigs/agent-sandbox `SandboxClaim`, with the version pinned and detected at runtime. The controller writes its own CiliumNetworkPolicy, injects a per-run token after the claim, and reports the PR URL. Add the new CRDs to `internal/crds/apply.go`.
- **`AgentTrigger`, or `Repo.spec.agentTriggers`.** Turn labels, mentions and schedules into `AgentRun`s.
- **Entry criteria.** Start only once agent-sandbox's API has stopped changing, and once users need sessions longer or more interactive than a CI job.

## Conclusion

The code-factory market has turned the forge back into the control plane. Agents are cheap and interchangeable, but identity, branch protection, runners and audit decide whether their output is safe to merge, and those are exactly what an operator reconciles. forge-operator's most defensible position is not to compete with kagent or OpenHands as an agent runtime. It should be the only **self-hosted, declarative forge that is agent-ready by construction**, with bot accounts that rotate their own tokens, runners that cannot exfiltrate, and an audit trail that names the machine. The Forgejo gap is an opportunity in disguise: upstream will not build agent features, so anvil's direct DB access is the moat that delivers them anyway.

The sequencing follows the evidence. Bump the default Gitea to 28. Ship bot tokens and the runner agent profile, both of which reuse machinery forge-operator already has. Spike gitea-mcp against Forgejo and Forgejo's Authorized Integrations against a Kubernetes issuer, before designing APIs around either. Defer `AgentRun` until agent-sandbox's API stops moving and users have outgrown the job-per-pod model.
