# Forgejo

Setting `spec.image` to a Forgejo image deploys
[Forgejo](https://forgejo.org) instead of Gitea:

```yaml
apiVersion: hyperspike.io/v1
kind: Forge
metadata:
  name: forge
spec:
  image: codeberg.org/forgejo/forgejo:17.0.2
  postgres:
    provider: cnpg
  ingress:
    host: forge.example.com
```

The operator treats an image as Forgejo when its repository name (not its
tag or digest) contains `forgejo`, so mirrors such as
`registry.example.com/forgejo/forgejo` work too. The kind stays `Forge`,
and every other resource (`User`, `Org`, `Repo`, `Runner`, `Auth`,
`Backup`) works the same way against either forge.

The sample [`gitea.yaml`](../../gitea.yaml) in the repository root deploys
Forgejo with a user.

## Differences

| | Gitea | Forgejo |
|---|---|---|
| Oldest supported release | 1.20 | 11 |
| anvil sidecar | `ghcr.io/hyperspike/anvil:<version>` | `ghcr.io/hyperspike/anvil:<version>-forgejo` |
| Azure Blob Storage | yes | no: Forgejo has no Azure backend, so `type: azure` is rejected |
| Webhook types | `gitea`, `gogs`, chat types | also `forgejo` |
| `MigrateRepo` from `http://` or `git://` | allowed | needs `[migrations] ALLOW_UNENCRYPTED` |
| Actions secrets and variables API | 1.22 and later | every supported release |
| `OAuthApp` `skipSecondaryAuthorization` | 1.23 and later | not available; ignored |
| Rootless image | `<tag>-rootless` | `<tag>-rootless` |

Settings in `spec.config` are passed through unchanged, so use the keys from
[Forgejo's configuration reference](https://forgejo.org/docs/latest/admin/config-cheat-sheet/).

## Switching between Gitea and Forgejo

Changing `spec.image` from one forge to the other on a running instance
isn't supported: their databases have diverged, and the operator swaps the
anvil variant with the image. Backups also only restore into the same
forge. To move, use the forge's own migration path on a copy of the data,
or migrate repositories with [`MigrateRepo`](../resources/repos.md#migrating-repositories).
