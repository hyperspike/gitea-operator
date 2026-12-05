# Troubleshooting

## Where to look

1. **Conditions.** `kubectl get <kind> -o wide` shows `Ready` and its
   reason; `kubectl describe` shows every condition. The
   [conditions reference](reference/conditions.md) explains each reason.
2. **Events.** Controllers emit events on transitions, so they read as a
   history: `kubectl get events --field-selector involvedObject.name=<name>`.
3. **The manager's log.**
   `kubectl -n forge-operator-system logs deploy/forge-operator-controller-manager -c manager`.
   With two replicas, only the leader reconciles; its log is the busy one.
4. **The forge pod.** `kubectl logs <name>-0 -c gitea`, and anvil's with
   `-c anvil`; init containers with `-c migrate` and the others listed by
   `kubectl get pod <name>-0 -o jsonpath='{.spec.initContainers[*].name}'`.

## The Gitea never becomes Ready

Follow `Ready`'s reason:

| Reason | Check |
|--------|-------|
| `PostgresOperatorMissing` | Install the operator for `spec.postgres.provider` (Zalando by default). |
| `DatabaseNotReady` | `kubectl get postgresql,cluster.postgresql.cnpg.io`, and the Postgres operator's log. Pending pods usually mean no default StorageClass. |
| `CacheNotReady` | `kubectl get valkey`, and the Valkey operator. |
| `ConfigInvalid` | `ConfigReady`'s message names the missing Secret or key. |
| `InstanceNotReady` | `kubectl describe pod <name>-0`: image pulls, scheduling, a failing init container. |
| `APIUnavailable` | The forge's log. With `spec.tls`, check the Certificate `<name>` is `Ready`. |

## Common problems

**Pod stuck in `Init` after changing `spec.image`.** The `migrate` init
container runs the forge's database migrations. Its log says why it fails.
To go back, set the old image; if the migration had partly run, restore the
backup you took before the upgrade (the `<name>-pre-upgrade-<version>`
Backup when `spec.backup` is set).

**`spec.image` changed but the pod didn't roll.** `ImageApplied` is False:
its reason says whether the change is a downgrade, an upgrade the forge
can't migrate, or waiting for its pre-upgrade backup. See
[Upgrading](gitea/upgrading.md#how-a-change-of-image-is-guarded).

**`ForgeVersionSupported` is False.** The image's release is older than
Gitea 1.20 or Forgejo 11, whose databases anvil can't drive.

**`spec.config` is rejected when applied.** The message names the key and
the field that owns it; see [keys the operator owns](gitea/configuration.md#keys-the-operator-owns).

**The admin password changed back.** anvil keeps the site administrator's
password matching `<name>-admin` and logs a warning when it resets it.
Change the Secret, not the web UI; the new password applies within a minute
or two, as the kubelet refreshes the mounted Secret.

**The pod's `configure-gitea` init container fails with "has the admin
account's name but isn't the admin account" or "another user has taken".**
The admin account `gitea` was renamed in the web UI and someone else took
its name. anvil won't make that user the admin. Rename or delete the other
user, and the next start renames the admin back.

**Collaborators or topics disappear.** On a `Repo`, `collaborators` and
`topics` are exact while their lists are non-empty: ones added in the web UI
are removed.

**A `User`, `Org` or `Repo` won't delete.** Its finalizer deletes it in the
forge first, and the forge refused; a Warning event says why (a user who
owns repositories, an org that still has some). Resolve it in the forge, or
delete the dependent `Repo`s first. If the operator isn't running,
finalizers can't run either.

**Team members missing: `MemberNotFound`.** The user doesn't exist in the
forge yet. `User`s are applied as they're created; SSO users appear after
their first sign-in.

**`Auth` changes don't take effect.** Check `RestartPending`: the forge
restarts to load new provider settings. If the `Auth` has no status at all,
it's in a different namespace from the `Forge`, or `spec.instance.name`
doesn't match; anvil only takes `Auth`s for its own instance and namespace.

**Ingress returns 502 with `spec.tls`.** Gitea serves HTTPS; the ingress
must talk HTTPS to it. ingress-nginx is configured automatically; other
controllers need their annotation in `spec.ingress.annotations`.

**Ingress serves the controller's default certificate.** Nothing has
written the Secret `<name>-ingress-tls`. Set `spec.ingress.certificate`, or
provide the Secret yourself. With `certificate` set, check the Certificate
`<name>-ingress-tls` with `kubectl describe certificate`.

**`GatewayAPIMissing`.** Install the Gateway API CRDs; for `ssh`, the
TCPRoute CRD too (experimental channel before v1.5).

**NetworkPolicies block the ingress.** Set `spec.networkPolicy.ingressFrom`
for any ingress class other than `nginx` or `openshift-default`, and for
Gateways.

**Volume didn't grow.** Look for `StorageNotExpandable` or
`StorageShrinkUnsupported` events on the `Forge`.

**Runner pods fail to start.** They need privileges; check the namespace's
Pod Security level. `userNamespaces` needs node support (Kubernetes 1.33+,
Linux 6.3+, containerd 2.0+).

**`MigrateRepo` fails on an in-cluster or private URL.** Set
`[migrations] ALLOW_LOCALNETWORKS` (and, on Forgejo, `ALLOW_UNENCRYPTED`
for `http://`) through `spec.config`.

**Object storage or backups failing.** The operator's cloud identity is
missing a permission, or the cloud flags are unset. Compare with the
[object storage](object-storage/README.md) page for your cloud; the
`Forge`'s events carry the cloud's error.

## Reporting a bug

Open an [issue](https://github.com/hyperspike/forge-operator/issues) with the
operator version, the forge image, the resource's YAML (without Secrets),
its `kubectl describe` output, and the manager's log around the failure.
