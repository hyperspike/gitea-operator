# Installation

## Prerequisites

- A recent Kubernetes: the operator is developed and tested against 1.37.
  Runners need 1.29 or later (native sidecars), and 1.33 with
  `userNamespaces`.
- A Postgres operator: the
  [Zalando Postgres Operator](https://github.com/zalando/postgres-operator)
  (the default `spec.postgres.provider`) or
  [CloudNativePG](https://cloudnative-pg.io) (`provider: cnpg`). You only
  need the one your instances use.
- A default StorageClass, preferably one that allows volume expansion so
  [volume sizes](gitea/database.md#volume-sizes) can grow.
- `linux/amd64` or `linux/arm64` nodes. The operator and
  [anvil](architecture.md#anvil) images are published for both, as is every
  image the operator deploys by default (Gitea, Forgejo, the runners,
  Woodpecker, Postgres and its exporter), so clusters may mix the two.

Optional, for the features that use them:

| Component | Needed for |
|-----------|------------|
| [cert-manager](https://cert-manager.io) | `spec.tls`, `spec.gateway.certificate`, and the chart's `certManager.enabled` |
| [Valkey operator](https://github.com/hyperspike/valkey-operator) | `spec.valkey` |
| [Prometheus operator](https://prometheus-operator.dev) | `spec.prometheus`, and the chart's `prometheus.enabled` |
| An ingress controller | `spec.ingress` (ingress-nginx is the default class) |
| [Gateway API](https://gateway-api.sigs.k8s.io) CRDs and an implementation | `spec.gateway` |
| A CNI that enforces NetworkPolicies | `spec.networkPolicy` |

[`hack/quickstart.sh`](../hack/quickstart.sh) installs the backing operators:
`CNPG=1 TLS=1 VALKEY=1 PROMETHEUS=1 hack/quickstart.sh` (without `CNPG=1` it
installs Zalando). With `TLS=1` it also creates `selfsigned` and
`letsencrypt` ClusterIssuers from [`hack/issuer.yaml`](../hack/issuer.yaml).

The operator doesn't need these to start: a `Forge` that asks for a missing
one reports it in its conditions (for example `PostgresOperatorMissing` or
`GatewayAPIMissing`) and carries on once it's installed.

## Install with Helm

```sh
helm install forge-operator oci://ghcr.io/hyperspike/charts/forge-operator \
  --namespace forge-operator-system --create-namespace
kubectl -n forge-operator-system rollout status deployment -l control-plane=controller-manager
```

The chart's [values](../dist/chart/values.yaml) cover:

| Value | Default | |
|-------|---------|---|
| `manager.replicas` | `2` | With leader election one replica reconciles and the other takes over. |
| `manager.leaderElection` | `true` | Turning it off needs `replicas: 1`. |
| `manager.args` | `[]` | Extra [manager flags](#manager-flags), e.g. `--watch-namespaces=git`. |
| `manager.resources` | 10m/64Mi requests, 500m/128Mi limits | |
| `manager.nodeSelector`, `tolerations`, `affinity` | | Placement of the manager pods. |
| `serviceAccount.annotations` | | Bind a cloud identity for [object storage](object-storage/README.md), e.g. `eks.amazonaws.com/role-arn`. |
| `cloud.aws.ack`, `cloud.gcp.configConnector`, `cloud.azure.serviceOperator` | off | Create the operator's [cloud identity](object-storage/README.md#setting-up-the-operators-identity) with ACK, Config Connector or Azure Service Operator, and set the flags that go with it. |
| `metrics.enabled`, `metrics.secure` | `true`, `true` | The [operator's metrics](gitea/monitoring.md#the-operators-metrics) on port 8443. |
| `certManager.enabled` | `false` | Serve metrics with a cert-manager certificate. |
| `prometheus.enabled` | `false` | Add a ServiceMonitor for the manager. |

## Install from the release bundle

```sh
LATEST=$(curl -s https://api.github.com/repos/hyperspike/forge-operator/releases/latest | jq -r .tag_name)
kubectl apply -f https://github.com/hyperspike/forge-operator/releases/download/$LATEST/install.yaml
kubectl -n forge-operator-system rollout status deployment -l control-plane=controller-manager
```

The bundle is built from [`config/default`](../config/default). Its
`[NETWORK-POLICY]`, `[CERTMANAGER]` and `[PROMETHEUS]` sections are off;
to turn them on, build the bundle from source with them uncommented (see
[Development](development.md)).

### Moving from the bundle to the chart

Helm won't adopt objects the bundle created, so delete the bundle first.
Delete the **latest** release's bundle, which names the same objects but has
no CRDs, so your instances stay:

```sh
kubectl delete -f https://github.com/hyperspike/forge-operator/releases/download/$LATEST/install.yaml
```

Don't delete an older bundle that you installed from: early releases shipped
the CRDs, and deleting a CRD deletes every resource of its kind.

## CRDs

Neither the chart nor the bundle contains the CustomResourceDefinitions. The
operator applies its own when it starts, as Cilium does, so they always
match the running version:

- A release never replaces CRDs that a newer release applied, so rolling the
  operator back doesn't downgrade them.
- The manager can create CRDs, and read and patch only its own. It can't
  delete any, so uninstalling the operator leaves the CRDs, and every
  `Forge`, `User`, `Org` and `Repo`, in place.
- Tools that need the CRDs before the operator runs (a GitOps tool applying
  `Forge`s in the same sync, say) should wait for the operator to be ready.

## Manager flags

Pass flags with the chart's `manager.args`, or in the bundle's Deployment.
Flags with an environment variable fall back to it when unset.

| Flag | Environment | Default | |
|------|-------------|---------|---|
| `--watch-namespaces` | `WATCH_NAMESPACE` | all | Comma-separated namespaces to reconcile. See [below](#watched-namespaces). |
| `--leader-elect` | | `false` | The chart and bundle turn it on. |
| `--metrics-bind-address` | | `0` (off) | `:8443` for HTTPS, `:8080` for HTTP. The chart and bundle use `:8443`. |
| `--metrics-secure` | | `true` | Serve metrics over HTTPS to callers allowed to `get /metrics`. |
| `--metrics-cert-path` | | self-signed | Directory with `tls.crt` and `tls.key` for the metrics server. |
| `--metrics-cert-name`, `--metrics-cert-key` | | `tls.crt`, `tls.key` | File names in `--metrics-cert-path`. |
| `--health-probe-bind-address` | | `:8081` | `/healthz` and `/readyz`. |
| `--enable-http2` | | `false` | HTTP/2 for the metrics server. Off because of HTTP/2 rapid reset CVEs. |
| `--aws-permissions-boundary` | `AWS_PERMISSIONS_BOUNDARY` | | Permissions boundary for the IAM users and roles made for `type: s3` storage. See [AWS](object-storage/aws.md#the-operators-policy). |
| `--eks-cluster-name` | `EKS_CLUSTER_NAME` | | EKS cluster for `credentials: podIdentity`. |
| `--eks-cluster-region` | `EKS_CLUSTER_REGION` | bucket's region | Region of `--eks-cluster-name`. |
| `--oidc-issuer` | `OIDC_ISSUER` | read from the API server | Service account token issuer, for `credentials: irsa`. |
| `--azure-subscription-id` | `AZURE_SUBSCRIPTION_ID` | | Subscription for `type: azure` storage. |
| `--azure-resource-group` | `AZURE_RESOURCE_GROUP` | | Resource group storage accounts are created in. |
| `--azure-key-vault` | `AZURE_KEY_VAULT_ID` | | Key Vault for storage account keys. |
| `--azure-encryption-identity` | `AZURE_ENCRYPTION_IDENTITY_ID` | | Managed identity storage accounts reach their key with. |
| `--azure-subnets` | `AZURE_SUBNETS` | | Subnets allowed to reach storage accounts. |
| `--azure-ip-ranges` | `AZURE_IP_RANGES` | | Public addresses allowed to reach storage accounts. |
| `--image-registry` | `IMAGE_REGISTRY` | upstream registries | Registry mirror to pull default images from. See [below](#mirrored-and-air-gapped-registries). |
| `--zap-log-level`, `--zap-devel`, … | | JSON, info | Logging; see `--help`. |

Other environment variables the manager reads:

| Variable | |
|----------|---|
| `AWS_REGION` | Region for `type: s3` buckets that don't set `spec.objectStorage.region`; `us-east-1` when unset. |
| `CLUSTER_DOMAIN` | The cluster DNS domain when it can't be detected; `spec.clusterDomain` overrides it per instance. |

The cloud flags are explained in the [object storage](object-storage/README.md)
pages for [AWS](object-storage/aws.md), [Google Cloud](object-storage/gcp.md)
and [Azure](object-storage/azure.md).

### Watched namespaces

By default the operator reconciles every namespace. To restrict it:

```yaml
# values.yaml
manager:
  args:
  - --watch-namespaces=git,ci
```

The `cert-manager` namespace is always added to a restricted list, since the
operator reads cert-manager's pods from there. The operator's RBAC stays
cluster-wide either way: it applies CRDs, and `rbac.namespaced` in the chart
fails the install.

### Mirrored and air-gapped registries

A cluster that can only pull from an internal registry can point the
operator at it. The operator then pulls every image it deploys by default
from that registry instead of the upstream one, keeping the repository path
and tag:

```yaml
# values.yaml
manager:
  imageRegistry: registry.internal/mirror
```

(or `--image-registry=registry.internal/mirror` in the bundle's Deployment).
With that set, the images to mirror are:

| Upstream | Pulled as | Runs |
|----------|-----------|------|
| `ghcr.io/hyperspike/anvil:<operator version>` (and `-forgejo`) | `registry.internal/mirror/hyperspike/anvil:…` | in every forge pod |
| `gitea/gitea:1.27.3` | `registry.internal/mirror/gitea/gitea:1.27.3` | forges without `spec.image`; also `-rootless` with `spec.rootless` |
| `gitea/runner:6.1.0`, `gitea/runner:6.1.0-dind-rootless` | `registry.internal/mirror/gitea/runner:…` | Gitea runners |
| `docker:29.10.1-dind` | `registry.internal/mirror/library/docker:29.10.1-dind` | Docker-in-Docker for runners |
| `data.forgejo.org/forgejo/runner:13.3.0` | `registry.internal/mirror/forgejo/runner:13.3.0` | Forgejo ephemeral runners |
| `ghcr.io/cloudnative-pg/postgresql:17` | `registry.internal/mirror/cloudnative-pg/postgresql:17` | `postgres.provider: cnpg` |
| `quay.io/prometheuscommunity/postgres-exporter:v0.15.0` | `registry.internal/mirror/prometheuscommunity/postgres-exporter:v0.15.0` | Zalando Postgres with `spec.prometheus` |
| `woodpeckerci/woodpecker-server:v3.21.0`, `woodpeckerci/woodpecker-agent:v3.21.0` | `registry.internal/mirror/woodpeckerci/…` | Woodpecker without `spec.image` |

Images without a registry are on Docker Hub, and its official images
(`docker`) sit under `library/` on the mirror, as most mirroring tools copy
them. The versions are the ones the operator release was tested with; the
table is for this release, so check it again when upgrading the operator.

Images you set in a spec (`spec.image` on a `Forge` or Woodpecker) are used
as given, so point those at the mirror yourself. Older `Forge`s have
`spec.image` stored as `gitea/gitea:1.27.3`, which the CRD used to fill in;
it isn't rewritten, so set it to the mirrored image.

Setting or changing the flag changes the pod templates, so forge, runner and
Woodpecker pods roll, and CloudNativePG clusters and Zalando clusters with
the exporter sidecar roll onto the mirrored image. `kubectl get forge -o
wide` shows the image each forge runs (`status.image`). The manager refuses
to start if the flag isn't a registry host with an optional port and a
lowercase path; a tag or digest there would break every image built on it. The
operator's own image comes from the chart's `manager.image.repository`. Forges pull with their
[`spec.imagePullSecrets`](gitea/pods.md#private-registries); runner and
Woodpecker pods have no pull secrets, so their images must be pullable by
the node (anonymously, or with credentials configured in the container
runtime). The Postgres operators (Zalando, CloudNativePG) and the other
backing operators pull their own images; mirror them through their own
settings.

## Verifying images

Release images are signed with cosign, keylessly, from the release workflow:

```sh
cosign verify ghcr.io/hyperspike/forge-operator:$LATEST \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/hyperspike/forge-operator/.github/workflows/image.yaml@refs/tags/$LATEST
```

## Upgrading the operator

```sh
helm upgrade forge-operator oci://ghcr.io/hyperspike/charts/forge-operator \
  --namespace forge-operator-system --version <version>
```

or apply the new release's `install.yaml`. The new manager applies its CRDs
as it starts. Each release pins the [anvil](architecture.md#anvil) sidecar
to its own version, so upgrading the operator rolls every forge pod once
onto the new sidecar. See [Upgrading](gitea/upgrading.md) for upgrading the
forges themselves.

The project was renamed from gitea-operator after v0.2.0. Moving an
install from gitea-operator to forge-operator takes more than `helm upgrade`:
see [Upgrading from gitea-operator](gitea/upgrading.md#upgrading-from-gitea-operator).

## Uninstalling

```sh
helm uninstall forge-operator -n forge-operator-system
# or
kubectl delete -f https://github.com/hyperspike/forge-operator/releases/download/$LATEST/install.yaml
```

Instances keep running without the operator, but nothing reconciles them,
and deleting a `Forge`, `User`, `Org` or `Repo` hangs on its finalizer until
the operator is back. To remove everything, delete your resources first
while the operator still runs, then the operator, then the CRDs:

```sh
kubectl delete repoes,migraterepoes,runners,oauthapps,orgs,users,auths,backups --all -A
kubectl delete forge --all -A
helm uninstall forge-operator -n forge-operator-system
kubectl get crd -o name | grep '\.hyperspike\.io$' | xargs kubectl delete
```

Deleting a `Backup` deletes its files, so leave `backups` out of the first
command to keep them. Backup buckets themselves are never deleted by the
operator.
