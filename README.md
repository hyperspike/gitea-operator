<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/logo-dark.svg">
    <img src="docs/img/logo.svg" alt="forge-operator logo: an anvil and a lightning bolt in a purple heptagon" width="160">
  </picture>
</p>

# forge-operator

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
  (Actions runners with labels and config), `Auth` (OpenID Connect login
  sources) and `OAuthApp` (OAuth2 applications that sign other tools in
  through the forge). Actions secrets and variables sync from Kubernetes to repos, orgs
  and users, and user access tokens are written to Secrets.

## Custom resources

All resources are in the `hyperspike.io/v1` API group and are namespaced.

| Kind          | Manages                                                                 |
|---------------|-------------------------------------------------------------------------|
| `Forge`       | A Gitea or Forgejo instance and its database, cache, ingress and TLS     |
| `User`        | A user account, its admin flag, password, SSH keys and access tokens     |
| `Org`         | An organization and its teams, members, webhooks and Actions settings    |
| `Repo`        | A repository owned by a `User` or `Org`, and its settings (see below)    |
| `MigrateRepo` | A repository migrated (or mirrored) from GitHub, GitLab, Gogs, Gitea or git |
| `Runner`      | Actions runners registered to an instance or an org                     |
| `Auth`        | An OpenID Connect login source, with group-to-team mapping               |
| `OAuthApp`    | An OAuth2 application for another tool, its credentials written to a Secret |
| `Backup`      | One backup of an instance, written to its backup bucket                  |

Samples for each live in [`config/samples`](config/samples). The
[API reference](docs/reference/api.md) lists every field, as does
`kubectl explain forge.spec` (or any other kind) on a cluster.

### A minimal instance

```yaml
apiVersion: hyperspike.io/v1
kind: Forge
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
    certificate: {}  # issue the public certificate from certIssuer
```

Setting `spec.image` to a Forgejo image (e.g. `codeberg.org/forgejo/forgejo:17.0.2`)
deploys [Forgejo](docs/gitea/forgejo.md) instead. The operator supports
Gitea 1.20 and Forgejo 11 and later.

## Installing

```sh
helm install forge-operator oci://ghcr.io/hyperspike/charts/forge-operator \
  --namespace forge-operator-system --create-namespace
```

You also need a Postgres operator (Zalando or CloudNativePG), and optionally
cert-manager, the Valkey operator and the Prometheus operator.
[Installation](docs/installation.md) covers the release bundle, the
manager's flags, upgrades and uninstalling, and
[Getting started](docs/getting-started.md) walks through a first instance.

This project was called gitea-operator up to v0.2.0; see
[Upgrading from gitea-operator](docs/gitea/upgrading.md#upgrading-from-gitea-operator)
to move an existing install.

## Documentation

The [documentation](docs/README.md) has guides for each feature:

- [How it works](docs/architecture.md): the operator, the anvil sidecar and
  what a `Forge` creates
- Running an instance: [exposing it](docs/gitea/exposing.md),
  [database and cache](docs/gitea/database.md),
  [forge settings](docs/gitea/configuration.md),
  [pods](docs/gitea/pods.md), [security](docs/gitea/security.md),
  [object storage](docs/object-storage/README.md),
  [backup and restore](docs/gitea/backup-restore.md),
  [monitoring](docs/gitea/monitoring.md), [upgrading](docs/gitea/upgrading.md)
- Inside the forge: [users and tokens](docs/resources/users.md),
  [orgs and teams](docs/resources/orgs.md),
  [repositories](docs/resources/repos.md),
  [Actions secrets and variables](docs/resources/actions.md),
  [runners](docs/resources/runners.md), [single sign-on](docs/resources/auth.md)
- [API reference](docs/reference/api.md),
  [status conditions](docs/reference/conditions.md),
  [troubleshooting](docs/troubleshooting.md)
- [Development](docs/development.md): building, testing and contributing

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

The project logo (`docs/img/logo*`) is part of this repository and is
covered by the same license.
