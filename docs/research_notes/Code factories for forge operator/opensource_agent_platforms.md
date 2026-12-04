# Open-source, self-hostable coding-agent platforms and runners for Gitea/Forgejo on Kubernetes (as of 2026-12-04)

Method note: repository statistics (stars, licence SPDX id, last push, latest release) were pulled from the GitHub REST API on 2026-12-04 with `gh api repos/<repo>` and `.../releases/latest`. Issue and PR facts come from `gh issue view` / `gh pr view` on the linked items. Star counts are a snapshot.

### Catalogue snapshot (GitHub API, 2026-12-04)

| Project | Repo (current) | Licence | Stars | Latest release | Backing org | Gitea/Forgejo status |
|---|---|---|---|---|---|---|
| OpenHands | OpenHands/OpenHands (was All-Hands-AI) | MIT | 94,874 | v1.48.0, 2026-12-02 | All Hands AI | Native Forgejo provider since Dec 2025 |
| SWE-agent | SWE-agent/SWE-agent | MIT | 20,920 | v1.1.0, 2025-05-22 | Princeton/Stanford academic | None (GitHub issue URLs) |
| mini-swe-agent | SWE-agent/mini-swe-agent | MIT | 10,302 | v2.4.6, 2026-07-23 | same | None built in |
| Aider | Aider-AI/aider | Apache-2.0 | 50,367 | v0.86.0, 2025-08-09 (last push 2026-05-22) | individual (Paul Gauthier) | Forge-agnostic CLI (git only) |
| goose | aaif-goose/goose (was block/goose) | Apache-2.0 | 57,299 | v1.61.1, 2026-11-26 | Agentic AI Foundation (Linux Foundation); originally Block | Forge-agnostic CLI |
| Cline | cline/cline | Apache-2.0 | 72,058 | v4.1.28, 2026-11-26 | Cline Bot Inc. | Forge-agnostic (CLI in `apps/cli`) |
| Roo Code | RooCodeInc/Roo-Code | Apache-2.0 | 24,231 | v3.54.0, 2026-05-15 | Roo Code Inc. | **Repo archived** |
| Claude Code | anthropics/claude-code | **No OSS licence** (SPDX null; proprietary) | 158,083 | v2.1.336, 2026-12-03 | Anthropic | Open feature requests only |
| claude-code-action | anthropics/claude-code-action | MIT | 10,200 | v1 tag, 2025-08-26 (pushed 2026-12-03) | Anthropic | GitHub only; Codeberg fork for Forgejo |
| OpenAI Codex CLI | openai/codex | Apache-2.0 | 137,313 | rust-v0.174.0, 2026-12-04 | OpenAI | Open feature requests only |
| codex-action | openai/codex-action | Apache-2.0 | 1,317 | (no GitHub release object) | OpenAI | GitHub-oriented |
| opencode | anomalyco/opencode (was sst/opencode) | MIT | 230,996 | v2.4.4, 2026-12-03 | Anomaly (ex-SST) | Community Forgejo Actions integrations |
| Gemini CLI | google-gemini/gemini-cli | Apache-2.0 | 109,593 | v0.72.0, 2026-12-02 | Google | Forge-agnostic CLI |
| Continue | continuedev/continue | Apache-2.0 | 36,620 | v2.0.0-vscode, 2026-06-19 | Continue Dev Inc. | Forge-agnostic `cn` CLI |
| Sweep | sweepai/sweep | NOASSERTION | 7,698 | last push 2025-09-18 | Sweep AI | Pivoted to a JetBrains assistant |
| Plandex | plandex-ai/plandex | MIT | 15,938 | cli/v2.2.1, 2025-07-16 (last push 2025-10-03) | Plandex Inc. | Cloud wound down 2025-10-03 |
| kagent | kagent-dev/kagent | Apache-2.0 | 4,629 | v1.0.1, 2026-11-12 (1.0 GA 2026-11-10) | Solo.io; CNCF | No forge integration; runs Claude/Codex harnesses |
| Dagger | dagger/dagger | Apache-2.0 | 16,674 | v0.21.12, 2026-11-17 | Dagger Inc. | Forge-agnostic engine |
| container-use | dagger/container-use | Apache-2.0 | 4,113 | v0.4.2, 2025-08-19 | Dagger Inc. | n/a (MCP sandbox for agents) |
| PR-Agent | The-PR-Agent/pr-agent (was Codium-ai/qodo-ai) | MIT | 16,867 | v0.51.0, 2026-11-30 | community (spun out of Qodo) | **Native `gitea_provider.py`** |
| Coder (Agents) | coder/coder | AGPL-3.0 | 17,555 | v2.39.5, 2026-11-24 | Coder Technologies | Gitea provider proposed, not merged |
| Renovate (prior art) | renovatebot/renovate | AGPL-3.0 | 23,395 | 45.15.1, 2026-12-04 | Mend.io | **Native `gitea` and `forgejo` platforms** |

