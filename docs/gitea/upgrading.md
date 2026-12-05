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
2. Take a [backup](backup-restore.md#an-on-demand-backup) and wait for it to
   complete. Forges can't downgrade a migrated database, so a backup is the
   way back.
3. Upgrade one minor version at a time if the release notes ask for it.

Pin a specific tag rather than `latest`: the operator checks the version
in the tag against the oldest it supports (Gitea 1.20, Forgejo 11), and a
tag without a version can't be checked. A `Forge` on an older release has
`ForgeVersionSupported` False with reason `UnsupportedVersion` and a Warning
event; it still reconciles, but anvil may fail to create the administrator.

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
