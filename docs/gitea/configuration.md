# Forge settings

The operator writes the parts of Gitea's `app.ini` it manages (database,
storage, server addresses, secrets, cache, sessions, queues, mail, search)
from the `Forge` spec. Everything else can be set through `spec.config` and
`spec.configFrom`. Every change rolls the Gitea pod.

## The forge image

```yaml
spec:
  image: gitea/gitea:1.27.3     # the default
```

`spec.image` picks the forge and its version. A Forgejo image deploys
Forgejo; see [Forgejo](forgejo.md). Changing the tag upgrades the forge; see
[Upgrading](upgrading.md). The operator supports Gitea 1.20 and Forgejo 11
and later.

## Any app.ini setting

```yaml
spec:
  config:
  - section: DEFAULT          # the root section, before any [section]
    settings:
      APP_NAME: Example Forge
  - section: service
    settings:
      DISABLE_REGISTRATION: "true"
      REQUIRE_SIGNIN_VIEW: "true"
  - section: repository
    settings:
      DEFAULT_PRIVATE: private
  - section: cron.update_checker
    settings:
      ENABLED: "false"
  configFrom:
  - section: webhook
    key: ALLOWED_HOST_LIST
    secretKeyRef: {name: forge-settings, key: webhook-hosts}
  - section: oauth2_client
    key: OPENID_CONNECT_SCOPES
    secretKeyRef: {name: forge-settings, key: scopes, optional: true}
```

- Keys are upper-cased and passed to the forge unchanged, so use the ones
  your Gitea or Forgejo version reads: see Gitea's
  [config cheat sheet](https://docs.gitea.com/administration/config-cheat-sheet)
  or Forgejo's [configuration reference](https://forgejo.org/docs/latest/admin/config-cheat-sheet/).
- Values are strings: quote `"true"` and numbers.
- `configFrom` reads one value from a Secret, for anything that's a
  credential. A key can't be in both lists.
- A value here replaces the operator's default for that key.
- `app.ini` is rewritten from the spec every time the pod starts, so removing
  a key puts the forge's default back, and edits made to `app.ini` by hand
  don't survive a restart. Only the secrets the forge generated on its first
  start (`SECRET_KEY`, `INTERNAL_TOKEN` and the JWT secrets) are kept.
- Values can't contain a line break or start or end with whitespace.

### Keys the operator owns

These are rejected when the `Forge` is applied, with a message naming the
field to use instead:

| Section | Keys |
|---------|------|
| `[database]`, `[storage]`, `[storage.*]` | all; use `spec.postgres` and `spec.objectStorage` |
| any | `STORAGE_TYPE`, `MINIO_*`, `AZURE_BLOB_*` |
| `DEFAULT` | `RUN_USER`, `WORK_PATH` |
| `[server]` | URLs, listen addresses and ports, SSH and TLS settings, `LFS_JWT_SECRET` |
| `[security]` | `INSTALL_LOCK`, `SECRET_KEY`, `INTERNAL_TOKEN` |
| `[oauth2]` | `JWT_SECRET` |
| `[repository]` | `ROOT` |
| `[cache]`, `[session]`, `[queue]`, `[queue.*]` | the adapter, provider, type and connection; use `spec.valkey` |
| `[indexer]` | the backends and their addresses; use `spec.indexer` |
| `[mailer]`, and `[service] ENABLE_NOTIFY_MAIL` | with `spec.smtp` set |
| `[metrics]` `ENABLED`, `TOKEN` | with `spec.prometheus` set |

Without `spec.smtp`, `[mailer]` is yours to configure through `config` and
`configFrom`.

### When a setting can't be applied

Until every Secret and key that `configFrom` references exists, the pod keeps
the settings it runs with, and the `Forge` reports `ConfigReady` False with
reason `ConfigInvalid` and the missing reference. A reference marked
`optional` is skipped while missing instead. The referenced Secrets are
watched: creating or changing one applies it, rolling the pod.

## Mail

```yaml
spec:
  smtp:
    host: smtp.example.com
    protocol: smtp+starttls      # smtps, smtp+starttls (default) or smtp
    port: 587                    # defaults by protocol: 465, 587 or 25
    from: Gitea <gitea@example.com>
    user:     {name: smtp, key: username}
    password: {name: smtp, key: password}
    notifyMail: true             # notify users of activity; default true
    # skipVerify: true           # don't verify the server's certificate
```

`smtp` turns on Gitea's mailer for notifications, password resets and
registration confirmation. `user` and `password` go together, or are both
left out for servers without authentication. If the credentials can't be
read, Gitea runs without mail rather than not at all, and `MailerReady` is
False until the Secret is fixed.

## Search

```yaml
spec:
  indexer:
    issues: bleve            # db (default), bleve, meilisearch or elasticsearch
    code: elasticsearch      # off (default), bleve or elasticsearch
    url: {name: search, key: url}
```

- `db` searches issues with database queries; fine for small instances.
- `bleve` keeps its index on Gitea's data volume. Size the volume for it.
- `meilisearch` and `elasticsearch` are services you run. `url` names a
  Secret key holding the address, with credentials if it needs them, e.g.
  `http://elastic:password@elasticsearch.search.svc:9200` or
  `http://:masterkey@meilisearch.search.svc:7700`.
- Issues on Meilisearch and code on Elasticsearch would need two URLs, so
  that combination is rejected.

Indexes aren't backed up; the forge rebuilds them, which can take a while on
a large instance after a restore.