Sources for the table: [OpenHands](https://github.com/OpenHands/OpenHands), [SWE-agent](https://github.com/SWE-agent/SWE-agent), [mini-swe-agent](https://github.com/SWE-agent/mini-swe-agent), [aider](https://github.com/Aider-AI/aider), [goose](https://github.com/aaif-goose/goose), [cline](https://github.com/cline/cline), [Roo-Code](https://github.com/RooCodeInc/Roo-Code), [claude-code](https://github.com/anthropics/claude-code), [claude-code-action](https://github.com/anthropics/claude-code-action), [codex](https://github.com/openai/codex), [codex-action](https://github.com/openai/codex-action), [opencode](https://github.com/anomalyco/opencode), [gemini-cli](https://github.com/google-gemini/gemini-cli), [continue](https://github.com/continuedev/continue), [sweep](https://github.com/sweepai/sweep), [plandex](https://github.com/plandex-ai/plandex), [kagent](https://github.com/kagent-dev/kagent), [dagger](https://github.com/dagger/dagger), [container-use](https://github.com/dagger/container-use), [pr-agent](https://github.com/The-PR-Agent/pr-agent), [coder](https://github.com/coder/coder), [renovate](https://github.com/renovatebot/renovate).

## Which projects already support Gitea or Forgejo as the forge, and how hard is adding it?

### Takeaway
Only three projects in scope ship native Gitea/Forgejo forge integration: **OpenHands** (a Forgejo provider, merged Dec 2025 and still being fixed through late 2026), **PR-Agent** (a Gitea provider, review only, not issue-to-PR) and **Renovate** (separate `gitea` and `forgejo` platforms, the reference for bot-driven PRs). Anthropic's claude-code-action, OpenAI's Codex, opencode and Coder support only GitHub/GitLab upstream. Each has open requests and community forks or shims that show the port is small: the main blockers are GraphQL (Gitea and Forgejo have none), different webhook event names and differences in user and permission fields.

### Cited Findings
**OpenHands**
- OpenHands PR #11111 "Forgejo integration" was merged 2025-12-27. It "Brings Forgejo (Codeberg/self-hosted) into parity with our GitHub/GitLab integrations so users can browse repos, fetch issues/PRs", "Wires Forgejo into ProviderType, provider mappings, and resolver factories while removing Codeberg-only assumptions via configurable base URLs", and "Implements the missing PR operations (create/request reviewers) plus richer resolver helpers (issue/PR comments and grouped review threads)". It addresses issue #9354 "Gitea/Forgejo Support". — [PR #11111](https://github.com/OpenHands/OpenHands/pull/11111); [Issue #9354](https://github.com/OpenHands/OpenHands/issues/9354)
- Follow-up fixes: "preserve HTTP protocol for self-hosted Gitea/Forgejo instances" (merged 2026-01-15, [PR #12439](https://github.com/OpenHands/OpenHands/pull/12439)); "Forgejo/Gitea clone failure when hosted under a subpath" (merged 2026-06-22, [PR #14930](https://github.com/OpenHands/OpenHands/pull/14930), [issue #14927](https://github.com/OpenHands/OpenHands/issues/14927)); "query the Forgejo host for Forgejo PR and issue lists" (merged 2026-09-17, [PR #17486](https://github.com/OpenHands/OpenHands/pull/17486)). The last of these fixed a bug where the UI's PR and issue lists for Forgejo were sent to the hardcoded `https://api.github.com` ([issue #17484](https://github.com/OpenHands/OpenHands/issues/17484)).
- A separate "Gitea Support" request ([#12351](https://github.com/OpenHands/OpenHands/issues/12351)) says that entering a Gitea host as a GitHub/GitLab host was rejected by the web UI. The stale bot closed it on 2026-05-24 without a maintainer reply. Users seem to reach Gitea through the Forgejo provider (the PR titles say "Forgejo/Gitea"), but I found no official doc confirming that Gitea is supported through it.
- An earlier community PR "[feat] Add gitea integration" was closed unmerged on 2025-10-05. — [PR #10278](https://github.com/OpenHands/OpenHands/pull/10278)
- Third party: "ForgeHands" (BelphegorPrime/forgeHands, MIT, 0 stars) connects Forgejo, Gitea or GitLab to OpenHands. It triggers on labels and handles Gitea's `label_updated` event. It is very immature. — [forgeHands](https://github.com/BelphegorPrime/forgeHands)

**Claude Code / claude-code-action**
- claude-code-action issue #1601 (open, 2026-08-05), "Support Forgejo/Gitea as a platform — a working fork exists", lists the blockers: (1) tag mode uses `octokits.graphql` only, and "Forgejo has no GraphQL API at all (`POST /api/v1/graphql` → 404)"; (2) actor validation reads `userData.type`, which Forgejo's user API lacks, so runs abort as "non-human actor"; (3) the permission check accepts only `admin`/`write`, but Forgejo returns `owner`. — [Issue #1601](https://github.com/anthropics/claude-code-action/issues/1601)
- The fork is codeberg.org/vtmocanu/claude-code-action: 4 stars, updated 2026-12-01. — [Codeberg API](https://codeberg.org/api/v1/repos/vtmocanu/claude-code-action). A search summary of #1601 says the author runs it in production on Forgejo 15.0.3, and that Forgejo sends `pull_request_comment` for review comments and `label_updated` instead of `labeled`. — [Issue #1601](https://github.com/anthropics/claude-code-action/issues/1601)
- Also open: "Feature Request: Gitea Support" ([claude-code-action #1102](https://github.com/anthropics/claude-code-action/issues/1102), 2026-03-23), "Support self-hosted Gitea (and generic Git hosts) for cloud sessions" ([claude-code #97380](https://github.com/anthropics/claude-code/issues/97380)) and "First-class Forgejo / Gitea integration across Claude Code" ([claude-code #106412](https://github.com/anthropics/claude-code/issues/106412), 2026-10-31).
- Forgejo and Gitea runners also set `GITHUB_ACTIONS`, so tools that detect the forge from environment variables pick GitHub by mistake. One project (fullsend) reordered its detection as a breaking change. — [fullsend PR #9891](https://github.com/fullsend-ai/fullsend/pull/9891) (search-result summary, not verified in depth)

**OpenAI Codex**
- Codex has open requests "Code Review: add support for self-hosted Forgejo connections" ([#51474](https://github.com/openai/codex/issues/51474)), "Support configurable Git providers and credentials for self-hosted Git servers" ([#30038](https://github.com/openai/codex/issues/30038)) and "Codex PR attachments reject canonical Gitea /pulls/ URLs" ([#55559](https://github.com/openai/codex/issues/55559)). A commenter on #51474 points to `gh-forgejo-shim`, which makes `gh` work against Forgejo. With it, the local agent's `gh` calls work, but the Code Review pane does not, because it "loads its account from OpenAI's servers through a GitHub or GitLab connector". — [#51474](https://github.com/openai/codex/issues/51474)

**opencode**
- opencode documents GitHub (Actions) and GitLab integrations. Forgejo/Gitea Actions support was requested in [#1883](https://github.com/anomalyco/opencode/issues/1883) and auto-closed 2026-04-13. A commenter described a workaround through the Gitea MCP server, and another linked a self-built Forgejo action. [#26390](https://github.com/anomalyco/opencode/issues/26390) asked upstream to document an existing community Forgejo Actions integration hosted on Codeberg ("doesn't require any code changes to opencode itself"); it was auto-closed 2026-07-09 without action. — [#1883](https://github.com/anomalyco/opencode/issues/1883), [#26390](https://github.com/anomalyco/opencode/issues/26390)

**PR-Agent / Coder / SWE-agent / kagent**
- PR-Agent's `pr_agent/git_providers/` contains `gitea_provider.py` alongside github, gitlab, bitbucket, azuredevops, gerrit and codecommit providers. — [pr-agent git_providers](https://github.com/The-PR-Agent/pr-agent/tree/main/pr_agent/git_providers)
- Coder issue #32588 (open): "`gitprovider.New` implements GitHub and GitLab. The `gitea` external auth type is accepted but returns no provider". A contributor has a draft provider covering Gitea and Forgejo. — [coder #32588](https://github.com/coder/coder/issues/32588)
- SWE-agent has no Gitea support. The only related issue, "Completely offline implementations: Gitea/GitLab+Ollama?" ([#1027](https://github.com/SWE-agent/SWE-agent/issues/1027)), closed 2025-03-16.
- kagent issue #1524 (closed 2026-03-19) fixed skills-init running ssh-keyscan only for hardcoded hosts, which broke SSH clones of skills from custom Git servers. kagent has no forge (issue/PR) integration. — [kagent #1524](https://github.com/kagent-dev/kagent/issues/1524)

**Renovate (prior art)**
- Renovate's `lib/modules/platform/` has both `gitea` and `forgejo` directories. Forgejo was added as "a standalone platform" in PR #37075 (first commit 2025-07-21). Forgejo PAT scopes: `repo` read/write, `user` read, `issue` read/write (>=1.20), `organization` read (>=1.20), plus `read:packages` for Forgejo packages; `platform=forgejo` must be set. — [Renovate platform dir](https://github.com/renovatebot/renovate/tree/main/lib/modules/platform), [forgejo readme](https://github.com/renovatebot/renovate/blob/main/lib/modules/platform/forgejo/readme.md)

### Inferences
- OpenHands is the only full agent platform (issue/PR resolver plus UI) with first-party Forgejo support. A year of bug fixes (subpath, HTTP, wrong API host) suggests it works but is not heavily exercised. Gitea should work through the Forgejo provider because the two share the `/api/v1` API, but forge-operator should test it against both.
- Porting a GitHub-API agent action to Gitea/Forgejo is mostly a REST-instead-of-GraphQL rewrite plus event-name and permission-model shims. The claude-code-action fork shows it is a small, bounded job. forge-operator could keep or vendor such a shim itself, or provision `tea`, `gh-forgejo-shim` or the Gitea MCP server in the runner image so forge-agnostic CLIs can act on the forge.
- Bot accounts are a natural fit for forge-operator's `User` CRD: Renovate's PAT scope table is a good template for scoping an agent bot's token.

### Gaps
- No official OpenHands documentation page for Forgejo setup was found (the PR said docs were "worth documenting", but I did not locate the page).
- Whether OpenHands' Forgejo provider is tested against Gitea (rather than Forgejo/Codeberg) is unconfirmed.
- The community opencode Forgejo action's URL was truncated in the issue text and was not verified.

## Do any ship Kubernetes operators, Helm charts or CRDs, and what does their runtime model look like?

### Takeaway
**kagent** is the only Kubernetes-native agent platform with CRDs. Its 1.0 (2026-11-10) adds `Harness` (Claude, Codex, kagent, or a BYO image), `SandboxTemplate`, `EgressPolicy`, `ModelConfig` and `ModelProviderConfig`, and runs agents as snapshot/resume "actors" on warm worker pools in gVisor or microVM sandboxes. **OpenHands** ships a Helm chart (`helm/agent-canvas`) for its all-in-one StatefulSet. Everything else is a CLI meant to run in a container, CI job or pod per task.

### Cited Findings
- kagent's CRD chart (`helm/kagent-crds/templates`) contains `agents`, `agenttemplates`, `egresspolicies`, `harnesses`, `modelconfigs`, `modelproviderconfigs`, `remotemcpservers` and `sandboxtemplates` (group `kagent.dev`). — [kagent-crds](https://github.com/kagent-dev/kagent/tree/main/helm/kagent-crds/templates)
- The kagent `Harness` CRD is described as "a reusable agent runtime and infrastructure policy", with variants `claude` ("ClaudeHarness selects the Claude runtime adapter"), `codex` ("CodexHarness selects the Codex runtime adapter"), `kagent`, and BYOHarness ("selects an image that implements kagent's" contract). — [harnesses CRD](https://github.com/kagent-dev/kagent/blob/main/helm/kagent-crds/templates/api.kagent.dev_harnesses.yaml)
- kagent 1.0 GA was announced 2026-11-10. It is described as an enterprise-ready distribution of "Agent Substrate". Harnesses are "kagent's own agent runtime, Claude, Codex, or any container that speaks kagent's A2A contract". Each agent runs as an "actor" scheduled onto a pool of warm worker pods. When idle, its workspace is snapshotted and the worker released, and it resumes on any free worker. Each actor runs in a gVisor or microVM sandbox ("plain containers are not supported"). kagent can also act as a self-hosted sandbox for Claude Managed Agents (experimental). Other features: human-in-the-loop approval, OIDC users and egress-gateway credential injection. — [Solo.io blog](https://www.solo.io/blog/announcing-kagent-1-0-ga)
- kagent was accepted into the CNCF at Sandbox level on 2025-05-22. — [CNCF project page](https://www.cncf.io/projects/kagent/) (via search summary). The latest GitHub release is v1.0.1 (2026-11-12), and v0.10.x maintenance continues (v0.10.7, 2026-11-23). — [kagent releases](https://github.com/kagent-dev/kagent/releases)
- OpenHands' `helm/agent-canvas` chart (chart 0.1.0, appVersion 1.48.0) runs "the OpenHands agent-canvas all-in-one image (frontend + agent-server + automation) as a StatefulSet with persistent storage, ingress, and optional cluster RBAC". RBAC can grant namespaces (for example `agent-sandbox`) and optional cluster-admin (off by default). The image runs as UID 10001, and the session API key comes from Kubernetes Secrets. — [Chart.yaml](https://github.com/OpenHands/OpenHands/blob/main/helm/agent-canvas/Chart.yaml), [values.yaml](https://github.com/OpenHands/OpenHands/blob/main/helm/agent-canvas/values.yaml)
- OpenHands has an "Automation" feature with a repository picker covering "every cloneable provider" (merged 2026-10-22, [PR #18821](https://github.com/OpenHands/OpenHands/pull/18821)). The resolver bot (`@openhands` mention, then a PR) is used live on its own repo. — [issue #17484 comments](https://github.com/OpenHands/OpenHands/issues/17484)
- Coder (AGPL-3.0) describes itself as "Secure environments for developers and their agents" and offers Coder Agents. It is Kubernetes-deployable, but Gitea is not yet a git provider. — [coder](https://github.com/coder/coder), [#32588](https://github.com/coder/coder/issues/32588)
- Plandex has a self-hosted server ("Dockerized local mode"). Plandex Cloud has been "Winding down as of 10/3/2025". — [plandex README](https://github.com/plandex-ai/plandex)
- Continue's `cn` CLI has a headless mode (`-p`) "perfect for: Scripts and automation, CI/CD pipelines, Docker containers". — [Continue CLI README](https://github.com/continuedev/continue/tree/main/extensions/cli)

### Inferences
- For forge-operator, kagent is the natural "agent runtime" partner rather than a competitor. forge-operator would own the forge side (bot users, tokens, webhooks, repos), and a kagent `Agent`/`Harness` (Claude or Codex) could do the work. The missing piece is a forge event bridge (webhook to agent invocation to PR), which neither project provides.
- Runtime patterns observed: (a) pod or job per task (CI-step CLIs: Claude Code, Codex, opencode, goose, Continue, Aider, mini-swe-agent); (b) a long-lived server plus per-conversation sandboxes (OpenHands agent-server, Coder); (c) actor/snapshot on warm pools (kagent/Agent Substrate). A forge-operator CRD (for example an `AgentRunner`) could support (a) directly via act_runner/forgejo-runner, and delegate (b) or (c).

### Gaps
- I did not verify kagent's served API version for 1.0 (sources mention `v1alpha1` and `v1alpha2`; the 1.0 CRDs may be `v1`).
- I did not check whether OpenHands' chart supports a per-conversation Kubernetes sandbox runtime (it references an `agent-sandbox` namespace) versus in-pod execution.
- The licence of Agent Substrate was not confirmed.

## How do they handle model provider config, secrets and sandboxing?

### Takeaway
The CLI agents take provider keys from environment variables or config files, so in CI they map onto Actions secrets. kagent makes models first-class (`ModelConfig` referencing a Secret, egress-gateway credential injection), and OpenHands stores git-provider credentials and LLM profiles in its agent-server settings. Sandboxing ranges from none (CLIs run in the job container) to mandatory gVisor/microVM (kagent).

### Cited Findings
- kagent: `ModelConfig` covers one model at one provider plus its credential; `ModelProviderConfig` handles model discovery (OpenAI type only in 1.0, per secondary sources). Harness and SandboxTemplate take literal `RuntimeEnvVar`s and a snapshot storage policy. Credentials can be injected by an egress gateway rather than placed in the sandbox. — [Solo.io blog](https://www.solo.io/blog/announcing-kagent-1-0-ga); [kagent CRDs](https://github.com/kagent-dev/kagent/tree/main/helm/kagent-crds/templates); [getmaxim kagent explainer](https://www.getmaxim.ai/articles/kagent/) (secondary)
- OpenHands agent-server added "LLM profile and git provider credential APIs to persisted settings" (closed 2026-05-01). — [software-agent-sdk #3035](https://github.com/OpenHands/software-agent-sdk/issues/3035). The Helm chart sources the session API key from Kubernetes Secrets. — [values.yaml](https://github.com/OpenHands/OpenHands/blob/main/helm/agent-canvas/values.yaml)
- OpenHands bug #14523: environment variables were not passed into the OpenHands Docker runtime from the CLI, "making local Gitea/forgejo etc use partly impossible" (closed 2026-05-22). — [#14523](https://github.com/OpenHands/OpenHands/issues/14523)
- Claude Code bug reports show secret-handling risks in agents: "Session transcripts leak secrets (GitHub PAT, API tokens) to persisted logs" ([#71654](https://github.com/anthropics/claude-code/issues/71654), closed) and "Subagent attempts to read local credentials when git operations fail" ([#90695](https://github.com/anthropics/claude-code/issues/90695), closed).
- opencode users asked for "file-based secrets in MCP server env configuration" ([#21662](https://github.com/anomalyco/opencode/issues/21662), closed 2026-04-09), which matters for mounting Kubernetes Secrets as files.
- Dagger's container-use (Apache-2.0, v0.4.2 2025-08-19) gives coding agents containerised, git-branch-isolated environments over MCP. — [container-use](https://github.com/dagger/container-use)

### Inferences
- forge-operator could provide a Secret-backed model credential pattern (mirroring kagent `ModelConfig`) plus a forge bot token minted per agent `User` with Renovate-style scopes, and avoid putting long-lived tokens in agent transcripts (see the Claude Code leak bug).

### Gaps
- Per-CLI model-provider configuration (Codex `config.toml`, goose profiles, Aider `.aider.conf.yml`, Cline CLI) was not re-verified for Dec 2026 versions.
- No information was found on OpenHands sandbox isolation (Docker vs Kubernetes runtime) in the current 1.48 chart.

## Which can run as a Gitea/Forgejo Actions workflow step (act_runner) versus needing a separate service?

### Takeaway
Any headless CLI agent (Claude Code `-p`, Codex `exec`, opencode, goose, Continue `cn -p`, Gemini CLI, Aider, mini-swe-agent, Cline CLI) can run as a step on act_runner or forgejo-runner, because those runners are GitHub-Actions-compatible at the workflow level. The forge-facing glue (reading the triggering issue or comment, posting results, opening the PR) is GitHub-API-bound in the official actions and must come from forks, `tea`, the Gitea MCP server or a shim. OpenHands, kagent, Coder and PR-Agent's webhook server are separate services.

### Cited Findings
- Forgejo Actions is "deliberately GitHub-Actions-compatible at the workflow level, so most actions run there unmodified". claude-code-action does not, "because it talks to the GitHub *API*". — [claude-code-action #1601](https://github.com/anthropics/claude-code-action/issues/1601)
- The opencode Forgejo integration was built as a Forgejo Action "patterned quite closely off GitHub Actions" and needs no opencode code changes. — [opencode #26390](https://github.com/anomalyco/opencode/issues/26390)
- A Gitea Actions workaround for opencode uses the Gitea MCP server for forge operations. — [opencode #1883](https://github.com/anomalyco/opencode/issues/1883)
- Claude Code bug #99625: "pull_request.count ignores successful Gitea PR creation via tea CLI", which shows Claude Code being used to open Gitea PRs through `tea`. — [claude-code #99625](https://github.com/anthropics/claude-code/issues/99625)
- tea-skills: agent skills for Gitea/Forgejo issue, PR, milestone and label workflows through the `tea` CLI. — [deevus/tea-skills](https://github.com/deevus/tea-skills) (not evaluated for maturity)
- Continue `cn` headless mode targets CI/CD and Docker. — [Continue CLI README](https://github.com/continuedev/continue/tree/main/extensions/cli)
- goose ships recipe-related CI workflows in its own repo and is part of the Agentic AI Foundation (AAIF) at the Linux Foundation. — [goose README](https://github.com/aaif-goose/goose)

### Inferences
- The lowest-effort forge-operator offering is a runner image or label (via its `Runner` CRD) preloaded with agent CLIs plus `tea` or the Gitea MCP server, with reusable workflow templates for issue-to-PR (on `issues: labeled`, handling Forgejo's `label_updated`) and PR review (on `issue_comment`/`pull_request_comment`). The operator could seed these workflows into repos it manages via the `Repo` CRD.
- Long-running services (OpenHands, kagent) would need a webhook from Gitea and a bot user. forge-operator already manages users and could manage org- or repo-level webhooks.

### Gaps
- I could not verify official Gitea/Forgejo documentation of event-name differences (`label_updated`, `pull_request_comment`); these come from the claude-code-action issue and a search summary.
- `codex-action` and goose's CI action were not tested for Gitea runner compatibility.

## Licences and concerns for deploying from an Apache-2.0 operator

### Takeaway
Most candidates are MIT or Apache-2.0 and safe to deploy or even vendor. Exceptions: **Claude Code itself is not open source** (proprietary, no SPDX licence; only claude-code-action and the Agent SDKs are separate), **Renovate and Coder are AGPL-3.0** (fine to deploy as separate container images, but avoid copying their code into the operator), and **Sweep's licence is NOASSERTION**. Several once-popular projects are stale or archived (Roo Code archived, Sweep pivoted, Plandex cloud wound down, SWE-agent and Aider releases stalled since 2025).

### Cited Findings
- MIT: OpenHands, SWE-agent, mini-swe-agent, claude-code-action, opencode, Plandex, PR-Agent. Apache-2.0: Aider, goose, Cline, Roo Code, Codex CLI, codex-action, Continue, Gemini CLI, kagent, Dagger, container-use. AGPL-3.0: Renovate, Coder. — GitHub API `license.spdx_id` for each [repo listed in the table](https://github.com/renovatebot/renovate)
- anthropics/claude-code reports no SPDX licence via the GitHub API (null). — [claude-code](https://github.com/anthropics/claude-code). anthropics/claude-agent-sdk-typescript also reports null. — [claude-agent-sdk-typescript](https://github.com/anthropics/claude-agent-sdk-typescript)
- Roo-Code repository `archived: true`, last release v3.54.0 2026-05-15. — [Roo-Code](https://github.com/RooCodeInc/Roo-Code)
- Sweep's repo description is now "Sweep: AI coding assistant for JetBrains"; last push 2025-09-18; licence NOASSERTION. — [sweep](https://github.com/sweepai/sweep)
- SWE-agent's last release was v1.1.0 (2025-05-22), though the repo was pushed 2026-11-23. mini-swe-agent ("The 100 line AI agent that solves GitHub issues… scores >74% on SWE-bench verified") released v2.4.6 on 2026-07-23. — [SWE-agent](https://github.com/SWE-agent/SWE-agent), [mini-swe-agent](https://github.com/SWE-agent/mini-swe-agent)
- Aider: last release v0.86.0 (2025-08-09), last push 2026-05-22. — [aider](https://github.com/Aider-AI/aider)
- The old OpenHands resolver repo (All-Hands-AI/openhands-resolver) is archived; resolver functionality lives in OpenHands. — [openhands-resolver](https://github.com/All-Hands-AI/openhands-resolver)

### Inferences
- An Apache-2.0 operator that deploys these as unmodified container images (no linking) does not take on licence obligations for MIT, Apache or AGPL images. AGPL network-use obligations fall on whoever modifies and serves Renovate or Coder. Shipping the proprietary Claude Code binary inside an operator-published image may conflict with Anthropic's terms. A safer pattern is to install it at runtime or let users supply the image. This is not legal advice.
- For maturity, the best candidates to integrate with are OpenHands (very active, native Forgejo), kagent (CNCF, CRDs, 1.0) and the actively released CLIs (Claude Code, Codex, opencode, goose, Gemini CLI, Cline). Aider, SWE-agent, Plandex, Sweep and Roo Code are poor dependencies.

### Gaps
- I did not read Claude Code's LICENSE.md text in this session; "proprietary" rests on the GitHub API reporting no SPDX licence and on general knowledge.
- Dagger's LLM/agent primitives (the `LLM` type in the Dagger engine) were not examined in depth for Gitea integration.
- Agent orchestrators that dispatch issues to PRs beyond OpenHands, Coder and ForgeHands (for example fullsend, hive) surfaced only as search snippets and were not verified.
