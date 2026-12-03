# gitea-operator

A Kubernetes operator that deploys and manages [Gitea](https://github.com/go-gitea/gitea)
and [Forgejo](https://forgejo.org), along with the users, organizations, teams,
repositories, runners and login sources inside them.

## Features

- **Forge deployment**: a Gitea or Forgejo `StatefulSet` with its Service,
  Ingress, config and admin credentials. Config changes roll the pod.
- **Gateway API**: an `HTTPRoute`, and optionally a `TCPRoute` for SSH, as an
  alternative to the Ingress.
- **Database**: Postgres through the [Zalando Postgres Operator](https://github.com/zalando/postgres-operator)
  (default) or [CloudNativePG](https://github.com/cloudnative-pg/cloudnative-pg).
- **Cache**: optional [Valkey](https://github.com/hyperspike/valkey-operator).
- **TLS**: certificates from a [cert-manager](https://cert-manager.io) `Issuer` or `ClusterIssuer`.
- **Object storage**: MinIO, S3, GCS or Azure Blob Storage (Gitea only). Cloud
  buckets block public access, keep object versions for 30 days and are
  encrypted with a customer-managed key. Gitea reaches them with a
  weekly-rotated key, or on EKS through IRSA or EKS Pod Identity
  (`credentials: irsa` / `podIdentity`; Pod Identity needs the manager's
  `--eks-cluster-name` or `EKS_CLUSTER_NAME`). The
  [object storage docs](docs/object-storage/README.md) list the cloud
  permissions the operator needs on [AWS](docs/object-storage/aws.md),
  [Google Cloud](docs/object-storage/gcp.md) and [Azure](docs/object-storage/azure.md).
- **SSH**: in-cluster on the main Service, or exposed on its own LoadBalancer.
- **Mail**: outgoing SMTP for notifications, password resets and registration.
- **Search**: issue search in the database, bleve, Meilisearch or
  Elasticsearch, and optional code search with bleve or Elasticsearch.
- **Custom config**: any `app.ini` setting the operator doesn't manage, with
  values from Secrets for credentials.
- **Rootless**: runs Gitea and runners to meet the `restricted` Pod Security Standard.
- **NetworkPolicies**: opt-in ingress policies for Gitea, Postgres and Valkey.
- **Monitoring**: Prometheus `ServiceMonitor`s.
- **Storage**: configurable volume sizes, with PVC expansion.
- **Backups**: scheduled and on-demand `Backup`s of the database, data
  directory, repositories and object storage, to a separate S3, GCS or Azure bucket
  that Gitea can write but not delete from, and that outlives the instance.
  New instances can be restored from them.
- **OpenShift**: detected automatically, with configurable ingress classes
  (`openshift-default` for Routes). Not yet verified on a real OpenShift cluster.
- **In-forge resources**: `User`, `Org` (teams, unit permissions, group sync),
  `Repo` (push mirrors, archiving, webhooks, branch protection,
  collaborators, deploy keys, topics, labels), `MigrateRepo`, `Runner`
  (Actions runners with labels and config) and `Auth` (OpenID Connect login
  sources). Actions secrets and variables sync from Kubernetes to repos, orgs
  and users, and user access tokens are written to Secrets.

## Custom resources

All resources are in the `hyperspike.io/v1` API group and are namespaced.

| Kind          | Manages                                                                 |
|---------------|-------------------------------------------------------------------------|
| `Gitea`       | A Gitea or Forgejo instance and its database, cache, ingress and TLS     |
| `User`        | A user account, its admin flag, password, SSH keys and access tokens     |
| `Org`         | An organization and its teams, members, webhooks and Actions settings    |
| `Repo`        | A repository owned by a `User` or `Org`, and its settings (see below)    |
| `MigrateRepo` | A repository migrated (or mirrored) from GitHub, GitLab, Gogs, Gitea or git |
| `Runner`      | Actions runners registered to an instance or an org                     |
| `Auth`        | An OpenID Connect login source, with group-to-team mapping               |
| `Backup`      | One backup of an instance, written to its backup bucket                  |

Samples for each live in [`config/samples`](config/samples). Run
`kubectl explain gitea.spec` (or any other kind) against a cluster with the
CRDs installed for the full field reference.

### A minimal instance

```yaml
apiVersion: hyperspike.io/v1
kind: Gitea
metadata:
  name: gitea
spec:
  postgres:
    provider: cnpg   # or zalando (default)
  valkey: true
  tls: true
  certIssuer: letsencrypt-prod
  ingress:
    host: git.example.com
```

### Through the Gateway API

With `spec.gateway` instead of `spec.ingress`, the operator attaches an
`HTTPRoute` (and, with `ssh.enabled`, a `TCPRoute`) to Gateways you already
run. TLS terminates on the Gateway's listener. Its certificate is yours to
provide, or set `certificate` to have cert-manager issue one into the Secret
`<name>-gateway-tls`. Reference that Secret from the listener's
`certificateRefs`; for Gateways in other namespaces the operator adds a
`ReferenceGrant`. With `spec.tls`, Gitea serves HTTPS in-cluster, and the
operator adds a `BackendTLSPolicy` (Gateway API v1.4+) so the Gateway
verifies Gitea's certificate against its issuer's CA, which it copies into
the ConfigMap `<name>-gateway-ca`. That issuer must put a `ca.crt` in the
Secret, as CA issuers do. The `GatewayReady` condition reports whether the
certificate is issued and the Gateways accepted the routes and policy. The operator runs without the Gateway API CRDs; a Gitea that sets
`spec.gateway` then reports `GatewayAPIMissing`. TCPRoute is in the standard
channel from Gateway API v1.5; older releases need the experimental channel.

```yaml
spec:
  gateway:
    host: git.example.com
    parentRefs:
      - name: shared-gateway
        namespace: gateway-system
        sectionName: https     # optional: the HTTPS listener
    certificate:             # optional: issue the listener's certificate
      issuer: letsencrypt-prod # defaults to spec.certIssuer
    ssh:
      enabled: true
      sectionName: ssh         # the Gateway's TCP listener
      port: 22                 # its port, advertised in clone URLs
```

Setting `spec.image` to a Forgejo image (e.g. `codeberg.org/forgejo/forgejo:17.0.2`)
deploys Forgejo instead; see [`gitea.yaml`](gitea.yaml).

The operator supports Gitea 1.20 and Forgejo 11 and later. Older releases'
databases lack columns anvil uses, so creating the admin can fail; a Gitea
running one has a `ForgeVersionSupported` condition of `False` and a
warning event.

### Users, orgs and repos

```yaml
apiVersion: hyperspike.io/v1
kind: User
metadata:
  name: alice
spec:
  email: alice@example.com
  password:
    name: user-passwords
    key: alice
  instance:
    name: gitea
---
apiVersion: hyperspike.io/v1
kind: Org
metadata:
  name: platform
spec:
  instance:
    name: gitea
  teams:
  - name: Developers
    permission: write
    members:
    - alice
---
apiVersion: hyperspike.io/v1
kind: Repo
metadata:
  name: infra
spec:
  private: true
  auto_init: true
  org:
    name: platform
```

### Repository settings, Actions and tokens

A `Repo` can declare its topics, collaborators, branch protection rules,
deploy keys, webhooks, labels and Actions secrets and variables. `Org`
takes webhooks and Actions settings, and `User` Actions settings and access
tokens.

```yaml
apiVersion: hyperspike.io/v1
kind: Repo
metadata:
  name: infra
spec:
  org:
    name: platform
  topics: [infra, terraform]
  collaborators:
  - user: alice
    permission: write          # read | write | admin
  branchProtections:
  - rule: main
    requiredApprovals: 1
    enableStatusCheck: true
    statusCheckContexts: [ci/build]
  deployKeys:
  - title: argocd
    publicKeySecretRef: {name: argocd-deploy-key, key: ssh-publickey}
  webhooks:
  - url: https://ci.example.com/hook
    events: [push, pull_request]
    secretRef: {name: hook, key: secret}
  labels:
  - name: bug
    color: "#ee0701"
  actions:
    secrets:
    - name: REGISTRY_TOKEN
      secretKeyRef: {name: registry, key: token}
    variables:
    - name: REGISTRY
      value: ghcr.io/hyperspike
---
apiVersion: hyperspike.io/v1
kind: User
metadata:
  name: ci-bot
spec:
  email: ci-bot@example.com
  instance:
    name: gitea
  tokens:
  - name: ci
    scopes: [write:repository, read:package]
    # secretName defaults to <user>-<token>-token
```

- Topics and collaborators are authoritative while their lists are
  non-empty: collaborators added by hand are removed. Emptying a list
  removes only what the operator added.
- Branch protections, deploy keys, webhooks, labels and Actions secrets and
  variables are matched by rule, title, url and name. The operator removes
  the ones it created when the spec drops them, and leaves others alone, so a
  CI system's own webhooks survive.
- Actions secrets and webhook secrets are written again when their Secret
  changes; Secrets referenced from a spec are watched.
- A token is written once, to a Secret the `User` owns. Deleting the Secret,
  or changing the token's scopes, replaces the token and revokes the old one.
  Dropping a token, or deleting the `User`, revokes it. The forge creates
  tokens only for a user signing in with its password, so a `User` with a
  `sourceId` can't have tokens.
- Tokens are created by signing in with the password from `spec.password`,
  so they fail if the password was changed in the forge.
- The Actions secrets and variables API needs Gitea 1.22 or later; every
  supported Forgejo has it.

### Forge settings

`spec.config` sets any `app.ini` setting the operator doesn't manage, and
`spec.configFrom` sets values from Secrets. Keys are passed to the forge
unchanged, so use the ones your Gitea or Forgejo version reads; `DEFAULT` is
the root section. Settings the operator owns (the database, storage, server
address and ports, generated secrets, cache, session and queue backends, and
the indexer) are rejected when the `Gitea` is applied. Changes roll the pod,
as do changes to the referenced Secrets. A `configFrom` reference marked
`optional` is skipped while its Secret or key is missing; otherwise the pod
keeps its current settings and the `Gitea` reports `ConfigReady` False until
the reference resolves.

```yaml
spec:
  config:
  - section: DEFAULT
    settings:
      APP_NAME: Example Forge
  - section: service
    settings:
      DISABLE_REGISTRATION: "true"
      REQUIRE_SIGNIN_VIEW: "true"
  - section: repository
    settings:
      DEFAULT_PRIVATE: private
  configFrom:
  - section: mailer
    key: PASSWD
    secretKeyRef: { name: smtp, key: password }
  indexer:
    issues: bleve          # db (default), bleve, meilisearch or elasticsearch
    code: elasticsearch    # off (default), bleve or elasticsearch
    url: { name: search, key: url }   # Meilisearch or Elasticsearch; may carry credentials
```

bleve keeps its indexes on the data volume. Indexes aren't backed up; the
forge rebuilds them.

### Backups

Set `spec.backup` on a `Gitea` with S3, GCS or Azure object storage:

```yaml
spec:
  objectStorage:
    type: s3
    region: us-east-2
  backup:
    schedule: "0 3 * * *"   # UTC, or prefix CRON_TZ=<zone>
    keep: 7                  # scheduled backups to keep
```

The operator creates a backup bucket, `gitea-operator-backup-<name>-<namespace>-<uid>`,
hardened like the instance's, and lets Gitea's identity list, read and write
it but not delete from it. On schedule it creates a `Backup`, which anvil
writes from inside the forge pod:

| File                    | Holds                                                          |
|-------------------------|----------------------------------------------------------------|
| `database.sql.gz`       | every table, as `gitea dump` writes them                       |
| `data.tar.gz`           | the data directory: `app.ini` (with `SECRET_KEY`), SSH host keys, JWT keys, `custom/` |
| `repos.tar.gz`          | the repositories and wikis                                     |
| `storage/<name>.tar.gz` | LFS, attachments, packages, avatars, Actions logs and artifacts |
| `manifest.json`         | sizes and SHA-256s of the above; written last                  |

That is what `gitea dump` and `forgejo dump` hold, plus the avatars and
Actions data the dump commands skip when they're in object storage. Logs,
indexers, sessions, queues and repository archives are left out; the forge
rebuilds them. For a backup now:

```yaml
apiVersion: hyperspike.io/v1
kind: Backup
metadata:
  name: before-upgrade
spec:
  instance:
    name: gitea
```

Deleting a `Backup` deletes its files (the bucket keeps their versions for 30
days). The operator deletes scheduled `Backup`s past `keep`; ones you create
are yours to delete. Deleting the `Gitea` keeps the backup bucket and its
`Backup`s.

### Restoring

Restore into a new `Gitea`, of the same forge at the backup's version or
newer, by naming a completed `Backup`:

```yaml
apiVersion: hyperspike.io/v1
kind: Gitea
metadata:
  name: gitea-restored
spec:
  objectStorage:
    type: s3
    region: us-east-2
  restore:
    backup: before-upgrade
```

If the `Backup` is gone (say, in a new cluster), give its files' location
instead, as its `status.destination` was:

```yaml
  restore:
    source:
      type: s3
      region: us-east-2
      bucket: gitea-operator-backup-gitea-default-0b9c4c6e8f6e
      path: before-upgrade/
```

The operator gives the new instance read access to the backup bucket and runs
anvil's `restore` init container before the forge first starts. It restores
the data directory, the repositories and the object stores, then the database
in one transaction, checking each file against the manifest. The new
instance keeps its own `app.ini` but takes the backup's `SECRET_KEY`,
`INTERNAL_TOKEN` and JWT secrets, which what it restores is encrypted and
signed with. The forge then migrates the database as usual. Once the pod is up
the Gitea reports `Restored`, and the read access and the init container are
removed. `restore` can only be set when a `Gitea` is created, and anvil
refuses to restore into a database that already has tables.

## How it works

The operator (this module, `cmd/` and `internal/`) runs the forge and drives
users, orgs, repos and runners through the forge's API.

Each forge pod also runs **[anvil](anvil/)**, a sidecar built from this
repository and released alongside the operator. anvil works against the
forge's database directly for what the API doesn't cover: the admin password,
`Auth` login sources, `Backup`s and restores. When a login source's provider settings change, anvil
restarts the forge so it reloads them. anvil is built once per forge
(`ghcr.io/hyperspike/anvil:<tag>` for Gitea, `:<tag>-forgejo` for Forgejo), and
the operator picks the variant matching `spec.image`.

## Installing

Install the operator with Helm:

```sh
helm install gitea-operator oci://ghcr.io/hyperspike/charts/gitea-operator \
  --namespace gitea-operator-system --create-namespace
```

or from a release's bundle:

```sh
LATEST=$(curl -s https://api.github.com/repos/hyperspike/gitea-operator/releases/latest | jq -cr .tag_name)
kubectl apply -f https://github.com/hyperspike/gitea-operator/releases/download/$LATEST/install.yaml
```

Neither contains the CustomResourceDefinitions: the operator applies its own
when it starts, as Cilium does, so they always match the running version, and
uninstalling the operator leaves them, and your Gitea instances, in place. A
release never replaces CRDs that a newer release applied. The manager can
create CRDs, and read and change only its own; it can't delete any. Wait for
the operator to be ready before creating resources:

```sh
kubectl -n gitea-operator-system rollout status deployment -l control-plane=controller-manager
```

To move from `install.yaml` to the chart, delete the bundle first, since
Helm won't adopt the objects it created. Delete the latest release's bundle,
which names the same objects but has no CRDs, so your Gitea instances stay.
Don't delete the older bundle you installed: it contains the CRDs, and
deleting them deletes every Gitea, User, Org and Repo with them.

```sh
kubectl delete -f https://github.com/hyperspike/gitea-operator/releases/download/$LATEST/install.yaml
```

The chart's [values](dist/chart/values.yaml) cover replicas, resources,
scheduling, metrics (`certManager.enabled` serves them with a cert-manager
certificate, `prometheus.enabled` adds a ServiceMonitor) and the manager's
arguments, such as `--watch-namespaces`.

The operator expects the backing operators you use to already be installed:
a Postgres operator (Zalando or CloudNativePG), and optionally cert-manager,
the Valkey operator and the Prometheus operator. [`hack/quickstart.sh`](hack/quickstart.sh)
installs them.

### Watched namespaces

By default the operator reconciles resources in every namespace. To restrict it
to a set of namespaces, pass `--watch-namespaces` (or set the `WATCH_NAMESPACE`
environment variable) to a comma-separated list:

```yaml
args:
  - --watch-namespaces=git,default
```

When the watch is restricted, the `cert-manager` namespace is always included,
since the operator reads cert-manager's pods from there. The flag takes
precedence over the environment variable.

### Operator metrics

The manager serves its metrics over HTTPS on port 8443 of the
`gitea-operator-controller-manager-metrics-service` Service. Only callers
that the API server lets `get` the `/metrics` URL can read them: bind the
`gitea-operator-metrics-reader` ClusterRole to your Prometheus's ServiceAccount.
The `[NETWORK-POLICY]` section of
[`config/default/kustomization.yaml`](config/default/kustomization.yaml)
adds a NetworkPolicy that lets only namespaces labelled `metrics=enabled`
reach the manager. It's off by default; before enabling it, label the
namespace Prometheus runs in, or its scrapes stop:

```sh
kubectl label namespace monitoring metrics=enabled
```

By default the endpoint uses a self-signed certificate. To use one from
cert-manager instead, pass `--metrics-cert-path` with a directory holding
`tls.crt` and `tls.key` (for example a mounted Certificate Secret). The
`[CERTMANAGER]` and `[PROMETHEUS]` sections of
[`config/default/kustomization.yaml`](config/default/kustomization.yaml) set
this up, along with a ServiceMonitor that verifies the certificate.

### Verifying images

Release images are signed with cosign:

```sh
LATEST=$(curl -s https://api.github.com/repos/hyperspike/gitea-operator/releases/latest | jq -cr .tag_name)
cosign verify ghcr.io/hyperspike/gitea-operator:$LATEST \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/hyperspike/gitea-operator/.github/workflows/image.yaml@refs/tags/$LATEST
```

## Development

### Prerequisites

- Go 1.27+
- Docker
- kubectl
- minikube (for the local cluster), or any Kubernetes cluster

Run `make help` for every target.

### Build and test

```sh
make            # generate, vet and build the manager binary
make test       # unit and envtest suites
make lint       # golangci-lint
make scan-gosec # gosec
make test-e2e   # end-to-end tests against a cluster
```

After changing anything in `api/v1` or a `+kubebuilder` marker, run
`make manifests generate` and commit the regenerated CRDs, RBAC and deepcopy code.

anvil is its own set of Go modules; run its targets from [`anvil/`](anvil/).

### Local cluster

```sh
make minikube              # minikube with Cilium, a registry and the backing operators
make registry-proxy        # in another shell: expose the in-cluster registry on :5000

TAG=latest
make docker-build IMG=localhost:5000/controller:$TAG
docker push localhost:5000/controller:$TAG
make build-installer IMG=localhost:5000/controller:$TAG
kubectl apply -f dist/install.yaml
kubectl -n gitea-operator-system rollout status deployment/gitea-operator-controller-manager

kubectl apply -f config/samples/v1_gitea.yaml
make tunnel                # in another shell: reach the ingress
```

`TLS=1`, `VALKEY=1`, `PROMETHEUS=1` and `CNPG=1` on `make minikube` install
cert-manager, the Valkey operator, the Prometheus operator and CloudNativePG.
`make minikube-destroy` tears the cluster down. `make aws` / `make gcp` (with
`quickstart-aws` / `quickstart-gcp`) stand up EKS or GKE clusters with OpenTofu.

### Deploying from source

```sh
make docker-build docker-push IMG=<registry>/gitea-operator:<tag>
make deploy IMG=<registry>/gitea-operator:<tag>
# or: make helm-deploy IMG=<registry>/gitea-operator:<tag>
```

`make undeploy` (or `make helm-uninstall`) removes it again; the CRDs stay.
`make install` and `make uninstall` apply and delete just the CRDs.

The Helm chart in `dist/chart` is generated from `config/helm` by
Kubebuilder's Helm plugin: run `make helm-chart` after changing `config/` or
RBAC markers, and `make helm-lint` to check it.

## License

Copyright 2024 Dan Molik.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
