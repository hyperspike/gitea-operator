# Upgrading

## Upgrading the forge

Change the image tag:

```yaml
spec:
  image: gitea/gitea:1.27.3
```

Without `spec.image`, a `Forge` runs the Gitea release its operator version
was tested with, so upgrading the operator can upgrade the forge too. Set
`spec.image` to choose when the forge upgrades. Older `Forge`s have
`spec.image` stored already, since the CRD used to default it, and stay on
that release until you change it.

The StatefulSet rolls the pod. Before the new forge starts, its `migrate`
init container runs the forge's own database migrations, so a failed
migration leaves the pod in `Init` with the old data untouched, rather than
a half-started forge. Watch it with:

```sh
kubectl get pod <name>-0 -w
kubectl logs <name>-0 -c migrate
```

Before upgrading:

1. Read the forge's release notes for breaking changes, especially to
   `app.ini` keys you set in `spec.config`.
2. Upgrade one minor version at a time if the release notes ask for it.

Pin a specific tag rather than `latest`: the operator checks the version
in the tag against the oldest it supports (Gitea 1.20, Forgejo 11), and a
tag without a version can't be checked. A `Forge` on an older release has
`ForgeVersionSupported` False with reason `UnsupportedVersion` and a Warning
event; it still reconciles, but anvil may fail to create the administrator.

### How a change of image is guarded

Forges migrate their database when they start and can't migrate it back,
so the operator doesn't roll the pod onto every new `spec.image`, nor onto
a new default image when `spec.image` is unset and the operator is
upgraded or given an `--image-registry`. It
records the image the pod last ran ready, and its release, in
`status.image` and `status.version` (`kubectl get forge -o wide` shows
both), and compares the new image with them. The release is the
tag's when the tag names one (`1.27.3`), and otherwise (`latest`,
`nightly`, `1.27`, an rc) the one the forge's API reports. A tag that
names only some of the version, such as `forgejo:17` or `gitea:1.27`,
picks up the newest release it matches, so it's compared on the parts it
names: `forgejo:17` on a forge running 17.0.2 isn't a downgrade. While the change isn't safe the pod keeps running
`status.image`, and the `ImageApplied` condition is False with one of
these reasons:

| Reason | Why | What to do |
|-|-|-|
| `ImageDowngrade` | The new tag is an older release of the same forge. | Put `spec.image` back, or restore a backup into a new `Forge` at the old version. |
| `UnsupportedUpgrade` | The forge can't migrate this database: Forgejo to Gitea, Gitea after 1.22 to Forgejo, or Gitea to a Forgejo after 10.0 (go through Forgejo 10.0 first). | Pick a supported path. |
| `BackingUp` | The pre-upgrade backup is running. | Wait. |
| `UpgradeBackupFailed` | The pre-upgrade backup failed; the message says why. | Delete the failed `Backup` to take another, or set `spec.upgrade.backup: false`. |

`ImageApplied` is True once the StatefulSet has the new image; the pod
then rolls as described above, and the Forge records the new
`status.image` once it's ready. A released change stays released while
the new pod starts: deleting its pre-upgrade `Backup` or the
`allow-image` annotation then doesn't hold it again, since the new
release may already be migrating the database. Reverting `spec.image` to
`status.image` releases a held change at once.

To run a downgrade or an unsupported change on purpose (for instance
after restoring an older database by hand), annotate the `Forge` with the
image you mean:

```sh
kubectl annotate forge <name> hyperspike.io/allow-image=gitea/gitea:1.26.1
```

