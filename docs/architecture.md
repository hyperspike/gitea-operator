# How it works

## Components

![The operator in forge-operator-system drives the forge pod, its database and cache in your namespace, and the cloud buckets](img/architecture.png)

The **manager** is a [controller-runtime](https://github.com/kubernetes-sigs/controller-runtime)
operator. It has one controller per kind:

- The **Gitea** controller builds the instance: its database and cache
  through their operators, its configuration, the StatefulSet, Services,
  Ingress or Gateway API routes, certificates, NetworkPolicies,
  ServiceMonitors, object storage buckets and cloud identities, and backup
  schedules.
- The **User**, **Org**, **Repo**, **MigrateRepo**, **Runner** and **OAuthApp**
  controllers work through the forge's HTTP API, as the instance's site
  administrator, with the token the Gitea controller keeps in the
  `<name>-admin` Secret.
- The **Woodpecker** controller deploys a Woodpecker CI server for a
  Gitea: an OAuth2 application in the forge, a database and role on the
  Gitea's CloudNativePG cluster, and the server's Deployment, Service and
  Ingress. The **WoodpeckerAgent** controller runs its agents, or agents
  for a server elsewhere.
- The **Backup** controller picks a `Backup`'s destination and deletes the
  files of deleted ones.

### anvil

Each forge pod also runs **anvil**, a sidecar built from this repository
([`anvil/`](../anvil)) and released with the operator. It works on the
forge's database directly, for what the forge's API can't do:

- sets the site administrator's password;
- creates and updates `Auth` login sources, and restarts the forge when a
  source's provider settings change, since the forge only reads them at
  startup;
- writes `Backup`s, and restores a new instance from one in an init
  container before the forge first starts.

anvil is built once per forge, since Forgejo's database has diverged from
Gitea's: `ghcr.io/hyperspike/anvil:<version>` for Gitea and
`:<version>-forgejo` for Forgejo. The operator picks the one matching
`spec.image`, at its own release version.

## How the kinds fit together

![User, Org, Auth and Backup name a Gitea; Repo and MigrateRepo name a User or Org; Runner names an Org](img/resources.png)

## What a Gitea creates

For a `Forge` named `<name>`, in its namespace:

| Object | Name | When |
|--------|------|------|
| StatefulSet (one replica) | `<name>` | always |
| PersistentVolumeClaim | `data-<name>-0` | always; kept when the `Forge` is deleted, unless `storage.whenDeleted: Delete` |
| Service, HTTP (80, or 443 with TLS) and SSH (22) | `<name>` | always |
| ServiceAccount | `<name>` | always |
| Secret: admin username, password, API token and user ID | `<name>-admin` | always |
| Secret: generated `app.ini` settings | `<name>-inline-config` | always |
| Postgres cluster (`postgresql`) | `<name>-<name>` | `postgres.provider: zalando` |
| Postgres cluster (`Cluster`) | `<name>-db` | `postgres.provider: cnpg` |
| Valkey | `<name>-valkey` | `valkey: true` |
| Ingress, serving TLS from the Secret `<name>-ingress-tls` | `<name>` | unless `gateway` is set |
| Certificate for the Ingress | `<name>-ingress-tls` | `ingress.certificate` |
| HTTPRoute | `<name>` | `gateway` |
| TCPRoute | `<name>-ssh` | `gateway.ssh.enabled` |
| BackendTLSPolicy, and ConfigMap with the issuer's CA | `<name>`, `<name>-gateway-ca` | `gateway` and `tls: true` |
| Certificate and its Secret | `<name>`, `<name>-tls` | `tls: true` |
| Certificate and Secret for the Gateway listener, and ReferenceGrant | `<name>-gateway-tls` | `gateway.certificate` |
| LoadBalancer Service for SSH | `<name>-ssh` | `externalSSH: true` |
| Secret: object storage credentials | `<name>-object` | `objectStorage` with `credentials: accessKey` |
| Bucket, encryption key, cloud identity | see [object storage](object-storage/README.md) | `objectStorage` |
| Backup bucket and `Backup`s | `forge-operator-backup-<name>-<namespace>-<uid>` | `backup` |
| ServiceMonitors and metrics Services, and the Secret with the `/metrics` token | `<name>`, `<name>-db`, `<name>-metrics`, `<name>-db-metrics`, `<name>-metrics-token` | `prometheus: true` |
| NetworkPolicies | `<name>`, … | `networkPolicy.enabled` |

Everything in the cluster is owned by the `Forge`, so Kubernetes deletes it
with the instance, except the data volume claim unless
`spec.storage.whenDeleted` is `Delete`. Cloud buckets, keys and
identities are deleted by the operator through a finalizer; backup buckets
are kept.

A `Runner` creates a StatefulSet and ServiceAccount named after it, a
ConfigMap `<runner>-config` with gitea-runner's configuration, and, on an
instance the operator manages, a registration-token Secret named after it
and, with TLS, a ConfigMap `<runner>-ca` with the instance's CA. A `User` creates `<user>-password` when the
password Secret it names doesn't exist, and a Secret per access token. A
`Woodpecker`'s objects are listed in [its guide](resources/woodpecker.md#what-the-operator-creates).

## Reconciling

- **Declarative, but not exclusive.** Controllers make what a spec lists
  exist and match. For lists inside the forge (teams, SSH keys, webhooks,
  branch protections, labels, Actions secrets, deploy keys) they record what they
  created in `status` and remove only those when the spec drops them, so
  things people or other tools add by hand survive. Topics and
  collaborators on a `Repo` are the exception: while their lists are
  non-empty they are exact. Each guide says which rule applies.
- **Config changes roll the pod.** The Gitea pod template carries a hash of
  its configuration and of the Secrets it reads values from, so a change to
  either rolls the StatefulSet. Credentials the operator only passes through
  (SMTP passwords, `configFrom` values, the search URL) are watched, so
  editing the Secret applies without touching the `Forge`.
- **Watches, not polling.** Controllers watch what they wait on: a `Repo`
  waiting for its `Org`, an `Org` waiting for its `Forge`, Secrets a spec
  references. The one thing polled is the forge's API answering after a
  start.
- **Deleting deletes.** `User`, `Org`, `Repo`, `MigrateRepo` and `OAuthApp`
  carry a finalizer that deletes the account, org, repository or application
  in the forge. If the forge refuses (a user who still owns repositories,
  say), the finalizer stays and a Warning event says why. If the `Forge` itself is gone, the
  finalizer is released without calling the forge.

## Status

Every kind reports a `Ready` condition, shown in `kubectl get`, and further
conditions for its parts; `kubectl get -o wide` adds the reason. The Gitea
controller builds an instance's status in memory and writes it once per
reconcile, and events are emitted on transitions, so `kubectl describe`
shows what changed rather than every pass. See
[status conditions](reference/conditions.md) for each condition and reason.

`status.ready` on `Forge` and `status.provisioned` on the other kinds are
deprecated in favour of `Ready`, and will be removed.

## The manager's cache

The manager keeps Secrets and ConfigMaps in its cache without their data,
and reads Secrets, ConfigMaps and Pods from the API server when it needs
them. A cluster with many large Secrets doesn't grow the manager's memory,
and the manager only holds secret values while it uses them.
