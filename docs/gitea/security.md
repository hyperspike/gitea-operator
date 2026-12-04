# Security

## Rootless pods

```yaml
spec:
  rootless: true
```

`rootless` runs Gitea from the rootless variant of its image (`spec.image`
with a `-rootless` tag suffix) and runs every container, including anvil and
the init containers, as UID 1000 with no added capabilities, no privilege
escalation, a `RuntimeDefault` seccomp profile and a read-only root
filesystem. The pod meets the `restricted`
[Pod Security Standard](https://kubernetes.io/docs/concepts/security/pod-security-standards/),
so the namespace can enforce it:

```sh
kubectl label namespace git pod-security.kubernetes.io/enforce=restricted
```

The data volume is owned by UID 1000 either way, so `rootless` can be
turned on and off on an existing instance; it rolls the pod.

[Runners](../resources/runners.md) run jobs in Docker, which needs
privileges even with their own `rootless`; keep them in a namespace of
their own that allows that.

## NetworkPolicies

```yaml
spec:
  networkPolicy:
    enabled: true
    ingressFrom:                        # the ingress controller or Gateway proxies
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: ingress-nginx
    clientsFrom:                        # other in-cluster clients, e.g. CI
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: argocd
    # operatorsFrom: the Postgres and Valkey operators (defaulted)
    # metricsFrom:   Prometheus (defaults to every namespace, metrics ports only)
```

The operator creates NetworkPolicies `<name>`, `<name>-db` and
`<name>-valkey` that restrict **ingress** only; Gitea keeps its egress for
mirrors, migrations and webhooks. They need a CNI that enforces them.

| Port | Accepts |
|------|---------|
| Gitea HTTP | `ingressFrom`, runners (pods labelled `hyperspike.io/role: runner`, any namespace), Woodpecker servers (`hyperspike.io/role: woodpecker`, any namespace), the operator's namespace, `clientsFrom` |
| Gitea SSH | runners and `clientsFrom`; plus `ingressFrom` with `gateway.ssh`, or everyone with `externalSSH` |
| Postgres, Valkey | Gitea, their own cluster's pods, `operatorsFrom`; Postgres also Woodpecker servers |
| Metrics (with `prometheus`) | `metricsFrom` |

Woodpecker's workflow pods clone over Gitea's HTTP port and aren't
labelled by the operator; admit their namespace with `clientsFrom`.

`ingressFrom` defaults by ingress class: the `ingress-nginx` namespace for
`nginx`, and namespaces labelled `network.openshift.io/policy-group: ingress`
for `openshift-default`. Other classes and `spec.gateway` have no default:
set it, or the Ingress or Gateway can't reach Gitea (a Warning event says
so). `operatorsFrom` defaults to the `postgres-operator` (Zalando) or
`cnpg-system` (CloudNativePG) namespace and `valkey-operator-system`.

Disabling `networkPolicy` deletes the policies.

The operator's own metrics endpoint has an optional NetworkPolicy too; see
[Monitoring](monitoring.md#the-operators-metrics).

## Credentials

| Credential | Where | Rotation |
|------------|-------|----------|
| Site administrator `gitea`: password, API token and user ID | Secret `<name>-admin` | Generated once. The Secret is the source of truth: anvil keeps the password in the database matching it, so editing the Secret changes the password within a minute or two, without a restart, and a change made in the web UI is reset (anvil logs a warning when it does). The same goes for demoting, deactivating or barring the account from signing in. If it's renamed, the next pod start renames it back, unless it owns packages or another user has taken the name. anvil finds the account by the user ID the operator records in the Secret's `id` key, and never makes another user the admin: a user who registers the name `gitea` after a rename is left alone, and the pod doesn't start until that user is renamed or deleted. |
| Gitea's `SECRET_KEY`, `INTERNAL_TOKEN`, JWT secrets | the data volume's `app.ini` | Generated on first start and kept; carried over by a [restore](backup-restore.md#restoring). |
| Database user | the Postgres operator's Secret | Managed by the Postgres operator. |
| Valkey password | Secret `<name>-valkey` | Managed by the Valkey operator. |
| `/metrics` bearer token | Secret `<name>-metrics-token` | Generated once with `prometheus: true`; delete the Secret to replace it. |
| Object storage key | Secret `<name>-object` | Replaced weekly; the old key works for a day more. None with IRSA or Pod Identity. |
| `User` passwords | Secret `<user>-password`, or the one `spec.password` names | Read when the account is created. |
| Access tokens | one Secret per token | Replaced when its Secret is deleted or its scopes change. |

Secrets a spec references (SMTP, `configFrom`, the search URL, webhook and
Actions secrets) are watched, so editing them applies without touching the
resource that names them.

The operator's own cache holds Secrets and ConfigMaps without their data, and
reads secret values from the API server only when it uses them.

## The operator's permissions

The manager's ClusterRole is generated from the controllers' RBAC markers
([`config/rbac/role.yaml`](../../config/rbac/role.yaml)). It's cluster-wide,
since instances can be in any namespace and the manager applies its own
CRDs; `--watch-namespaces` limits where it acts, not what RBAC allows. It
can create CRDs and patch only its own, and can't delete any.

In the cloud, the operator's identity needs the permissions listed in the
[object storage](../object-storage/README.md) pages, and nothing else.

## Supply chain

Operator and anvil images are signed with cosign; see
[Verifying images](../installation.md#verifying-images).
