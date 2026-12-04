# forge-operator documentation

forge-operator runs [Gitea](https://about.gitea.com) and
[Forgejo](https://forgejo.org) on Kubernetes, and manages the users,
organizations, repositories, runners and login sources inside them as
Kubernetes resources.

![How the kinds refer to each other](img/resources.png)

## Start here

- [Getting started](getting-started.md): a working Gitea on a local cluster,
  with a user, an org and a repository, in about fifteen minutes.
- [Installation](installation.md): installing the operator with Helm or the
  release bundle, its prerequisites, the manager's flags, upgrading and
  uninstalling.
- [How it works](architecture.md): the operator, the anvil sidecar, what a
  `Forge` creates, and how status is reported.

## Running an instance

| Guide | Covers |
|-------|--------|
| [Exposing Gitea](gitea/exposing.md) | Ingress, Gateway API, TLS, SSH, OpenShift Routes |
| [Database and cache](gitea/database.md) | Zalando or CloudNativePG Postgres, Valkey, volume sizes |
| [Forge settings](gitea/configuration.md) | `app.ini` passthrough, settings from Secrets, mail, search indexers |
| [Pods and scheduling](gitea/pods.md) | Resources, node placement, image pull secrets, ServiceAccount annotations |
| [Security](gitea/security.md) | Rootless pods, NetworkPolicies, credentials and their rotation |
| [Object storage](object-storage/README.md) | S3, GCS and Azure buckets, and the cloud permissions the operator needs |
| [Backup and restore](gitea/backup-restore.md) | Scheduled and on-demand backups, restoring into a new instance |
| [Monitoring](gitea/monitoring.md) | ServiceMonitors for Gitea, Postgres and Valkey, and the operator's own metrics |
| [Forgejo](gitea/forgejo.md) | Running Forgejo, and where it differs from Gitea |
| [Upgrading](gitea/upgrading.md) | Upgrading the forge and the operator, and moving from `Gitea` to `Forge` |

## Managing what's inside

| Guide | Kinds |
|-------|-------|
| [Users and access tokens](resources/users.md) | `User` |
| [Organizations and teams](resources/orgs.md) | `Org` |
| [Repositories](resources/repos.md) | `Repo`, `MigrateRepo` |
| [Actions secrets and variables](resources/actions.md) | `Repo`, `Org` and `User` `spec.actions` |
| [Actions runners](resources/runners.md) | `Runner` |
| [Single sign-on](resources/auth.md): Keycloak, authentik, Zitadel, Entra ID, Google, Okta, Auth0, GitLab, GitHub and other OIDC/OAuth2 providers | `Auth` |
| [Woodpecker CI](resources/woodpecker.md) | `Woodpecker`, `WoodpeckerAgent` |
| [OAuth2 applications](resources/oauthapps.md) | `OAuthApp` |
| [External instances](resources/external.md) | `instance.connection` on `User`, `Org`, `Runner` and `OAuthApp` |

## Reference

- [API reference](reference/api.md): every field of every kind, generated
  from `api/v1`.
- [Status conditions](reference/conditions.md): what each condition and
  reason means.
- [Troubleshooting](troubleshooting.md): finding out why something isn't
  ready.
- [Development](development.md): building, testing and running the operator
  from source.

Diagrams are in [`img/`](img), generated as draw.io files and PNGs by
[`hack/diagrams/generate.py`](../hack/diagrams/generate.py) (`make docs-diagrams`).

Examples of every kind are in [`config/samples`](../config/samples).
