# Gitea and Forgejo for AI coding agents: native features, gaps and the MCP/integration ecosystem (as of Dec 2026)

Version context: Gitea dropped its "1." prefix. 1.27.0 shipped 13 Jul 2026, 28.0.0 on 29/30 Sep 2026, and the latest is 28.4.0 (15 Nov 2026). 29.0.0 is the next milestone. Forgejo shipped v14 (15 Jan 2026), v15 LTS (16 Apr 2026, supported until 15 Jul 2027), v16 (16 Jul 2026) and v17 (15 Oct 2026, EOL 28 Jan 2027). v18 is scheduled for 14 Jan 2027.
— [Gitea releases](https://github.com/go-gitea/gitea/releases); [linuxiac Gitea 28](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/); [Forgejo v15](https://forgejo.org/2026-04-release-v15-0); [Forgejo v17](https://forgejo.org/2026-10-release-v17-0/)

## MCP servers (gitea-mcp, Forgejo MCP servers, built-in endpoints)

### Takeaway
Gitea has an official, actively released standalone MCP server, gitea-mcp (v1.13.0, Nov 2026). It runs over stdio and stateless streamable HTTP and authenticates with a PAT, a per-request bearer token or OAuth 2.1. Forgejo has only community MCP servers, mainly goern/forgejo-mcp. I found no MCP endpoint built into either forge and no roadmap item for one.

### Cited Findings
- **gitea-mcp (shipped):** It exposes 48 tools, mostly consolidated action-style tools that take a `method` parameter. The tools cover repos, files, branches, tags, commits, issues, PRs, reviews, releases, Actions, labels, milestones, wiki, projects, packages, notifications, time tracking, search and users/orgs. Each tool is tagged with a scope and a Read or Write level. — [gitea.com/gitea/gitea-mcp](https://gitea.com/gitea/gitea-mcp)
- **Transports:** It supports `-t stdio` and `-t http`, with the endpoint at `/mcp`. HTTP mode is stateless and POST-only, with no standalone SSE stream and no session resumability. The README does not document legacy SSE. It supports MCP protocol versions up to 2026-07-28 and negotiates down to the client's version. — [gitea-mcp](https://gitea.com/gitea/gitea-mcp); [gitea-mcp rendered README](https://gitea.com/gitea/gitea-mcp?display=rendered)
- **Auth:** A PAT goes in `GITEA_ACCESS_TOKEN` or `-T`. Over HTTP, a per-request `Authorization: Bearer|token <token>` header is accepted, and rejected credentials return 401. OAuth 2.1 mode (`-oauth`) is available for remote clients, and with `-r` it requests read-only scopes. Optional mTLS uses `-client-cert`/`-client-key`, and `GITEA_EXTRA_HEADERS` adds headers. Read-only mode (`-r` / `GITEA_READONLY`) hides the write tools. List results are capped by the server's `[api].MAX_RESPONSE_ITEMS`, which defaults to 50. — [gitea-mcp](https://gitea.com/gitea/gitea-mcp)
- **Image and operations:** The image is `docker.gitea.com/gitea-mcp-server` and has a built-in health check. HTTP mode serves `/healthz`. Behind a reverse proxy, `/mcp` accepts only the OAuth public-URL host or a loopback host. — [gitea-mcp](https://gitea.com/gitea/gitea-mcp); [fork README mirror](https://gitea.com/LeeBrown/gitea-mcp)
- **Release:** v1.13.0 was published 2026-11-06. The README does not mention Forgejo compatibility. — [gitea-mcp](https://gitea.com/gitea/gitea-mcp)
- **Forgejo MCP (community):** goern/forgejo-mcp moved to git.b4mad.industries/agentic-forges/forgejo-mcp, where each release publishes a signed OCI image. The Codeberg repo is now a read-only mirror. The server supports stdio, streamable HTTP and legacy SSE, authenticates with a PAT and is packaged in nixpkgs. Its tools cover issues, PRs, comments, files, branches, branch protection, and Actions dispatch and inspection. — [forgejo-mcp README](https://cdn.jsdelivr.net/gh/goern/forgejo-mcp@main/README.md); [mcp.so listing](https://mcp.so/servers/forgejo-mcp)
- **Other Forgejo MCP servers:** Other implementations and forks exist: github.com/kunde21/forgejo-mcp (Go), codeberg.org/greenkey/forgejo-mcp and codeberg.org/dmikushin/forgejo-mcp. I did not verify their status. — [kunde21](https://github.com/kunde21/forgejo-mcp); [greenkey](https://codeberg.org/greenkey/forgejo-mcp)
- **No built-in MCP endpoint:** Searches for an MCP endpoint built into Gitea returned only the standalone gitea-mcp. The release notes for Gitea 28.0 through 28.4 and Forgejo v15, v16 and v17 contain no MCP or AI items. — [Gitea v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0); [Forgejo v17](https://forgejo.org/2026-10-release-v17-0/); [Forgejo v16](https://forgejo.org/2026-07-release-v16-0/)

### Inferences
- The operator could deploy gitea-mcp as a managed sidecar or Deployment per Gitea CR in HTTP mode, with OAuth or per-request bearer tokens. There is a clear slot for a `McpServer` (or `Gitea.spec.mcp`) CRD. For Forgejo, the operator would have to package goern/forgejo-mcp or test gitea-mcp against Forgejo's largely compatible API, which is unverified.
- gitea-mcp's stateless HTTP mode with per-request credentials suits multi-tenant agents: one shared server, and the agent's own scoped token on each request.

### Gaps
- I could not confirm whether gitea-mcp works against Forgejo, which API features break, or whether gitea-mcp has a Helm chart.
- I found no Forgejo maintainer statement on an official MCP server. Given Forgejo's AI Agreement (see the policy section), an official one seems unlikely, but that is inference.

## Bot/agent identity: tokens, scopes, OAuth2, deploy keys and tokens, Actions token, OIDC

### Takeaway
Both forges closed major identity gaps in 2026:
- **Gitea 28.0:** added bot accounts, HTTPS deploy tokens and token regeneration. OIDC workload identity for Actions is merged for 29.0.0.
- **Forgejo v15 and v16:** v15 added repository-scoped (fine-grained) tokens and OIDC for Actions. v16 added "Authorized Integrations", which validates JWTs for API and Git access.

Neither forge has a GitHub App equivalent: an installable app identity with per-installation, short-lived and per-permission tokens. Gitea PAT scopes remain coarse: per API area, not per repository.

### Cited Findings
- **Gitea PAT scopes (v28 docs):** `activitypub`, `admin` (shown only to admins), `issue`, `misc`, `notification`, `organization`, `package`, `repository` and `user`. Each scope has a `read:` and a `write:` form, where `write` grants POST/PUT/PATCH/DELETE as well as GET. A scope is required even for public repos. The docs describe no per-repository restriction and no PAT expiry. OAuth2 access tokens expire in 3600 s and come with refresh tokens. — [docs.gitea.com OAuth2 provider](https://docs.gitea.com/development/oauth2-provider)
- **Gitea 1.27.0:** added a token introspection and self-deletion API. 1.27.3 enforced the public-only token scope on more routes. — [Gitea releases](https://github.com/go-gitea/gitea/releases)
- **Gitea 28.0.0 bot accounts (shipped):**
  - Bot accounts authenticate with access tokens.
  - They cannot log in interactively and receive no notifications or emails.
  - Admins manage them through the web UI, API or CLI.
  - Coverage of 28.0 lists bot accounts as a feature; the release notes I read did not give a PR number for them.

  — [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/); [AlternativeTo](https://alternativeto.net/news/2026/9/gitea-drops-legacy-versioning-with-major-28-0-release-and-adds-audit-logging-bot-accounts/)
- **Gitea 28.0.0 deploy tokens (#37306):** repository-scoped HTTPS deploy tokens, read-only or read-write, the HTTPS counterpart of SSH deploy keys. 28.0.0 also lets PATs be regenerated (#38907) and refactored the API token scope check (#38862). — [v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0); [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/)
- **Gitea 28.0.0 admin impersonation:** With audit logging on, actions in an impersonated session record both the admin and the impersonated user. — [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/)
- **Gitea Actions token (v28 docs):**
  - `id-token`, `statuses`, `checks`, `deployments`, `security-events` and `pages` are listed as unsupported GitHub permissions.
  - Gitea adds the `code`, `releases`, `wiki` and `projects` permissions.
  - `GITEA_TOKEN` cannot publish to its own repo's package registry, so a PAT is needed.
  - `jobs.<id>.environment` is ignored.

  — [docs.gitea.com Actions comparison](https://docs.gitea.com/usage/actions/comparison)
- **Gitea Actions OIDC (merged, unreleased):** PR #39052, "enhance(actions): add OIDC workload identity support", was merged 18 Oct 2026 for milestone 29.0.0. It closes #26383 and #33681.
  - Issuer and endpoints: issuer at `/api/actions/oidc`, with discovery and JWKS, signed with RS256.
  - Claims: GitHub-compatible, with an immutable `repo:owner@id/repo@id:ref:...` subject, `workflow_ref` and `job_workflow_ref`/`sha`.
  - `id-token: write` is never granted by default or to fork PRs, and owner or repo maximum permissions can disable it.
  - A separate ID-token request token is used.

  The earlier attempt, PR #33945, was closed unmerged in Oct 2025. — [PR #39052](https://github.com/go-gitea/gitea/pull/39052); [issue #33681](https://github.com/go-gitea/gitea/issues/33681); [PR #33945](https://github.com/go-gitea/gitea/pull/33945)
- **Conflict:** The v28 docs comparison page still lists `id-token` as unsupported. That is consistent with the feature landing in 29.0.0, which has not shipped. — [comparison](https://docs.gitea.com/usage/actions/comparison)
- **Forgejo v15 repository-specific access tokens (PR #11696):** Tokens can be limited to a list of repositories. They cannot act on other resources, apart from read-only access to public repos. — [Forgejo v15](https://forgejo.org/2026-04-release-v15-0)
- **Forgejo v15 OIDC for Actions (PR #10481; Runner PR #1232):** Workflows can request a signed JWT. Requires Forgejo Runner ≥ v12.5.0. `ACTIONS_ID_TOKEN_REQUEST_TOKEN`/`_URL` are injected into the job, and PR runs get the subject `repo:[repo]:pull_request`. — [Forgejo v15](https://forgejo.org/2026-04-release-v15-0); [Forgejo OIDC docs](https://forgejo.org/docs/latest/user/actions/security-openid-connect/)
- **Forgejo v16 "Authorized Integrations":**
  - Forgejo validates JWTs for API and Git access, either from local Actions or from arbitrary issuers under configurable rules.
  - It can grant escalated access without a stored secret token or workflow `permissions:`.
  - Admins can list, issue and delete users' access tokens (forgejo!12323).

  — [Forgejo v16](https://forgejo.org/2026-07-release-v16-0/)

### Inferences
- **Missing compared with GitHub:**
  - No installable "App" identity with per-installation, short-lived tokens or a per-permission matrix, such as checks:write or contents:read for a single repo.
  - Gitea PATs have no repository restriction (Forgejo has had one since v15), and neither forge documents mandatory token expiry or an org policy for it.
  - Gitea has no Checks API, so there are no rich check runs or annotations, only commit statuses.
- **Operator opportunities:**
  - A `Bot`/`ServiceAccount` CRD: create Gitea 28 bot accounts, or plain users on older Gitea and on Forgejo.
  - Mint short-lived scoped tokens into Secrets on a rotation schedule. anvil already has DB access, which could enforce expiry or rotation.
  - Map Forgejo v15 repo-scoped tokens and Gitea deploy tokens to CRDs.
  - On Forgejo v16, Authorized Integrations would let a Kubernetes ServiceAccount's projected JWT authenticate agents to Forgejo with no stored secret. That is a strong fit for an operator, provided Forgejo accepts the cluster's OIDC issuer; I have not verified the configuration format.

### Gaps
- I could not confirm whether Gitea 28 bot accounts can be restricted to specific repos, or whether PAT expiry exists in Gitea 28 or Forgejo 17 (docs are silent).
- I did not research the configuration syntax of Forgejo Authorized Integrations.
- I did not verify whether Forgejo has bot accounts as a distinct user type. I know of none; Forgejo uses normal users.

## Merge controls: branch protection, required checks, auto-merge, merge queue, AGit, push options

### Takeaway
Both forges have branch protection with required status checks, required approvals and "merge when checks succeed" (auto-merge), and both support AGit flow. Neither has a native merge queue. The third-party gitea-mq fills that gap for Gitea, Forgejo and GitHub. Gitea 28 added code-owner approval rules and hardened auto-merge.

### Cited Findings
- **Gitea 28.0.0 merge and branch protection:**
  - A branch protection option blocks merges while code-owner reviews are pending (#34995).
  - Branch protection can require approval from matching CODEOWNERS entries.
  - Auto-merge was hardened: it validates the head commit before merging (#39235) and repopulates pending auto-merge tasks on restart (#39001).
  - 1.27.0 allowed fast-forward-only merges with signed-commit requirements and added a default PR branch update style.

  — [v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0); [Gitea releases](https://github.com/go-gitea/gitea/releases); [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/)
- **No native merge queue:** The v28.0.0 notes have no merge-queue entry, and searches found no Gitea merge-queue PR or roadmap item. — [v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0)
- **gitea-mq:** a separate project (Mic92/gitea-mq) that serializes PR merges for Gitea, GitHub and Forgejo. It uses labels such as `mq/waiting` and `mq/queued`, discovers repos by topic and had about 34 stars. — [gitea-mq pkg.go.dev](https://pkg.go.dev/github.com/Mic92/gitea-mq); [wiki](https://github.com/Mic92/gitea-mq/wiki)
- **Resolving conflicts:** A Gitea forum answer says PR merge conflicts cannot be resolved through the API or web UI ("not supported yet"). — [forum](https://forum.gitea.com/t/can-i-resolve-pr-merge-conflicts-using-only-the-gitea-api-or-web-ui/12071)
- **Forgejo v17 AGit:** Maintainers and PR creators can push directly to AGit refs. — [Forgejo v17](https://forgejo.org/2026-10-release-v17-0/)
- **Forgejo v15 to v17 release posts:** None mentions a merge queue. — [v15](https://forgejo.org/2026-04-release-v15-0); [v16](https://forgejo.org/2026-07-release-v16-0/); [v17](https://forgejo.org/2026-10-release-v17-0/)

### Inferences
- For many-agent workloads the missing merge queue is the most important merge gap: many concurrent agent PRs into one branch cause serial rebase and CI storms. The operator could ship gitea-mq, or its own queue controller (a `MergeQueue` CRD built on auto-merge plus status checks), as a managed component.
- AGit flow (`git push origin HEAD:refs/for/main -o topic=...`) lets agents open PRs without creating forks or branches, which reduces branch proliferation. Both forges support it.

### Gaps
- I did not verify the full list of AGit push options (title, description, force-push) in current versions, or whether Forgejo has open merge-queue issues. A Codeberg issue search is needed.

## Webhooks/events, Actions triggers, ephemeral runners and Kubernetes autoscaling

### Takeaway
Both forges support the GitHub-style triggers agents need, including issue_comment, pull_request_review, workflow_dispatch and schedule. Both now support ephemeral, single-job runners:
- **Gitea:** `act_runner register --ephemeral`, act_runner 0.2.12 or later.
- **Forgejo:** `one-job` via the admin API, since v15.

Neither forge offers an official Kubernetes runner autoscaler comparable to GitHub ARC; only small community operators exist. This is a clear opening for forge-operator's `Runner` CRD.

### Cited Findings
- **act_runner ephemeral registration:** requires act_runner 0.2.12 or later (`register --ephemeral`). The docs frame it as hardening for org- or instance-wide runners. — [docs.gitea.com runner](https://docs.gitea.com/runner/next)
- **Forgejo v15 ephemeral runners:** Runners can be registered to run one job, after which the registration is deleted, "to support autoscaling orchestrators". Registration uses the admin API with `"ephemeral": true` and the runner's `one-job` command. v15 also allows runner registration from the web UI or API (PR #11516). v14 let a runner fetch several tasks in one call. — [Forgejo v15](https://forgejo.org/2026-04-release-v15-0); [Forgejo v14](https://forgejo.org/2026-01-release-v14-0)
- **Gitea 28.0.0 Actions:**
  - A build queue view, at repo and instance level, plus a pending job status.
  - A force-cancel API.
  - Owner-level and global workflows.
  - `continue-on-error`.
  - `RUN_RETENTION_DAYS`, default 400 days (#38855, breaking).
  - Fork PR trust boundaries were enforced in 1.27.3.
  - 28.3.0 caches runner token verification.

  — [Gitea releases](https://github.com/go-gitea/gitea/releases); [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/)
- **Gitea 1.25 Actions:** email notifications for workflow runs (#34982) and a cancel button (#34817). — [Gitea 1.25 blog](https://blog.gitea.com/release-of-1.25.0/)
- **Gitea v28 Actions limitations:** problem matchers and error annotations are ignored. `schedule` accepts the `@daily` and similar macros. — [comparison](https://docs.gitea.com/usage/actions/comparison)
- **Forgejo v16 Actions:**
  - Manual run prioritization (feedback in issue 12830).
  - Server-side evaluation of `if` conditions without a runner (forgejo!13030).
  - Skipped checks shown as skipped (!12606).
  - Cron schedules with timezones.
  - API endpoints for logs, artifacts, cancel and runs (pulls 12666, 12140, 12957, 12727).

  — [Forgejo v16](https://forgejo.org/2026-07-release-v16-0/)
- **Forgejo v17:**
  - Workflow job webhooks with selectable statuses (!14334). The older action-run webhook events are deprecated (!14351).
  - Job summaries, which need Runner 13.2 or later (!14076).
  - API rerun of runs and jobs (!13924).
  - Job logs filtered by step or substring and returned as NDJSON (!12821, !12799, !12820).

  — [Forgejo v17](https://forgejo.org/2026-10-release-v17-0/)
- **Community Kubernetes autoscaling:**
  - **gitea-runner-operator (bapung):** watches queued jobs and creates a Kubernetes Job per job, up to `maxActiveRunners`. Each pod registers as ephemeral, runs one job and exits. Requires Gitea ≥ 1.25.
  - **gitea-ci-autoscaler (rustunit):** scales Hetzner nodes, defaulting to at most 5.
  - Neither project is official.

  — [gitea-runner-operator README](https://gitea.taile191c7.ts.net/bapung/gitea-runner-operator/raw/branch/helm-charts/README.md); [gitea-ci-autoscaler](https://awesome.ecosyste.ms/projects/github.com%2Frustunit%2Fgitea-ci-autoscaler)

### Inferences
- forge-operator already manages Runners. Adding ARC-style scale sets would make it the de facto autoscaler for both forges:
  - Watch the job queue (Gitea 28 queue view and API; Forgejo's run APIs), then spawn ephemeral Job pods.
  - On Forgejo v17, use workflow-job webhooks instead of polling, which matches the repo's "watch, don't poll" convention.
- Forgejo v17's NDJSON per-step log API and job summaries are agent-friendly ways to feed CI failures back to an agent.

### Gaps
- I did not obtain a full authoritative list of supported workflow events, such as `pull_request_review`, `issue_comment` and `workflow_run` parity, for either forge in its current version. The Gitea comparison page does not list events.
- I did not verify whether Gitea exposes a jobs-queued webhook (GitHub's `workflow_job`) for autoscaling.

## Audit logging

### Takeaway
Gitea OSS shipped audit logging in 28.0.0 (#38189), previously an Enterprise-only feature, and extended it in 28.4.0. Forgejo has moderation and abuse reporting (v13 and later) but, as far as I found, no general audit log.

### Cited Findings
- **Gitea 28.0.0 audit logging (#38189):**
  - Covers "security-relevant events" across admin, org, repo and user settings.
  - Filterable by actor, action and origin, with JSONL export.
  - Disabled by default; events are kept for 30 days.
  - 28.4.0 records previously missing repository and content events.

  — [v28.0.0 notes](https://github.com/go-gitea/gitea/releases/tag/v28.0.0); [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/); [Gitea releases](https://github.com/go-gitea/gitea/releases)
- **Before 28:** The audit log was a Gitea Enterprise feature; a forum answer said "only Gitea Enterprise has this feature". — [Enterprise docs](https://docs.gitea.com/enterprise/23/features/audit-log); [forum](https://forum.gitea.com/t/logs-for-user-activities/9770)
- **Forgejo moderation:** Forgejo v13 (Oct 2025) added content reporting. Admins can act on reports by suspending, deleting or marking them handled (#8716), and a shadow copy of reported content is kept. I found no general audit-log feature in Forgejo's v14 to v17 release posts. — [Forgejo moderation docs](https://forgejo.org/docs/latest/admin/advanced/moderation/); [AlternativeTo v13](https://alternativeto.net/news/2025/10/forgejo-v13-0-adds-content-reporting-stronger-security-and-improved-actions-workflows)

### Inferences
- **Gitea:** the operator could enable audit logging through `app.ini` and ship the JSONL to a sink, which would attribute every agent action to its bot account.
- **Forgejo:** anvil's direct DB access is the only route to an equivalent: deriving audit events from the `action` table or from webhooks. That gap differentiates the operator.

### Gaps
- I could not confirm whether Gitea 28 has an audit-log REST API or where the log is stored (DB or file).
- I did not find a Forgejo audit-log feature request number.

## Roadmap, policy and federation items about AI agents

### Takeaway
Neither project has an AI-agent roadmap item. Forgejo's governance is explicitly hostile to AI-authored contributions. Codeberg, the main Forgejo host, banned projects that are mostly AI-generated in 2026. Gitea has no comparable policy found, and its official MCP server shows it is engaging with agents.

### Cited Findings
- **Forgejo AI Agreement (governance#325, merged 2025-09-14):**
  - Forgejo does not accept works of authorship partially or completely generated by AI.
  - AI assistance must be disclosed.
  - Breaching it violates the Code of Conduct.

  — [governance #325](https://codeberg.org/forgejo/governance/issues/325); [quote via Biopython list](https://lists.open-bio.org/pipermail/biopython/2026-April/017118.html)
- **Codeberg Terms of Use (2026):** A member vote passed 358 for, 144 against, 14 abstaining. The terms now say "You must not share projects that mostly consist of code written by 'generative AI'-tools (including services such as Claude, OpenAI Codex)". Enforcement criteria are vague. — [itsfoss](https://itsfoss.com/news/codeberg-bans-ai-contributions/); [LWN](https://lwn.net/Articles/1084404/); [OMG Ubuntu, Jul 2026](https://www.omgubuntu.co.uk/2026/07/codeberg-bans-ai-generated-code/amp)
- **Forgejo v15 to v17:** The release posts contain no AI, agent or federation-for-agents items. — [v15](https://forgejo.org/2026-04-release-v15-0); [v16](https://forgejo.org/2026-07-release-v16-0/); [v17](https://forgejo.org/2026-10-release-v17-0/)

### Inferences
- Code factories on self-hosted Forgejo are technically fine: the AI Agreement governs contributions to Forgejo itself, not what users do on their own instances. But upstream feature requests for agent-specific features in Forgejo will likely get little traction. Gitea, with gitea-mcp, bot accounts and OIDC, is the more agent-friendly upstream, so the operator should probably make Gitea the first target for agent features and implement Forgejo parity itself, through anvil or controllers.
- Teams running agents must not mirror agent-heavy repos to Codeberg.

### Gaps
- I found no Gitea AI-contribution policy, no Gitea or Forgejo roadmap discussion about agent scale, and no federation (ForgeFed) work mentioning agents.

## Git performance and scaling under agent load

### Takeaway
I found little authoritative data. Known pain points are anecdotal:
- the bleve issue indexer queue backing up;
- last-commit-info rendering on large repos;
- a suspected cost of high ref counts (many agent branches).

Gitea 28 adds run retention, which bounds growth of Actions data, and Forgejo v17 overhauled LFS.

### Cited Findings
- **Issue indexer backlog:** A Cloudron user reported the indexer queue stuck with thousands of unfinished jobs and `flush-queues` timing out. The suggested workaround is `ISSUE_INDEXER_TYPE=db` instead of bleve (go-gitea/gitea#17563 referenced). — [Cloudron forum](https://forum.cloudron.io/topic/8423/issue-indexer-queue-not-getting-processed-8000-unfinished-jobs)
- **Large repo page loads:** A large repo took about 2 minutes to render its root on first open. The slow part is computing last-commit info per file, and Gitea caches it by default for repos with more than 1000 commits. — [Gitea forum](https://forum.gitea.com/t/gitea-web-is-slow-to-open-large-repo/3186)
- **Ref counts:** OpenDev's Gitea maintainers suspected that ref count affected performance, but this was unconfirmed. — [openstack-discuss](https://lists.openstack.org/pipermail/openstack-discuss/2019-June/007417.html)
- **Gitea Actions housekeeping:**
  - `RUN_RETENTION_DAYS` defaults to 400 days, and 0 keeps runs forever.
  - 28.3.0 caches runner token verification "for performance".
  - 28.0 moved live notifications from SSE to WebSockets.

  — [linuxiac](https://linuxiac.com/gitea-28-0-drops-1-x-versioning-adds-audit-logs-and-bot-accounts/); [Gitea releases](https://github.com/go-gitea/gitea/releases)
- **Forgejo v17 LFS overhaul:** improved settings, a view of the commits that reference an LFS file, and better pointer handling. Forgejo v16 can delete runs, logs and artifacts (!12478). — [v17](https://forgejo.org/2026-10-release-v17-0/); [v16](https://forgejo.org/2026-07-release-v16-0/)

### Inferences
- **Agent load (many small pushes, many short-lived branches):** this stresses the push hook pipeline, the code and issue indexers' queues, auto-merge and PR-check queues, and ref advertisement.
- **Operator levers:**
  - external indexers (Elasticsearch/Meilisearch) and Redis/Valkey queues, which the operator already supports;
  - scheduled `git gc` and repo health cron settings;
  - branch auto-deletion after merge;
  - retention settings;
  - metrics-driven scaling of runners.

### Gaps
- I found no benchmarks of Gitea or Forgejo under agent-like push rates.
- I found no official guidance on ref-count limits or HA/multi-replica Gitea, which still needs shared storage and queues.
- I did not consult the config cheat sheet for queue tuning defaults.