The annotation only lets that exact image (`spec.image`, or the default
image when it's unset) through, so one left
behind can't let a later mistake through. The pre-upgrade backup is still
taken.

#### The pre-upgrade backup

With [backups](backup-restore.md) turned on (`spec.backup`), a new
release waits for a `Backup` of the forge as it runs, named
`<name>-pre-upgrade-<version>` (for example `git-pre-upgrade-1.28.0`), to
complete before the pod rolls. It is labeled
`hyperspike.io/upgrade-to=<version>` and, like a `Backup` you create,
isn't counted or deleted by `spec.backup.keep`; delete it once you're
happy with the upgrade. Changing only the registry, the digest or
`rootless` within one release takes no backup; moving from a
pre-release or development build (`1.28.0-rc1`, a `nightly` reporting
`1.28.0+dev`) to its release does, since the release may add migrations.

The backup needs the forge's pod running, since anvil writes it. If the
pod is down, or to upgrade without one, turn it off:

```yaml
spec:
  upgrade:
    backup: false
```

Without `spec.backup`, no backup is taken: take one
[by hand](backup-restore.md#an-on-demand-backup) before upgrading.

To roll back after a migration, [restore](backup-restore.md#restoring) the
backup into a new instance at the old version.

## Upgrading the operator

See [Installation](../installation.md#upgrading-the-operator). In short:
`helm upgrade` or apply the new `install.yaml`. The new manager applies its
CRDs as it starts, and every forge pod rolls once onto the new release's
anvil sidecar. Resources keep reconciling across the upgrade; nothing in
your specs needs to change unless the release notes say so.

Since anvil rewrites `app.ini` from the spec every time the pod starts,
a setting that was only ever edited into `app.ini` by hand, or left there
by an older release, is gone after the pod rolls, and the forge's default
applies again. Before upgrading, compare the forge's `app.ini`
(`kubectl exec <name>-0 -c gitea -- cat /data/gitea/conf/app.ini`) with
the spec and move anything you want to keep into
[`spec.config`](configuration.md#any-appini-setting). The secrets the forge
generated itself (`SECRET_KEY`, `INTERNAL_TOKEN` and the JWT secrets) are
kept.

`status.ready` (`Forge`) and `status.provisioned`
(other kinds) are deprecated in favour of the `Ready` condition; move any
scripts or health checks that read them.

## Moving from `Gitea` to `Forge`

The kind that deploys a forge is `Forge`. Its spec and status are the
same as `Gitea`'s, which is deprecated and will be removed in a later
release; every request against a `Gitea` prints a warning saying so.
Kubernetes can't rename a kind in place, so the operator moves each
`Gitea` onto a `Forge` of the same name:

1. It creates the `Forge` from the `Gitea`'s spec. The `Gitea`'s labels
   and annotations aren't copied, because Argo CD and other GitOps tools
   track what they manage by them and would prune a `Forge` carrying them.
2. It moves everything the `Gitea` owns (the StatefulSet, Services,
   Secrets, Postgres and Valkey clusters, certificates, routes and the
   rest) to the `Forge`. Nothing is recreated and the pod doesn't restart.
3. It records the `Gitea`'s UID on the `Forge` in the
   `hyperspike.io/gitea-uid` annotation, since the backup bucket's name
   ends in it, and the object storage prefix in
   `hyperspike.io/object-name-prefix`. Don't remove either. The `Forge`
   also takes over the finalizer that deletes the object storage, so
   deleting the `Gitea` can't delete a bucket. Until this is done, the
   `Forge` reports `Ready` False with reason `Migrating`.

While the `Gitea` exists, the operator copies its spec to the `Forge` and
copies the `Forge`'s status back, so anything that waits on the
`Gitea`'s `Ready` condition keeps working. The `Gitea` gets a `Migrated`
condition:

```sh
kubectl get gitea -A     # MIGRATED shows Mirrored, then ForgeManagedDirectly
```

Once anything other than the operator writes the `Forge`'s spec, such as
`kubectl apply`, `kubectl edit` or Argo CD, the `Forge` is **managed
directly**: the `Gitea` is no longer read, and `Migrated` has reason
`ForgeManagedDirectly`. Deleting a `Gitea` deletes its `Forge` too,
unless the `Forge` is managed directly, so deleting a `Gitea` you haven't
replaced still removes the instance, as before.

To move your manifests over:

1. Upgrade the operator, and wait until every `Gitea` has `Migrated`
   True:

   ```sh
   kubectl wait gitea --all -A --for=condition=Migrated --timeout=10m
   ```

2. Change `kind: Gitea` to `kind: Forge` in each manifest, apply it, then
   delete the `Gitea`:

   ```sh
   kubectl apply -f forge.yaml
   kubectl delete gitea <name>
   ```

   With Argo CD or Flux this is a single commit: both apply the `Forge`
   before they prune the `Gitea`.

Do step 2 in a separate change from step 1. A `Gitea` deleted with
foreground propagation (Argo CD's default for pruning) before the
operator has moved its objects takes them with it, as deleting a `Gitea`
always has. Dependents need no change: `spec.instance` in a `User`,
`Org`, `Repo`, `Runner`, `Auth`, `Backup` or `Woodpecker` names the
instance without a kind, and resolves to the `Forge`.

## Upgrading from gitea-operator

The project was called gitea-operator up to v0.2.0. The API (group
`hyperspike.io/v1`, the kinds and their fields) is unchanged, so your
resources need no edits, but the operator's install is renamed:

| | gitea-operator | forge-operator |
|-|----------------|----------------|
| Image | `ghcr.io/hyperspike/gitea-operator` | `ghcr.io/hyperspike/forge-operator` |
| Chart | `oci://ghcr.io/hyperspike/charts/gitea-operator` | `oci://ghcr.io/hyperspike/charts/forge-operator` |
| Namespace (`install.yaml`) | `gitea-operator-system` | `forge-operator-system` |
| ServiceAccount | `gitea-operator-controller-manager` | `forge-operator-controller-manager` |
| Metrics Service | `gitea-operator-controller-manager-metrics-service` | `forge-operator-controller-manager-metrics-service` |

A `helm upgrade` from the old chart to the new one fails, because the
Deployment's selector labels carry the chart name and can't change, and
applying the new `install.yaml` over the old one leaves the old operator
running in its own namespace. Replace the install instead:

1. **Move the operator's cloud identity**, if it manages object storage.
   Its ServiceAccount is now `forge-operator-controller-manager`, in
   `forge-operator-system` or the namespace you install into:
   - AWS: change the IRSA role's trust condition to
     `system:serviceaccount:forge-operator-system:forge-operator-controller-manager`,
     or create a Pod Identity association for the new ServiceAccount. Add
     the `forge-operator-*` resources to the operator's policy, keeping the
     `gitea-operator-*` ones (see [AWS](../object-storage/aws.md#the-operators-policy)).
   - GCP: bind the operator's role to the new ServiceAccount's
     Workload Identity principal (see [GCP](../object-storage/gcp.md)).
   - Azure: add a federated credential for the new ServiceAccount to the
     operator's managed identity (see [Azure](../object-storage/azure.md)).
2. **Remove the old operator.** Its CRDs aren't part of the chart or the
   bundle, so they stay, and so do your `Gitea`s and everything else; the
   forges keep running while no operator is installed.

   ```sh
   helm uninstall gitea-operator -n gitea-operator-system
   # or
   kubectl delete -f https://github.com/hyperspike/gitea-operator/releases/download/v0.2.0/install.yaml
   ```

   Don't run both operators at once: they take their leader-election
   lease in their own namespaces, so both would reconcile the same
   resources.
3. **Install forge-operator** as described in
   [Installation](../installation.md), with the values or flags you used
   before.
4. **Point monitoring at the new names**: scrape configs, alerts or
   NetworkPolicies that select the old namespace or the
   `gitea-operator-controller-manager-metrics-service` Service.

Each forge pod rolls once, onto the new release's anvil sidecar.

### Object storage created before the rename

The buckets, IAM users and roles, GCP service accounts, KMS keys (alias
`alias/gitea-operator/<bucket>` on AWS, key ring `gitea-operator` on GCP),
Azure storage accounts and backup buckets that gitea-operator created keep
their `gitea-operator-*` names and tags. Renaming them would mean copying
every bucket. The operator records which prefix a `Forge`'s storage uses in
its `hyperspike.io/object-name-prefix` annotation: it sets `gitea-operator`
on a `Forge` that was provisioned before the rename, and `forge-operator`
on a new one. Don't change or remove that annotation, or the operator
looks for the storage under the other name.
