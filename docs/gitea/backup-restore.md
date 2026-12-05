# Backup and restore

Backups need [object storage](../object-storage/README.md) of type `s3`,
`gcs` or `azure`: they go to a second bucket in the same cloud, which
outlives the instance.

![The operator creates Backups on schedule, anvil writes them to the backup bucket, and a new Gitea's restore init container reads them back](../img/backup-restore.png)

## Turning backups on

```yaml
spec:
  objectStorage:
    type: s3
    region: us-east-2
  backup:
    schedule: "0 3 * * *"   # cron, UTC unless prefixed CRON_TZ=<zone>
    keep: 7                  # scheduled backups to keep; default 7
    # suspend: true          # stop scheduling, keep what exists
```

The operator creates the backup bucket
`forge-operator-backup-<name>-<namespace>-<uid>`, hardened like the
instance's (versioned for 30 days, encrypted with a customer-managed key,
public access blocked), and lets Gitea's identity list, read and write it but
**not delete** from it. A compromised Gitea can't destroy its own backups.

On each tick of `schedule` the operator creates a `Backup` named
`<name>-<YYYYMMDD>-<HHMM>`. Without a schedule, backups are only taken when
you create one. The `BackupScheduled` condition is False with reason
`InvalidSchedule` if the cron expression doesn't parse.

## What a backup holds

anvil writes each backup from inside the forge pod, under
`<backup name>/` in the bucket:

| File | Holds |
|------|-------|
| `database.sql.gz` | every table, as `gitea dump` writes them |
| `data.tar.gz` | the data directory: `app.ini` (with `SECRET_KEY`), SSH host keys, JWT keys, `custom/` |
| `repos.tar.gz` | the repositories and wikis |
| `storage/<name>.tar.gz` | LFS, attachments, packages, avatars, Actions logs and artifacts |
| `manifest.json` | sizes and SHA-256s of the above; written last |

That's what `gitea dump` and `forgejo dump` hold, plus the avatars and Actions
data the dump commands skip when they're in object storage. Logs, indexes,
sessions, queues and repository archives are left out; the forge rebuilds
them.

## An on-demand backup

```yaml
apiVersion: hyperspike.io/v1
kind: Backup
metadata:
  name: before-upgrade
spec:
  instance:
    name: gitea
```

```sh
kubectl get backups
# NAME             INSTANCE  PHASE      SIZE        COMPLETED  AGE
# before-upgrade   gitea     Completed  1832749120  2m         3m
```

A `Backup` moves through `Pending` (destination chosen), `Running` (anvil
writing) and `Completed`, or `Failed` with `status.message` saying why.
`status.forge` records the image it was taken from, and
`status.destination` where its files are. The `Forge`'s `status.backup`
shows the bucket, the last scheduled time and the last successful backup.

The operator takes one itself before rolling the forge onto a new release
(see [Upgrading](upgrading.md#the-pre-upgrade-backup)); without
`spec.backup`, take one before every forge upgrade.

## Retention

- The operator deletes scheduled `Backup`s past `keep`, counting completed
  ones, oldest first.
- `Backup`s you create yourself, and the pre-upgrade ones the operator
  creates, are never counted or deleted; delete them when you're done.
- Deleting a `Backup` deletes its files. The bucket keeps their versions for
  30 days, so a mistaken delete can be recovered from the cloud console.
- Deleting the `Forge` keeps the backup bucket and its `Backup`s, so you can
  restore from them.

## Restoring

A backup restores into a **new** `Forge` of the same forge (Gitea or
Forgejo), at the backup's version or newer:

```yaml
apiVersion: hyperspike.io/v1
kind: Forge
metadata:
  name: gitea-restored
spec:
  objectStorage:
    type: s3
    region: us-east-2
  restore:
    backup: before-upgrade
```

If the `Backup` is gone, for example in a new cluster, give its files'
location instead, as its `status.destination` was:

```yaml
  restore:
    source:
      type: s3
      region: us-east-2
      bucket: forge-operator-backup-gitea-default-0b9c4c6e8f6e
      path: before-upgrade/
```

The operator gives the new instance read access to the backup bucket and
runs anvil's `restore` init container before the forge first starts. It
restores the data directory, the repositories and the object stores, then
the database in one transaction, checking each file against the manifest.

The new instance keeps its own `app.ini` (its hostname, settings and object
storage), but takes the backup's `SECRET_KEY`, `INTERNAL_TOKEN` and JWT
secrets, which what it restores is encrypted and signed with. The forge then
migrates the database as usual if it's a newer version.

The `Restored` condition is False with reason `Restoring` while it runs, and
True once the pod is up; the read access and the init container are then
removed.

Constraints:

- `restore` can only be set when the `Forge` is created, and can't change.
  Removing it after the restore has no effect.
- anvil refuses to restore into a database that already has tables.
- The backup must be in the same cloud as the new instance's object storage.

### Restoring in place

There's no in-place restore: restore into a new `Forge`, check it, then move
your hostname over (change `spec.ingress.host` on both) and delete the old
instance. Resources that name the old instance in `spec.instance` (`User`,
`Org`, `Auth`) need pointing at the new one; check they report `Ready`
before deleting the old instance.
