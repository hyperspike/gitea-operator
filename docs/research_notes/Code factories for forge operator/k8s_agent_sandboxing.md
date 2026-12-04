# Kubernetes-native building blocks for running untrusted AI coding agents (as of Dec 2026)

Scope: sandboxing, identity, egress/secret control, MCP deployment, audit, and prior-art operator designs that forge-operator (Gitea/Forgejo operator; Cilium, cert-manager, CNPG, Valkey, cloud IAM) could reuse to run coding agents against its forge. Research was done with about 22 search/fetch calls, so several sub-questions are only partly covered. Those are listed under Gaps.

## 1. kubernetes-sigs/agent-sandbox: API shape, status, runtimes, warm pools, snapshot/resume

### Takeaway
agent-sandbox is the de facto Kubernetes primitive. It is a SIG Apps subproject, Apache-2.0, now on a 1.x release line (v1.0.13, 3 Dec 2026) with `v1beta1` APIs. It has a core `Sandbox` (a single stateful pod with a stable hostname) and an extensions group (`SandboxTemplate`, `SandboxWarmPool`, `SandboxClaim`). Isolation is delegated to RuntimeClass (gVisor, Kata, and on EKS, Nitro Sandboxes). GKE ships it GA, and AWS and Red Hat ship builds of it. Suspend/resume releases the pod and keeps PVCs. Memory/process snapshot exists only through GKE Pod Snapshots.

