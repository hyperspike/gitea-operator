# Commercial landscape of "code factories" and agent-native code hosting (as of 2026-12-04)

Scope: commercial platforms only, with emphasis on forge-side capabilities for AI coding agents. Feeds a gap analysis for forge-operator (self-hosted Gitea/Forgejo via Kubernetes CRDs).

Source-quality legend: **[verified]** = fetched/read this session from primary or reputable source; **[search-summary]** = from search-engine summaries of the linked pages, not read in full; **[prior]** = from researcher's background knowledge (current to ~mid-2026), source URL given but not re-fetched this session; treat as needing confirmation. **[rumor]** = reported but unconfirmed.

## Q1. What each platform offers: identity, sandboxing, triggers, hand-back, review/merge controls, audit

### Takeaway
Two layers have emerged: (a) agent *execution* platforms (Copilot cloud agent, Codex cloud, Cursor cloud agents/Automations, Devin, Factory, Jules, Kiro, GitLab Duo flows) that run an agent in an ephemeral sandbox and hand back a branch/PR, and (b) new agent-native *git hosting* (Cursor Origin, Pierre Code Storage, Cloudflare Artifacts, OpenAI's internal Pando) built because classic forges strained under agent volume or were unreliable. The forge-side primitives that matter most are: a distinct bot/service-account identity per agent or flow, scoped short-lived credentials, triggers from issues/comments/schedules/webhooks, PR-as-hand-back with branch protection and required human approval, and runners that host the sandbox.

### Cited Findings

**Cursor Origin (Git hosting) — shipped, early beta, launched ~17-18 Aug 2026**
- Launched the week of 18 Aug 2026, on the same day as a >6-hour worldwide GitHub outage (~20% error rate); covers collaborative work, code browsing/editing, PRs and repo storage; "agent native" features promised "soon" with no details; an "app ecosystem" planned. Cursor is now part of SpaceX (acquisition closed 15 Aug 2026). No pricing given. [verified] — [TechCrunch, 18 Aug 2026](https://techcrunch.com/2026/08/18/cursor-capitalizes-on-github-frustration-launches-rival-hosting-platform/)
- Docs (cursor.com/docs/origin now 308-redirects to docs.grok.com): "Origin is currently released in early beta." Create repos directly or *from agents*; clone/push/pull with standard git; Origin is source of truth for hosted repos; "Sync from GitHub" mirrors a GitHub repo (GitHub stays source of truth); open/review/merge PRs; "Code Tours" walk reviewers through each PR; admins grant repo access from codebase settings and can disable Origin team-wide; "Origin Apps" (installable, or private apps via a Public API); Automations and cloud agents connect to Origin repos; other agents (Claude Code, Codex) use standard git plus an "Origin CLI" for PRs; follows team Privacy Mode; namespace `cursor.com/codebase/{owner}/{repo}` cannot be changed once claimed during beta; available on paid plans (Premium, Super, Ultra, Teams, Enterprise + legacy Pro tiers), not Free/Plus. Docs did not cover branch protection, merge queue, CI, webhooks, audit logs, or self-hosting. [verified] — [Origin docs](https://docs.grok.com/build/agents-window/origin)
- HTTPS and SSH key access; no free tier / no public repos in beta; reviewers call it "a functional early forge" rather than a GitHub replacement; one analysis says GitHub still handles Issues and Actions for teams using a mirror. [search-summary] — [Cursor forum/flaviocopes](https://flaviocopes.com/cursor-origin/); [Appwrite review](https://appwrite.io/blog/post/cursor-origin-review-an-engineers-perspective); [DigitalOcean comparison](https://www.digitalocean.com/resources/articles/cursor-origin-vs-github)
- Netlify supports deploying from Origin repositories. [search-summary] — [Netlify blog](https://www.netlify.com/blog/cursor-origin-repositories-on-netlify)

**Cursor cloud agents + Automations (+ Graphite) — shipped**
- Automations (announced ~5 Mar 2026) run cloud agents on a schedule or on events from GitHub, GitLab, Slack, Linear, generic webhooks; source-control triggers require a repo; PR triggers don't run on fork PRs; each run gets a fresh cloud sandbox (isolated VM), clones the repo, runs the agent with configured tools/MCPs/model; agents get a memory tool across runs; billed as cloud-agent usage. [search-summary] — [Cursor Automations docs](https://cursor.com/docs/cloud-agent/automations); [Cursor blog](https://cursor.com/blog/automations); [changelog 03-05-26](https://cursor.com/changelog/03-05-26)
- Bring-your-own-compute: "Self-Hosted Machines" APIs let Vercel Sandbox back Cursor cloud agents, one isolated Linux microVM per queued agent; requires Cursor Enterprise. [search-summary] — [Vercel changelog](https://vercel.com/changelog/run-cursor-cloud-agents-vercel-sandbox); [Vercel docs](https://vercel.com/docs/sandbox/ecosystem/cursor)
- Graphite joined Cursor (announced Dec 2025), continues as a product; Cursor cloud agents shipped inside Graphite (Mar 2026); Graphite's agent runs on Cursor's backend. Graphite's merge queue is stack-aware: rebases stacks on base, validates with CI, batches PRs; stacked PRs pitched as smaller diffs for humans *and* AI agents. [search-summary] — [Graphite joins Cursor](https://graphite.com/blog/graphite-joins-cursor); [stack-aware merge queue](https://graphite.dev/blog/the-first-stack-aware-merge-queue); [Graphite agent and pricing](https://graphite.com/blog/introducing-graphite-agent-and-pricing)
- GitHub itself shipped native stacked PRs (InfoQ, Apr 2026). [search-summary, not read] — [InfoQ](https://www.infoq.com/news/2026/04/github-stacked-prs/)

**GitHub Copilot cloud agent (formerly "coding agent") / Agent HQ — shipped**
- Agent HQ announced at Universe (Oct 2025): third-party agents (Claude, Codex, etc.) run inside GitHub under a Copilot subscription; public preview early 2026 for Pro+/Enterprise, one premium request per session in preview. [search-summary] — [GitHub blog: Agent HQ](https://github.blog/news-insights/company-news/welcome-home-agents/); [Help Net Security, 5 Feb 2026](https://helpnetsecurity.com/2026/02/05/github-enables-coding-agents/); [GitHub Feb '26 roundup](https://github.com/resources/insights/enterprise-content-roundup-february-26)
- Current docs: sessions run either in a GitHub Actions-based environment (59-minute hard cap; supports self-hosted runners and custom compute) or a newer "cloud sandbox" (honors repo/org firewall allowlists; no self-hosted runners). Triggers: repo Agents tab, Copilot panel on file/issue/PR, dashboard, security-alert assignment, and "Automations" on a schedule or repository events. Custom agents and agent skills; repo and personal MCP servers (GitHub MCP limited to the working repo by default). One branch at a time, one PR per task; rulesets/branch protection can block PR creation; read-only without write access; SSO enforced. Compute draws on the GitHub account allowance, "separate from AI credits." [verified] — [About Copilot cloud agent](https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent)
- Identity/controls (established 2025 behaviour): agent pushes only to `copilot/*` branches, opens draft PR, commits co-authored with the assigning human; the human who asked cannot be the approving reviewer; Actions workflows on agent PRs require human approval before running; `copilot-setup-steps.yml` pre-provisions the environment. [prior] — [Risks and mitigations](https://docs.github.com/en/copilot/concepts/agents/coding-agent/risks-and-mitigations); [Customize agent environment](https://docs.github.com/en/copilot/how-tos/use-copilot-agents/coding-agent/customize-the-agent-environment)
- Observability: usage-metrics API added `used_copilot_cloud_agent`; per-repo daily PR-activity endpoints for cloud agent and Copilot code review; agent does a first-pass self code review before a human sees it; Aug 2026 "@GitHub" mention in conversations to plan/investigate/change. Usage-based billing for all users completed June 2026 (third-party claim). [search-summary] — [GitHub changelog Aug 2026](https://github.blog/changelog/2026-08-13-github-copilot-weekly-releases-august-10); [ClickUp summary (secondary)](https://clickup.com/learn/topic/ai/tools/github-copilot/news/)

**OpenAI Codex cloud — shipped**
- Cloud environments: setup scripts run with internet; the agent phase blocks internet by default, toggled per environment, optionally restricted by domain and HTTP-method allowlist; all egress via an HTTP(S) proxy; private network access via VPN in newer docs; tag `@codex` on GitHub issues/PRs to start tasks; Codex also does code review on GitHub; Linear integration. [search-summary] — [Agent internet access](https://developers.openai.com/codex/cloud/agent-internet); [Cloud environments](https://developers.openai.com/codex/cloud/environments); [Codex web](https://developers.openai.com/codex/cloud.md)
- Each task runs in its own isolated container preloaded with the repo; results returned as diffs/PRs. [prior] — [Introducing Codex (May 2025)](https://openai.com/index/introducing-codex/)

**OpenAI GitHub competitor — RUMOR (Mar 2026)**
- The Information (via Reuters, ~3-4 Mar 2026) reported OpenAI building an internal code-hosting platform after GitHub outages; early-stage, months from completion; staff discussed selling it commercially; Reuters could not verify; OpenAI/Microsoft/GitHub declined comment. No product announced as of Dec 2026 found. [search-summary] — [Yahoo/Reuters](https://finance.yahoo.com/news/openai-developing-alternative-microsofts-github-225013412.html); [Tom's Hardware](https://www.tomshardware.com/tech-industry/openai-building-github-alternative-after-outages-disrupted-engineers); [The Decoder](https://the-decoder.com/openai-is-building-a-github-competitor-that-could-challenge-its-biggest-investor/)
- OpenAI announced acquiring Pierre Computer Company (Code Storage); Code Storage and Pierre's OSS tools to "contribute to Codex"; subject to closing; Pierre bills independently until close. [search-summary; date not confirmed] — [code.storage](https://code.storage/); one secondary source cites Axios.

**Pierre Code Storage — shipped (agent-native git infra, not a forge)**
- Introduced 14 Oct 2025: white-label git infrastructure; distributed, quorum-based; "millions of new repos a day"; claims ~60x faster reads/writes than S3/R2-based git; "ephemeral branches", cold storage, "AI-native APIs"; pitch against GitHub rate limits/auth flows. [verified] — [Introducing Code Storage](https://code.storage/changelog/introducing-code-storage)
- SDKs (TS/Python/Go), CLI, HTTP API, git over HTTPS; GitHub App sync mirroring with LFS (Jul 2026); "Preview Merge" (Jun 2026); Lovable reportedly creates >8M repos/week on it (company claim via LinkedIn). [search-summary] — [code.storage docs](https://code.storage/docs/reference/sdk/index); [llms-full](https://code.storage/llms-full.txt)

**Cloudflare Artifacts — beta (Apr 2026)**
- Published 16 Apr 2026: "versioned storage that speaks Git" for agents/sandboxes/Workers; a repo per session/sandbox/fork, "tens of millions of repos"; each repo is a Durable Object (SQLite, chunked objects, Zig→Wasm git engine, R2 snapshots, KV for tokens); git protocol v1/v2, shallow clones, git-notes; create via Workers binding returning remote URL + token; REST API; `.import()` from GitHub; `fork()` incl. `readOnly` review copies; ArtifactFS (OSS blobless-clone lazy-hydration FS driver). Pricing: $0.15/1k ops (10k free), $0.50/GB-month (1GB free). Private beta, public beta targeted early May 2026. Planned: event subscriptions (push/pull/clone/fork), SDKs, search, Workers Builds CI API. [verified] — [Cloudflare blog](https://blog.cloudflare.com/artifacts-git-for-agents-beta/)

**GitLab Duo Agent Platform — shipped, GA 15 Jan 2026**
- GA 15 Jan 2026 with Agentic Chat and foundational flows (e.g. Developer flow: issue → merge request). [search-summary] — [GitLab press release](https://about.gitlab.com/press/releases/2026-01-15-gitlab-announces-duo-agent-platform-general-availability/); [SD Times](https://sdtimes.com/ai/gitlabs-duo-agent-platform-is-now-generally-available/)
- Flows commit and create pipelines through **service accounts**; foundational-flow service account must be allowed by push rules (flows stall if blocked); flows execute as CI/CD jobs on **runners tagged `gitlab-duo`**. [search-summary] — [Transition to the Agent Platform](https://docs.gitlab.com/administration/gitlab_duo/configure/transition-to-the-agent-platform/)
- Custom flows GA in 19.2 (YAML, can run inside CI/CD pipelines); each flow runs under a scoped service account with "composite identity"; enabling needs Maintainer+ (Aug 2026). Scheduled automations (beta) each run as a dedicated service account so audit events separate agent vs human activity; 19.4 (17 Sep 2026) per-person credit attribution. [search-summary] — [GitLab press 20 Aug 2026](https://about.gitlab.com/press/releases/2026-08-20-gitlab-scales-agentic-ai-across-trusted-software-delivery-workflows/); [GitLab 19.4 press](https://about.gitlab.com/press/releases/2026-09-17-gitlab-19-4-brings-new-agentic-automation-at-a-lower-cost/); [iTWire](https://itwire.com/business-it-news/security/new-gitlab-agentic-automations-clear-the-security-backlog-and-do-up-to-twice-the-work-for-the-same-cost); [custom flows blog](https://about.gitlab.com/ja-jp/blog/multi-step-software-delivery-with-agentic-flows/)

**Factory.ai (Droids) — shipped**
- "Factory Private" runs Droids inside customer VPCs, on-prem, or air-gapped networks; deployment options listed as hosted cloud, BYOK, self-hosted data plane, EU deployment, air-gapped. [search-summary, secondary] — [AlphaSignal](https://alphasignal.ai/news/factory-private-brings-autonomous-coding-droids-inside-enterprise-networks); [Factory llms.txt](https://factory.ai/llms.txt); [Factory "software factory"](https://factory.ai/news/software-factory)
- Droids GA with $50M funding (Sep 2025). [search-summary] — [SiliconANGLE, 25 Sep 2025](https://siliconangle.com/2025/09/25/factory-unleashes-droids-software-agents-50m-fresh-funding/)

**Cognition Devin — shipped**
- Enterprise Cloud or customer-dedicated single-tenant VPC over AWS PrivateLink; reasoning layer always in Cognition's cloud (so not full self-hosting). [search-summary, secondary] — [Warp comparison](https://www.warp.dev/articles/reliable-software-factory-vendors-at-scale)
- Each session runs in its own VM; "machine snapshots" capture a configured environment reused per session; Devin API for creating sessions; triggers from Slack, Linear/Jira, GitHub; hands back PRs; "Knowledge" and "Playbooks"; ACU-based pricing. [prior] — [Devin docs](https://docs.devin.ai/)

**Google Jules — shipped**
- Asynchronous agent: task in, cloud VM, plan, PR out; one source says GA at I/O 2026 (Google announced GA Aug 2025 per prior knowledge — conflict). GitHub-only, cloud-hosted. [search-summary, secondary; conflict noted] — [Hashnode survey](https://hashnode.com/blog/ai-software-factory-tools); [prior] [Jules](https://jules.google/)

**Amazon Kiro / Q Developer — shipped (thin evidence this session)**
- Kiro described as a spec-first agent billed through AWS; nothing found on VPC/self-hosting. [search-summary] — [Hashnode survey](https://hashnode.com/blog/ai-software-factory-tools)
- Kiro autonomous agent ("frontier agent") previewed at re:Invent Dec 2025, works across repos and opens PRs; Q Developer agents could be assigned GitHub issues via a GitHub app (2025). [prior] — [kiro.dev](https://kiro.dev/)

**Sourcegraph Amp — shipped (not researched this session)**
- Amp spun out of Sourcegraph (late 2025); CLI/editor agent with shared "threads"; no forge-side hosting. [prior] — [ampcode.com](https://ampcode.com/)

### Inferences
- The convergent hand-back is "branch + PR, gated by the forge's existing branch protection and human review". No platform lets agents merge to protected branches unreviewed by default; the forge, not the agent product, is the policy enforcement point.
- Identity has converged on "non-human account distinct from the requesting human": GitHub uses a Copilot bot plus co-authorship; GitLab uses per-flow service accounts with composite identity; Cloudflare/Pierre mint per-repo tokens. A self-hosted forge operator can model this directly (bot User CRs, scoped/rotated tokens).
- Sandboxes run on the forge's own CI runner fabric in GitHub (Actions) and GitLab (runners tagged `gitlab-duo`); this is the pattern most transferable to Gitea/Forgejo Actions runners.
- Agent-native hosting splits into "forge for humans reviewing agent output" (Origin) and "git-as-storage substrate with programmatic API, millions of throwaway repos, forks" (Pierre, Artifacts).

### Gaps
- Cursor Origin: no documentation found on branch protection, merge queue, webhooks, audit log, agent identity model, or the Public API; "agent-native" features still unannounced as of the sources read.
- Did not confirm Devin, Jules, Kiro, Amp details against primary docs in this session (marked [prior]).
- Codex cloud's sandbox technology (container vs microVM) not confirmed from 2026 docs.

## Q2. Git-layer scaling problems from agent load and how they were solved

### Takeaway
OpenAI's Pando (Nov 2026) is the best-documented case: Codex-driven parallel work broke their monorepo git hosting (slow fetch/push, merge reliability at times <90%), solved with a Rust, blob-storage-backed, per-branch-CAS git backend that cut median push latency ~80%. Others (Pierre, Cloudflare) attack repo-count scale (millions of repos/day) rather than single-repo contention; GitHub reliability itself (outages) is a cited motive for Origin and OpenAI's rumored forge.

### Cited Findings
- "Scaling Git at OpenAI" published 2 Nov 2026; Pando serving production since Apr 2026. Problem: Codex increased branches, pushes, merges and fetches/clones from dev envs, research jobs and CI; each push could trigger several jobs fetching the same commit; from ~end of 2025 fetches/pushes slow, merges failing, reliability "below 90%" at times. [verified] — [OpenAI](https://openai.com/index/scaling-git-at-openai/)
- Pando design: incoming packfiles streamed to blob storage as immutable blobs, validated in one decode pass without unpacking; separate horizontally scalable metadata store; per-branch ref pointer with CAS-like update (unrelated branches don't contend), O(1) metadata per push; causal (not repo-wide snapshot) consistency; advertises only trunk as negotiation base (ref advertisement with millions of branches could exceed 100 MiB); fetch served via `packfile-uri` with empty inline pack; regional caches with >99% hit rate instead of full replicas; geometric pack compaction (L0–L4). [verified] — [OpenAI](https://openai.com/index/scaling-git-at-openai/)
- Results: median push latency down ~80% (~5x); ~1 PB/day served on "a handful of CPU cores"; peak >57 TB packs in one hour; median branch-push pack <20 KiB, p99 <3 MiB. Built in 10 weeks by one designer + agent teams + a few engineers; agents wrote Lean/TLA+ models. Client patches (parallel pack downloads, explicit haves for `--force-with-lease`) upstreamed via github.com/openai/git. Pando is internal; OpenAI "exploring ways to share" it — no product. [verified] — [OpenAI](https://openai.com/index/scaling-git-at-openai/)
- Secondary claims: merge reliability to 99.99%; quarterly monorepo commits +2,442% Q1 2024→Q4 2026. [search-summary, unverified against primary] — [Interesting Engineering](https://interestingengineering.com/app/read/ai-robotics/openai-pando-git-backend-code-commit-surge); [The New Stack](https://www.thenewstack.io/openai-pando-git-backend/)
- GitHub outages as driver: LeadDev counted 257 GitHub outages in a year; Origin launched during a >6h outage. [verified via TechCrunch] — [TechCrunch](https://techcrunch.com/2026/08/18/cursor-capitalizes-on-github-frustration-launches-rival-hosting-platform/); OpenAI engineers blocked "for up to several hours" by outages [search-summary] — [Tom's Hardware](https://www.tomshardware.com/tech-industry/openai-building-github-alternative-after-outages-disrupted-engineers)
- Repo-count scale: Cloudflare cites "tens of millions of repos" (repo per session/sandbox/fork), with Durable-Object-per-repo; Pierre claims millions of new repos/day, quorum-based storage, 60x faster than S3/R2 git. [verified] — [Cloudflare](https://blog.cloudflare.com/artifacts-git-for-agents-beta/); [Pierre](https://code.storage/changelog/introducing-code-storage)
- Netlify published "how we built git storage for millions" (not read). [search-summary] — [Netlify](https://www.netlify.com/blog/how-we-built-git-storage-for-millions)

### Inferences
- Agent load stresses: (1) ref contention and ref advertisement size with huge branch counts, (2) fan-out fetches from CI per push, (3) repo-creation rate. For a single Gitea/Forgejo StatefulSet, (2) and (3) are the realistic risks; mitigations visible in the landscape are fetch caching, shallow/partial clones, packfile URIs/CDN offload, and pruning ephemeral branches/repos.
- Merge-queue/batching (Graphite, GitHub) is the merge-side answer to high PR volume.

### Gaps
- No public numbers on GitHub's or GitLab's internal changes for agent load.
- No data on Gitea/Forgejo behaviour under agent-scale load from commercial sources.

## Q3. Self-hostability / on-prem and pricing

### Takeaway
Hosting layers are SaaS-only (Origin, Pierre, Artifacts; Pando internal). Execution can be partially brought in-house: GitHub Actions-based agent sessions on self-hosted runners, GitLab self-managed + Duo on own runners, Cursor Self-Hosted Machines (Enterprise), Factory Private (VPC/on-prem/air-gapped), Devin single-tenant VPC (reasoning still in vendor cloud). Pricing is overwhelmingly usage-based (credits/requests/compute) on top of seats.

### Cited Findings
- Origin: included in paid Cursor plans only; no free tier, no self-hosting documented. [verified] — [Origin docs](https://docs.grok.com/build/agents-window/origin)
- Copilot cloud agent: Actions-based sessions support self-hosted runners; compute from account allowance, separate from AI credits; repos must be on GitHub. [verified] — [GitHub docs](https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent)
- GitLab Duo flows run on customer runners (`gitlab-duo` tag), implying self-managed support; credit-based with per-person attribution (19.4). [search-summary] — [GitLab docs](https://docs.gitlab.com/administration/gitlab_duo/configure/transition-to-the-agent-platform/); [GitLab 19.4](https://about.gitlab.com/press/releases/2026-09-17-gitlab-19-4-brings-new-agentic-automation-at-a-lower-cost/)
- Cursor cloud agents on customer-controlled Vercel microVMs via Self-Hosted Machines APIs (Enterprise); Automations billed as cloud-agent usage. [search-summary] — [Vercel docs](https://vercel.com/docs/sandbox/ecosystem/cursor)
- Factory Private: VPC/on-prem/air-gapped. Devin: single-tenant VPC via PrivateLink, brain in Cognition cloud. Cursor reportedly no customer-VPC tier. [search-summary, secondary] — [AlphaSignal](https://alphasignal.ai/news/factory-private-brings-autonomous-coding-droids-inside-enterprise-networks); [Warp](https://www.warp.dev/articles/reliable-software-factory-vendors-at-scale)
- Cloudflare Artifacts: $0.15/1k ops, $0.50/GB-month. [verified] — [Cloudflare](https://blog.cloudflare.com/artifacts-git-for-agents-beta/)

### Inferences
- No commercial vendor offers a self-hosted agent-native *forge*. The self-hosted space is open for Gitea/Forgejo + operator, especially for air-gapped/regulated buyers that Factory Private and Devin VPC target on the execution side.

### Gaps
- Exact current Copilot, Codex, Devin, Factory price points not gathered.

## Q4. Recurring primitives across platforms

### Takeaway
Seven primitives recur: (1) agent as non-human identity (bot/service account) distinct from but attributed to a human; (2) scoped, short-lived, repo-bound credentials; (3) ephemeral sandbox per task (VM/microVM/container/CI job) with egress allowlist; (4) pre-baked environment (setup scripts/snapshots); (5) event and schedule triggers (issue assignment, @mention, webhook, cron); (6) PR/branch hand-back under existing protection rules, human approval, CI gating, merge queue; (7) MCP tool access and per-agent instructions/skills, plus usage/audit attribution separating agent from human.

### Cited Findings
- Identity: GitLab per-flow scoped service accounts with composite identity, separate audit events [search-summary] — [iTWire](https://itwire.com/business-it-news/security/new-gitlab-agentic-automations-clear-the-security-backlog-and-do-up-to-twice-the-work-for-the-same-cost); GitHub Copilot co-authored commits, restricted `copilot/*` branches [prior] — [GitHub risks doc](https://docs.github.com/en/copilot/concepts/agents/coding-agent/risks-and-mitigations)
- Scoped tokens: Cloudflare mints per-repo HTTPS tokens tracked in KV, readOnly forks for review [verified] — [Cloudflare](https://blog.cloudflare.com/artifacts-git-for-agents-beta/)
- Ephemeral sandbox + egress control: Cursor VM per run; Vercel microVM per agent; GitHub cloud sandbox honoring firewall allowlists, Actions 59-min cap; Codex internet off by default with domain/method allowlist via proxy [verified/search-summary] — [Cursor](https://cursor.com/docs/cloud-agent/automations); [GitHub](https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent); [Codex](https://developers.openai.com/codex/cloud/agent-internet)
- Triggers: schedules and repository events (Cursor Automations, GitHub Automations, GitLab scheduled automations); `@codex` mentions; issue assignment; Slack/Linear [verified/search-summary] — sources above
- Runner-hosted execution: GitLab flows on `gitlab-duo` runners; GitHub on Actions incl. self-hosted [search-summary/verified] — [GitLab](https://docs.gitlab.com/administration/gitlab_duo/configure/transition-to-the-agent-platform/); [GitHub](https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent)
- MCP: GitHub repo/personal MCP servers; Cursor Automations configured MCPs [verified/search-summary] — sources above
- Repo-per-session / fork / mirror as primitives: Artifacts fork+import, Pierre GitHub App sync, Origin "Sync from GitHub" [verified] — sources above
- Reviewer aids: Origin Code Tours; Copilot self-review; stack-aware merge queues [verified/search-summary] — sources above

### Inferences
- Mapping to forge-operator CRDs (for the gap analysis): bot `User` with scoped, auto-rotated access tokens and repo/team-scoped permissions; a declarative branch-protection/required-approvals surface on `Repo`; a `Runner` profile labelled for agent jobs with egress policy (NetworkPolicy) and job timeouts; webhook/trigger wiring; GitHub→Gitea mirroring (`MigrateRepo` already exists); audit separation of agent vs human actions; possibly ephemeral repo/branch GC. Merge queue is a known gap in Gitea/Forgejo vs GitHub/GitLab/Graphite.

### Gaps
- No platform publishes a standard for agent identity across forges; MCP is the only cross-vendor interface observed.
- "Agent-first forge" startups beyond Pierre and Cloudflare (and Origin) not surveyed in depth; none found offering self-hosted deployment.
