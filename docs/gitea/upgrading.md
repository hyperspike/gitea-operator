# Upgrading

## Upgrading the forge

Change the image tag:

```yaml
spec:
  image: gitea/gitea:1.27.3
```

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
tag without a version can't be checked. A `Gitea` on an older release has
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

`status.ready` (`Gitea`) and `status.provisioned`
(other kinds) are deprecated in favour of the `Ready` condition; move any
scripts or health checks that read them.