### Cited Findings
- **Status and history:** announced as a SIG Apps subproject on 5 Feb 2026. v0.1.0 was the first official release and brought the core `Sandbox` plus the `SandboxTemplate`, `SandboxClaim` and `SandboxWarmPool` extensions. v0.1.1 added stability and observability work and a docs site. Releases up to v0.4.3 were announced on 1 May 2026 — [SIG Apps announce](https://groups.google.com/a/kubernetes.io/g/sig-apps/c/XH3OAF60WVM); [K8s blog, 20 Mar 2026, Janet Kuo & Justin Santa Barbara](https://kubernetes.io/blog/2026/03/20/running-agents-on-kubernetes-with-agent-sandbox)
- **Current release line:** v1.0.7 (15 Oct) through v1.0.13 (3 Dec). Releases come roughly weekly — [GitHub releases](https://github.com/kubernetes-sigs/agent-sandbox/releases)
- **License and requirements:** Apache-2.0; Kubernetes 1.25+ (1.29+ recommended); about 4.8k stars — [repo README](https://github.com/kubernetes-sigs/agent-sandbox)
- **API groups:** core `agents.x-k8s.io/v1beta1` `Sandbox` ("a declarative API for managing a single, stateful pod with a stable identity and persistent storage"). Its lifecycle covers creation, scheduled deletion, and pause/resume. Extensions are in `extensions.agents.x-k8s.io` — [README](https://github.com/kubernetes-sigs/agent-sandbox); [overview docs](https://agent-sandbox.sigs.k8s.io/docs/getting_started/overview/)
  ```yaml
  apiVersion: agents.x-k8s.io/v1beta1
  kind: Sandbox
  metadata: {name: my-sandbox}
  spec:
    podTemplate:
      spec:
        containers:
        - name: my-container
          image: <IMAGE>
  ```
- **Version skew:** the upstream extensions are `v1beta1`, but GKE's add-on, Filestore and some AWS examples still show `v1alpha1` — [search summary of GKE CRD ref](https://docs.cloud.google.com/kubernetes-engine/docs/reference/crds/agentsandbox)
- **SandboxClaim shape (verbatim, EKS guide, controller pinned v1.0.10):**
  ```yaml
  apiVersion: extensions.agents.x-k8s.io/v1beta1
  kind: SandboxClaim
  metadata: {name: session-1234, namespace: agents-execution}
  spec:
    warmPoolRef: {name: execution-pool}
    lifecycle:
      shutdownPolicy: Delete          # default is Retain (leaks)
      shutdownTime: "2030-01-01T12:00:00Z"
      ttlSecondsAfterFinished: 3600
  ```
  A claim can instead name `sandboxTemplateRef`. The claim reports a `Ready` condition with the bound sandbox, e.g. `session-1234 True execution-pool-pjlrs DependenciesReady` — [AWS EKS: sandbox per agent session](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **SandboxTemplate fields named in docs:** `networkPolicyManagement: Unmanaged`, `volumeClaimTemplatesPolicy: Allowed`, and `volumeClaimTemplates`. A claim may add a workspace volume, but then it cold-starts instead of adopting a warm pod. `Sandbox.spec.operatingMode: Running|Suspended`. `SandboxWarmPool.spec.sandboxTemplateRef.name` + `replicas` — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html); [warm-pool quickstart](https://agent-sandbox.sigs.k8s.io/docs/use-cases/examples/warmpool-quickstart/)
- **Default network policy risk:** by default the controller writes a NetworkPolicy per template. With no rules supplied, that policy "permits egress to the public internet except private ranges". AWS recommends `networkPolicyManagement: Unmanaged` plus a cluster deny-all — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **Upstream example templates:** `secure-sandboxtemplate.yaml` (gVisor plus a tight NetworkPolicy) and `llm.yaml` (`hostAliases` plus a scoped egress NetworkPolicy) — [warm-pool quickstart](https://agent-sandbox.sigs.k8s.io/docs/use-cases/examples/warmpool-quickstart/)
- **Suspend is not pause:** `operatingMode: Suspended` terminates the pod. Resuming starts a new pod (new UID) on the same volume. Memory and processes are lost — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html). Suspend/resume reached the Go, Python and TypeScript SDKs in v1.0.12. Memory-preserving snapshot/restore needs GKE Pod Snapshot CRDs and a gVisor RuntimeClass (v1.0.8, RL example) — [releases](https://github.com/kubernetes-sigs/agent-sandbox/releases)
- **Pooled identity caveat:** every pooled sandbox runs as the template's ServiceAccount, and claiming does not change identity. For per-tenant authority, use one pool per identity or create on demand — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **Agent RBAC guidance:** an agent driving claims gets create/get/list/watch/delete on claims, read on pods and sandboxes, and `pods/exec`. It gets nothing on templates, pools or secrets, and no `patch` on Sandbox, because RBAC has no field-level grants and there is no suspend subresource. Pool name and namespace go in config and are never a model-filled tool argument — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **Data plane components:** `sandbox-router` is an HTTP/gRPC reverse proxy for SDK traffic. It is needed for gVisor/Kata, where port-forward doesn't work, and has a Helm chart (v1.0.9) and sandbox-scoped v2 tokens (v1.0.12). `sandboxd` is an in-sandbox daemon for exec/files/watch, with bearer auth (v1.0.7) and `ExecuteWithLimits` (v1.0.10). v1.0.8 added `failedPodPolicy` (Retain/Recreate) and creation-latency metrics. v1.0.13 added persistent `PodScheduled`/`Finished` conditions — [releases](https://github.com/kubernetes-sigs/agent-sandbox/releases); [overview](https://agent-sandbox.sigs.k8s.io/docs/getting_started/overview/)
- **Vendor builds:**
  - **GKE Agent Sandbox:** GA on 20 May 2026, after a preview at KubeCon NA Nov 2025. Native gVisor plus default-deny NetworkPolicy, pluggable Kata, and Pod Snapshots to suspend and resume "in seconds". Vendor claims: 300 allocations/s per cluster and "90% of allocations complete in 200 ms". Also announced Agent Substrate, a new OSS project with a minimal control plane for very high suspend/resume churn — [Google Cloud blog](https://cloud.google.com/blog/products/containers-kubernetes/bringing-you-agent-sandbox-on-gke-and-agent-substrate)
  - **Red Hat build of Agent Sandbox:** 15 Jul 2026, uses OpenShift sandboxed containers, i.e. Kata `runtimeClassName: kata` / `kata-remote` set by the admin in the SandboxTemplate. Suspend/resume was "expected" later. Its demo shows a prompt-injection container breakout being contained only with Kata — [Red Hat Developer](https://developers.redhat.com/index%2ephp/articles/2026/07/15/red-hat-build-agent-sandbox-isolated-workload-management-kubernetes)
  - **EKS:** reference stack pins agent-sandbox v1.0.10 with "Nitro Sandboxes providing the isolation" — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **Proposed credential-vault proxy:** open issue #1045 (opened 26 Jun 2026; `priority/important-longterm`, no assignee). It proposes injecting credentials in transit. The discussion flags that HTTP-only proxies miss SSH, DB and cloud CLIs. Ideas include TTLs tied to the sandbox lease with revocation on delete, and an `EnforcementVerified` condition (follow-up #2371). A kind-based lab found an open-egress window at startup and DNS exfiltration through cluster DNS — [issue #1045](https://github.com/kubernetes-sigs/agent-sandbox/issues/1045)

### Inferences
- forge-operator should depend on agent-sandbox (claim per agent task through `SandboxClaim`, with an admin-owned `SandboxTemplate`) rather than reinvent pod lifecycle. The shape to copy is template (admin) / pool / claim (per run, with `shutdownTime` + `shutdownPolicy: Delete` + TTL).
- An agent working on a git repo needs a workspace. It can clone into ephemeral disk and still adopt warm pods. A PVC workspace forfeits the warm pool.
- Since pooled sandboxes share the template SA, per-run forge credentials must be injected after claim, through a broker or proxy, not through the pod's SA.
- forge-operator already uses Cilium. Setting `networkPolicyManagement: Unmanaged` and owning CiliumNetworkPolicies (FQDN rules to the forge plus the LLM gateway only) fits its existing `network_policy.go`. The DNS-exfil finding argues for Cilium DNS-proxy L7 rules, not just CIDR rules.

### Gaps
- No verbatim YAML for `SandboxTemplate`/`SandboxWarmPool` was retrieved. The raw example path 404'd, and the K8s blog body was truncated by the fetch tool.
- The exact v1.0.0 date and the date `v1beta1` graduated weren't confirmed.

## 2. Runtime isolation: gVisor, Kata, Firecracker/microVMs, managed support

### Takeaway
All three hyperscalers now pair agent-sandbox with stronger-than-runc isolation: GKE uses gVisor, OpenShift uses Kata/peer-pods, and EKS uses Nitro Sandboxes. This is selected through RuntimeClass in the template, so the operator can stay runtime-agnostic.

### Cited Findings
- The project "delegates isolation to Sandbox Runtimes (like gVisor or Kata Containers)" via RuntimeClass — [README](https://github.com/kubernetes-sigs/agent-sandbox)
- GKE: native gVisor and pluggable Kata. Pod Snapshots are gVisor-only — [Google blog](https://cloud.google.com/blog/products/containers-kubernetes/bringing-you-agent-sandbox-on-gke-and-agent-substrate); [releases v1.0.8](https://github.com/kubernetes-sigs/agent-sandbox/releases)
- OpenShift: Kata (`kata`, `kata-remote` for peer-pod VMs). Red Hat says without Kata "the workload still runs directly on the worker node's kernel" — [Red Hat](https://developers.redhat.com/index%2ephp/articles/2026/07/15/red-hat-build-agent-sandbox-isolated-workload-management-kubernetes)
- EKS: Nitro Sandboxes. AWS: "A sandbox takes longer to start than a container", hence warm pools — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- With gVisor/Kata, direct pod port-forward is unavailable, so traffic goes through sandbox-router — [overview](https://agent-sandbox.sigs.k8s.io/docs/getting_started/overview/)

### Inferences
- The operator should let users name a RuntimeClass (defaulting to none, or erroring for "untrusted" mode) and not hard-code gVisor. Minikube/kind dev clusters can install gVisor's runsc. Kata needs nested virtualization (the user's minikube uses kvm2, which may permit it).

### Gaps
- No primary benchmark numbers were gathered for gVisor vs Kata vs Firecracker cold start or syscall overhead. GKE's 200 ms p90 is warm-pool allocation, not cold boot.
- AKS sandbox support (Kata/"Pod Sandboxing") and its status were not researched this session.

## 3. Self-hostable sandbox platforms (E2B, Daytona, OpenSandbox, microsandbox, Arrakis)

### Takeaway
For a K8s operator, the self-hostable options with permissive licenses are agent-sandbox (Apache-2.0), Alibaba OpenSandbox (Apache-2.0, has a K8s CRD), E2B infra (Apache-2.0, but you run their whole control plane) and microsandbox (Apache-2.0). Daytona reportedly went closed-core in June 2026.

### Cited Findings
- **OpenSandbox (Alibaba):** Apache-2.0. Its Kubernetes runtime uses a `BatchSandbox` CRD (`sandbox.opensandbox.io/v1alpha1`) for pooled, pre-warmed sandboxes. It has an egress sidecar/MITM proxy that injects credentials into outbound requests — [GitHub](https://github.com/alibaba/OpenSandbox); [K8s runtime docs](https://www.mintlify.com/alibaba/OpenSandbox/deployment/kubernetes-runtime); [agent-sandbox #1045 citing it as prior art](https://github.com/kubernetes-sigs/agent-sandbox/issues/1045)
- **E2B:** Apache-2.0. Its infra is in `e2b-dev/infra`, and running it at scale means operating E2B's control plane — [northflank comparison](https://northflank.com/blog/daytona-vs-e2b-ai-code-execution-sandboxes); [bex.co](https://bex.co/blog/2026/09/14/ai-agent-sandbox-market-e2b-modal-daytona) (secondary or promotional sources)
- **Daytona:** several 2026 sources say the core went closed-source in June 2026 and the public repo is archived. Helm charts run only runners, with the control plane on Daytona's side. A community fork, "Nightona", exists — [temps.sh](https://temps.sh/blog/best-e2b-alternatives-ai-sandboxes-2026); [bex.co](https://bex.co/blog/2026/09/14/ai-agent-sandbox-market-e2b-modal-daytona) (secondary; not verified against Daytona's repo)
- **microsandbox:** reported Apache-2.0 and self-hosted by design — [temps.sh](https://temps.sh/blog/best-e2b-alternatives-ai-sandboxes-2026) (single secondary source)
- **Managed agents:** agent-sandbox has a "use-cases/anthropic-managed-agents" docs page, which suggests integration with hosted agent harnesses — [agent-sandbox docs](https://agent-sandbox.sigs.k8s.io/docs/use-cases/anthropic-managed-agents/) (not opened)

### Inferences
- forge-operator should not embed a whole sandbox platform. agent-sandbox is the CRD-level fit. OpenSandbox's egress-sidecar credential injection is the design to borrow.

### Gaps
- Arrakis was not researched. microsandbox's K8s story and Firecracker usage were not verified. Daytona's licence change came only from secondary sources.

## 4. Egress control and secret handling (LLM gateways, credential injection, Cilium FQDN)

### Takeaway
The consensus 2026 pattern: the agent sends requests without credentials, a proxy outside the sandbox boundary attaches them per destination host, and a default-deny egress policy makes the proxy unavoidable. agentgateway (Linux Foundation / AAIF) is the leading open gateway for LLM plus MCP traffic, with RFC 8693 token exchange.

### Cited Findings
- **agentgateway:** created Mar 2025 by Solo.io and donated to the Linux Foundation on 25 Aug 2025. It later joined the Agentic AI Foundation (AAIF, June 2026). It is a proxy for MCP, A2A, LLM (OpenAI-compatible unified API), HTTP and gRPC traffic, with Gateway API conformance, xDS config, JWT, RBAC and mTLS. Its K8s docs are at version 1.0.x (correction, 2026-12-04: the latest release is v1.8.1 on 1 Dec 2026; documentation paths don't track release numbers) — [LF press](https://linuxfoundation.org/press/linux-foundation-welcomes-agentgateway-project-to-accelerate-ai-agent-adoption-while-maintaining-security-observability-and-governance); [agentgateway AAIF blog](https://agentgateway.dev/blog/2026-06-04-agentgateway-joins-aaif/); [K8s docs 1.0.x](https://agentgateway.dev/docs/kubernetes/1.0.x/)
- **Credential brokering taxonomy** (IETF draft `draft-hartman-credential-broker-4-agents-00`, Mar 2026):
  - Model A: a proxy injects the credential, and the agent never holds it.
  - Model B: mint a short-lived scoped token for the agent.
  - Model C: hand over a long-lived credential, then revoke it (weakest).

  The draft recommends B. agentgateway argues A is stronger for most enterprises. Open-source agentgateway supports `backendAuth.oauthTokenExchange` (RFC 8693, RFC 7523 JWT bearer, Entra OBO). The enterprise STS stores per-user upstream tokens (SQLite by default; Postgres recommended) — [agentgateway blog, 27 Jul 2026](https://agentgateway.dev/blog/2026-07-27-credential-injection-ai-agent-egress-cb4a/)
- **Infisical Agent Vault:** an open-source HTTP credential proxy that uses `HTTPS_PROXY`/iptables to force egress through it — [codeline review](https://www.codeline.co/thoughts/repo-review/2026/agent-vault-credential-proxy-for-ai-agents); [#1045](https://github.com/kubernetes-sigs/agent-sandbox/issues/1045)
- **hermes-agent-operator design:** a sidecar egress-allowlist proxy that injects real credentials per destination host. Even if the agent bypasses the proxy, it never obtains the credentials — [hermes-agent-operator #92](https://github.com/hermeum/hermes-agent-operator/issues/92)
- **Placement and enforcement:** put the proxy outside the sandbox boundary and terminate TLS with a per-instance ephemeral CA. A proxy alone doesn't help if traffic bypasses it, so block direct egress with NetworkPolicy — [Zujkowski](https://williamzujkowski.github.io/posts/2026-07-02-agentic-ai-sandbox-secret-proxying-gap/); [penligent](https://www.penligent.ai/hackinglabs/securing-ai-sre-agents-with-credential-proxies-and-sandboxes/)

### Inferences
- For forge-operator, the forge itself is the main egress target, and the operator controls it. That means Model B can be done natively: mint a per-run, repo-scoped, short-TTL forge token (Forgejo v15 repo-scoped tokens; see §5) and revoke it when the claim finishes. LLM API keys should follow Model A through a gateway (agentgateway or LiteLLM) running outside the sandbox namespace.
- A CiliumNetworkPolicy with `toFQDNs` (LLM gateway Service and forge Service only) plus DNS L7 visibility addresses the DNS-exfil and startup-window findings from #1045.

### Gaps
- LiteLLM, Envoy AI Gateway and kgateway were not researched this session (licence, CRDs, versions). Cilium FQDN policy specifics were not re-verified for 2026.

## 5. Agent identity: short-lived scoped tokens, SPIFFE, SA token projection → forge tokens

### Takeaway
Forgejo now supports exactly the primitive needed. "Authorized Integrations" accept a Generic JWT from any OIDC-discoverable `https` issuer, with claim rules, and authenticate with access-token scopes. Forgejo v15 (Apr 2026) also added repo-scoped tokens and Actions OIDC. A projected Kubernetes SA token (issuer with discovery and JWKS) could be trusted directly by Forgejo. Gitea has no confirmed equivalent.

### Cited Findings
- **Forgejo Authorized Integrations:** JWT-authenticated API requests with "no static long-lived credentials". The issuer must be `https` with `.well-known/openid-configuration`, and `jwks_uri` must be on the same host. Types: "Forgejo Actions (Local)" (restrict by repo, workflow, ref, event) or "Generic JWT" (issuer plus Claim Rules JSON with `eq`, `in`, `glob`, `glob-in` and `nest` ops). Requests authenticate as the integration owner with selected access-token scopes. Docs cover v17.0.2. The introduction version was not stated, and Kubernetes isn't mentioned — [Forgejo docs](https://forgejo.org/docs/latest/user/api/authorized-integrations/)
- **Forgejo v15.0 (16 Apr 2026):** repo-scoped tokens and OIDC ID tokens for Actions. Issuer `<instance>/api/actions`, default expiry 1 h. Users reported AWS STS and `kid` validation problems — [Forgejo v15 release](https://forgejo.org/2026-04-release-v15-0); [Forgejo OIDC docs](https://forgejo.org/docs/latest/user/actions/security-openid-connect/); [AWS re:Post](https://www.repost.aws/questions/QUwjGlvoXrQte2GocHiJrjeA/aws-sts-rejects-valid-forgejo-oidc-token)
- **Gitea:** issue #33681 requests compliant OIDC tokens for Actions. The internal `ACTIONS_RUNTIME_TOKEN` isn't compliant, and the implementation status is unconfirmed — [Gitea #33681](https://github.com/go-gitea/gitea/issues/33681)
- **Pooled sandbox identity:** pooled sandboxes all carry the template SA's identity, so per-tenant identity needs per-identity pools or on-demand creation — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)
- **"Secretless agents" survey:** moving from `.env` files to workload identity — [zylos.ai](https://zylos.ai/research/2026-05-09-secretless-ai-agents-workload-identity/) (secondary, not opened)

### Inferences
- **Forgejo:** the operator could create an Authorized Integration per agent "bot" user, with issuer set to the cluster's SA issuer and claim rules pinning `sub=system:serviceaccount:<ns>:<sa>`. The pod then calls the Forgejo API with a projected token (custom audience, short TTL). This requires a publicly reachable `https` issuer/JWKS (EKS/GKE/AKS provide one; minikube would need `--service-account-issuer` work).
- **Gitea:** fall back to the operator minting a scoped PAT per run (through the existing `internal/client`) and deleting it on claim completion. anvil's direct DB access is another option.
- This mirrors forge-operator's existing IRSA/GKE WI/Azure WI binding of a role to the Gitea SA.

### Gaps
- SPIFFE/SPIRE use for agents was not researched. Whether a K8s SA token passes Forgejo's checks (same-host `jwks_uri`, `https` issuer) is unverified.

## 6. MCP deployment on Kubernetes (ToolHive, kagent, gateways)

### Takeaway
Two CRD designs dominate:
- ToolHive's `MCPServer` (`toolhive.stacklok.dev/v1beta1`) plus `MCPRemoteProxy`, `MCPServerEntry` and `VirtualMCPServer`.
- kagent (CNCF Sandbox), with `Agent` + `ModelConfig` (`kagent.dev/v1alpha2`).

agentgateway federates MCP.

### Cited Findings
- **ToolHive operator:** the `MCPServer` CRD is namespaced and `v1beta1`, earlier `v1alpha1`. It "turn[s] each resource into a running, proxied MCP server with the configured transport, authentication, telemetry, and tool filtering". Related CRDs: `MCPRemoteProxy`, `MCPServerEntry`, `VirtualMCPServer`. CRDs ship as a separate Helm chart — [MCPServer ref](https://docs.stacklok.com/toolhive/reference/crds/mcpserver); [CRD index](https://docs.stacklok.com/toolhive/reference/crds); [deploy guide](https://docs.stacklok.com/toolhive/guides-k8s/deploy-operator)
- **ToolHive lesson:** PR #2015 cut the `MCPServer` CRD from about 9,500 lines to 651 by not embedding a full PodTemplateSpec, which had broken client-side apply — [toolhive PR #2015](https://github.com/stacklok/toolhive/pull/2015)
- **kagent:** CNCF Sandbox, accepted 22 May 2025 per the CNCF page (other sources say April 2025). `Agent` with a separate `ModelConfig` resource at `kagent.dev/v1alpha2` (alpha) — [CNCF](https://www.cncf.io/projects/kagent/); [API ref](https://www.kagent.dev/docs/kagent/resources/api-ref)
- The kagent.dev homepage reportedly says "kagent and Agent Substrate are Apache 2.0 licensed CNCF Sandbox projects" — [kagent.dev](https://kagent.dev/) (from a search snippet, not verified)
- agentgateway does MCP routing and federation with JWT, RBAC and mTLS — [LF press](https://linuxfoundation.org/press/linux-foundation-welcomes-agentgateway-project-to-accelerate-ai-agent-adoption-while-maintaining-security-observability-and-governance)

### Inferences
- The forge's own MCP server (Gitea and Forgejo have MCP servers; not verified here) could be deployed as a ToolHive `MCPServer` or behind agentgateway, so agents get forge tools through a policy point instead of a raw token.
- forge-operator's CRDs should copy ToolHive's lesson: expose a narrow pod-override surface (e.g. `runtimeClassName`, resources, image), or reference a `SandboxTemplate`, rather than embedding PodTemplateSpec. This also fits the operator's Cilium-model CRD install.

### Gaps
- Field-level kagent `Agent` spec and the MCP gateway CRD details were not retrieved. kgateway's relationship to agentgateway was not researched.

## 7. Audit and observability (OTel GenAI semconv, session logs)

### Takeaway
The OpenTelemetry GenAI conventions, including agent spans (`invoke_agent`, `create_agent`, tool and model child spans) and MCP conventions, are still "Development" status. In June 2026 (semconv v1.42.0) they moved to a separate `semantic-conventions-genai` repo. Pin a version.

### Cited Findings
- The agent and framework span spec defines `create_agent`. Write-ups describe `invoke_agent` root spans with child model and tool spans — [OTel agent spans](https://opentelemetry.io/docs/specs/semconv/gen-ai/gen-ai-agent-spans/index.md); [towardsai](https://pub.towardsai.net/tracing-ai-agents-what-otels-genai-spans-actually-capture-560fafc96de2)
- v1.42.0 (12 Jun 2026) moved GenAI and MCP conventions to `semantic-conventions-genai`. All `gen_ai.*` signals are Development, with no tagged release as of 16 Jul 2026 — [dev.to/azena-ai](https://dev.to/azena-ai/opentelemetrys-genai-semantic-conventions-are-not-stable-yet-heres-what-actually-shipped-in-2026-3mke); [dash0](https://www.dash0.com/knowledge/opentelemetry-genai-semantic-conventions-explained)
- Datadog supports GenAI semconv v1.37+ — [Datadog](https://www.datadoghq.com/blog/llm-otel-semantic-convention.md)
- Audit-related agent-sandbox pieces: creation-latency metrics (v1.0.8), router traffic metrics (v1.0.7), and the `agent_sandboxes` gauge with an `operating_mode` label — [releases](https://github.com/kubernetes-sigs/agent-sandbox/releases). #1045 discussion asks for per-request attribution at the egress proxy — [#1045](https://github.com/kubernetes-sigs/agent-sandbox/issues/1045)

### Inferences
- The gateway (LLM plus MCP plus forge proxy) is the natural audit point. The forge's own audit trail (commits, PRs and API calls by the bot user) already provides durable attribution. forge-operator already integrates Prometheus.

### Gaps
- No standard "agent session log" format was found.

## 8. Prior-art operators with Agent/Task CRDs

### Takeaway
The best templates to emulate:
- agent-sandbox's template/pool/claim split, with claim lifecycle `shutdownTime`/`shutdownPolicy`/`ttlSecondsAfterFinished`.
- kagent's `Agent` + `ModelConfig` separation.
- ToolHive's slim CRDs.
- OpenSandbox's `BatchSandbox` pooling.

The ARC and Tekton analogues (ephemeral runner per job; TaskRun with TTL and status conditions) are well known, but they were not re-verified in this session.

### Cited Findings
- agent-sandbox claim lifecycle, conditions (`Ready`, `PodScheduled`, `Finished`) and `failedPodPolicy` — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html); [releases](https://github.com/kubernetes-sigs/agent-sandbox/releases)
- kagent `Agent`/`ModelConfig` (`kagent.dev/v1alpha2`) — [kagent API ref](https://www.kagent.dev/docs/kagent/resources/api-ref)
- OpenSandbox `BatchSandbox` (`sandbox.opensandbox.io/v1alpha1`) — [OpenSandbox K8s runtime](https://www.mintlify.com/alibaba/OpenSandbox/deployment/kubernetes-runtime)
- AWS separates a "reasoning" namespace from an "execution" namespace. The reasoning tier holds a Role only in the execution namespace — [EKS guide](https://docs.aws.amazon.com/eks/latest/userguide/agents-sandbox-lifecycle.html)

### Inferences
- A forge-operator `AgentTask`/`AgentRun` CRD could reference:
  - a `Repo` (existing CRD)
  - an issue or PR
  - a `SandboxTemplate`
  - an LLM gateway or ModelConfig ref

  The controller would create a `SandboxClaim` with `shutdownTime`, mint a scoped forge credential (Forgejo Authorized Integration or a per-run PAT), and report `Ready`/`Succeeded` conditions through `finishStatus`. That matches existing conventions in `conditions.go`. The forge-operator `Runner` CRD (Actions runners) is the closest internal analogue.

### Gaps
- ARC `AutoscalingRunnerSet`/`EphemeralRunner`, Tekton `TaskRun` and Kubeflow details were not fetched this session. Citations for those analogues would need a follow-up.
