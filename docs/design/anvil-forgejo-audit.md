# Design: an audit log for Forgejo, derived by anvil

Status: draft · Phase 2 of the [code factory plan](../reports/Code%20factories%20for%20forge%20operator.md#phase-plan)

## Summary

Gitea 28 has a native audit log; Forgejo v17 has none, and upstream is unlikely to add one soon. This design has anvil build the missing audit trail for Forgejo from outside the forge, using three sources:

1. **What changed:** a logical-decoding change feed over an allowlist of security tables and columns.
2. **Who did it, and from where:** Forgejo's own access log, sent to anvil over a Unix socket.
3. **Changes that bypassed the forge:** pgaudit in Postgres. It logs schema and role changes by default, and can optionally log every write by roles other than the forge's.

anvil joins the change feed with the access log and writes events in **Gitea 28's audit event format**, using Gitea's action names. A consumer then reads one format for both forges. A single `Gitea.spec.audit` field turns on the native log on Gitea and the derived one on Forgejo.

The forge is not changed, and audit failures never affect it.

## Background

- **Gitea:** [go-gitea/gitea#38189](https://github.com/go-gitea/gitea/pull/38189) added audit logging in 28.0.0. The `v28.4.0` tree has `models/audit/` and an `[audit]` section (`RECORD_OUTPUT`, `RETENTION_DAYS`, `cron.delete_old_audit_events`), and it is off by default. The operator's default image is `gitea/gitea:1.27.3`, which predates it.
- **Forgejo:** the feature request [forgejo#6982](https://codeberg.org/forgejo/forgejo/issues/6982) has been open since 2025-02-18. The one implementation, [forgejo#13118](https://codeberg.org/forgejo/forgejo/pulls/13118), was disclosed as AI-assisted. It was held under the [AI Agreement](https://codeberg.org/forgejo/governance/src/branch/main/AIAgreement.md) and closed as inactive on 2026-08-09. A human-written upstream implementation is still the best long-term outcome. Using Gitea's format means that once Forgejo has a native log, it can replace this one without consumers changing anything.
- **anvil today:** anvil runs in every forge pod, and the forge is one pod per `Gitea` (there is no replicas field). anvil links the forge's own Go packages (`anvil/backends/forgejo`, built against Forgejo `v17.0.2` source), reads the forge's DB settings from `app.ini` (`Backend.InitDB`), and already writes to the forge DB for admin and `Auth` work.
- **Postgres today:** the database is Zalando (the default) or CNPG (`spec.postgres.provider`); there is no external-database option. Zalando already preloads `pgaudit` (`internal/controller/gitea_controller.go`) but sets no `pgaudit.log`. On Zalando the forge's role is `superuser`; on CNPG it is the bootstrap `Owner`.

## Goals

- **Coverage:** record security-relevant changes on Forgejo: accounts, credentials, keys, membership, permissions, branch protection, webhooks, secrets, login sources and repo visibility. Use the event names Gitea 28 uses wherever one exists.
- **Attribution:** name the forge user, source IP, user agent and origin (`ui`, `api` or `system`) where the evidence supports it, and say how confident the match is.
- **No missed changes:** while anvil is down, changes wait in Postgres and are emitted when it returns, up to a WAL cap. Losing data beyond that cap is reported as an explicit gap event, never silently.
- **No secrets:** a token hash, password hash, TOTP secret or OAuth client secret never reaches the trail.
- **Forge isolation:** the forge never waits on audit. A dead or slow anvil costs attribution, not availability.

## Non-goals

- **Content events.** Issues, comments, PRs and wiki pages are out of scope; Forgejo's activity feed (the `action` table) already covers them.
- **Read events and secret reads.** No row changes, so there is nothing to observe.
- **Tamper-proof storage.** That belongs to the log pipeline the JSONL is shipped to.
- **Gitea below 28.** The design is forge-independent, but v1 only wires it to the Forgejo backend. See open questions.
- **A UI or query API.** v1 writes a stream; a stored, queryable log comes later.

## Design

### Components

All of this lives in one new package, `anvil/internal/audit`. It is forge-independent; each backend supplies its table and column map.

| Component | Input | Output |
|---|---|---|
| `changefeed` | A pgoutput logical replication stream from slot `anvil_audit` and publication `anvil_audit` | A typed `Change` for each allowlisted row change |
| `accesslog` | Forgejo's access log on a Unix socket | A `Request` for each completed HTTP request |
| `correlate` | `Change` and `Request` streams | `Event`s, each with an attribution level |
| `sink` | `Event`s | JSONL on stdout, Prometheus metrics, and the slot's confirmed LSN |

pgaudit writes to the Postgres server log, not to anvil. v1 doesn't ingest it; it is a separate stream for the cluster's log collection.

### Source 1: the change feed

**Postgres setup.** The operator handles this through each provider's API:

- **`wal_level`:**
  - **CNPG** (v1.30.2, `pkg/postgres/configuration.go`): `wal_level` already defaults to `logical`, as a global default rather than a forced setting, with `max_replication_slots` at 32. Nothing to set.
  - **Zalando:** Spilo defaults to `wal_level: hot_standby` (the same as `replica`) with `max_replication_slots: 10` (`configure_spilo.py`). The operator must add `wal_level: logical` to `PostgresqlParam.Parameters`. That needs a Postgres restart, which Patroni rolls through the cluster once. It happens when audit is first turned on, and `docs/gitea/database.md` should say so.
- **`max_slot_wal_keep_size`:** default 2GB, configurable, so a long anvil outage can't fill the database's disk. It is in neither provider's defaults, so set it on both.
- **Role:** a dedicated `<name>_audit` role with `REPLICATION` and `SELECT` on the published tables.
  - **Zalando:** `spec.users: {<name>_audit: [replication]}`. Zalando's role flags include `REPLICATION` (`pkg/util/constants/roles.go`).
  - **CNPG:** an entry in `managed.roles` with `replication: true`.
  - **Credentials:** anvil reads them from a Secret, never from `app.ini`. This keeps audit independent of the forge's role.

**Publication and replica identity.** These are created by anvil at startup, connected as the forge's role, which owns the tables:

```sql
CREATE PUBLICATION anvil_audit FOR TABLE access_token, access_token_resource_repo, ... ;
ALTER TABLE access_token REPLICA IDENTITY FULL;  -- each published table
```

- **Why `REPLICA IDENTITY FULL`.** Without it, a `DELETE` carries only the primary key. A deleted token would then have no name or owner.
- **Cost.** The published tables are small, low-write tables, so the extra WAL is small.
- **Drift check.** anvil checks the publication's table list and each table's `relreplident` on every start and repairs them if needed. Forgejo migrations that recreate a table reset its replica identity.

**Slot.** Logical slot `anvil_audit` with plugin `pgoutput`, `proto_version` 2 and `messages true`.

- **When the slot advances.** anvil confirms an LSN only after every event up to it has been written to the sink, so delivery is at least once. The dedup key is `(lsn, table, primary key)`.
- **Failover.** Both providers run PG17 with two instances (Zalando `PgVersion: "17"`; CNPG `ghcr.io/cloudnative-pg/postgresql:17`). A logical slot is lost on failover unless it is kept on the standby, and each provider has its own way to do that:
  - **Zalando:** a Patroni permanent slot, `patroni.slots: {anvil_audit: {type: logical, database: <db>, plugin: pgoutput}}` (the `Patroni.Slots` field in v1.15.1). Patroni then creates the slot and keeps it on replicas, so anvil must not create it.
  - **CNPG:** `replicationSlots.highAvailability.synchronizeLogicalDecoding: true` (v1.30.2, PG17 or later). PG17 synchronises only slots created with `failover = true`, so anvil creates the slot with that option.
- **To test:** neither path has been tested through a real failover. The end-to-end test must check that the slot survives and that its confirmed position doesn't go backwards.
- **Gap events.** If the slot is missing or has been invalidated (`wal_status = lost`), anvil recreates it and emits a `system:audit:gap` event. The event carries the last confirmed time and the new start time, so a reader can see exactly where coverage stopped.

**Column allowlist.** Each table has an explicit list of columns anvil may read. Anything not listed, including columns Forgejo adds in later releases, is dropped as the row is decoded. An allowlist means a column we never reviewed can't leak; a blocklist would let it through.

| Table | Columns kept (Forgejo v17) | Never kept |
|---|---|---|
| `access_token` | `id`, `uid`, `name`, `scope`, `resource_all_repos`, `token_last_eight`, `created_unix` | `token_hash`, `token_salt` |
| `access_token_resource_repo` | `token_id`, `repo_id` | |
| `two_factor` | `id`, `uid`, `created_unix` | `secret`, `scratch_salt`, `scratch_hash`, `last_used_passcode` |
| `webauthn_credential` | `id`, `user_id`, `name` | `public_key`, `credential_id`, `attestation_type` |
| `user` | `id`, `name`, `type`, `is_admin`, `is_active`, `is_restricted`, `prohibit_login`, `visibility`, `login_source`, `login_type`, `email` | `passwd`, `passwd_hash_algo`, `salt`, `rands` |
| `email_address` | `id`, `uid`, `email`, `is_activated`, `is_primary` | |
| `org_user` | `id`, `uid`, `org_id`, `is_public` | |
| `team_user` | `id`, `org_id`, `team_id`, `uid` | |
| `team` | `id`, `org_id`, `lower_name`, `authorize` (the team's access mode), `includes_all_repositories`, `can_create_org_repo` | |
| `team_unit` | `id`, `team_id`, `type`, `access_mode` | |
| `collaboration` | `id`, `repo_id`, `user_id`, `mode` | |
| `protected_branch` | `id`, `repo_id`, `branch_name` (the rule pattern), `can_push`, `enable_whitelist`, `whitelist_user_i_ds`, `whitelist_team_i_ds`, `enable_merge_whitelist`, `merge_whitelist_user_i_ds`, `merge_whitelist_team_i_ds`, `enable_status_check`, `status_check_contexts`, `enable_approvals_whitelist`, `approvals_whitelist_user_i_ds`, `approvals_whitelist_team_i_ds`, `required_approvals`, `block_on_rejected_reviews`, `block_on_official_review_requests`, `block_on_outdated_branch`, `dismiss_stale_approvals`, `ignore_stale_approvals`, `require_signed_commits`, `protected_file_patterns`, `unprotected_file_patterns`, `apply_to_admins` | |
| `protected_tag` | `id`, `repo_id`, `name_pattern`, `allowlist_user_i_ds`, `allowlist_team_i_ds` | |
| `deploy_key` | `id`, `key_id`, `repo_id`, `name`, `fingerprint`, `mode` | |
| `public_key` | `id`, `owner_id`, `name`, `fingerprint`, `mode`, `type`, `login_source_id` | `content` |
| `gpg_key` | `id`, `owner_id`, `key_id`, `primary_key_id`, `expired_unix`, `verified` | `content`, `emails` |
| `oauth2_application` | `id`, `uid`, `name`, `client_id`, `confidential_client`, `redirect_uris` | `client_secret` |
| `login_source` | `id`, `type`, `name`, `is_active`, `is_sync_enabled` | `cfg` (holds client secrets). Only a hash of it is kept, to detect that it changed. |
| `secret` (Actions) | `id`, `owner_id`, `repo_id`, `name` | `data` |
| `webhook` | `id`, `repo_id`, `owner_id`, `is_system_webhook`, `url` (host only), `http_method`, `events`, `is_active`, `type` | `secret`, `meta`, `header_authorization_encrypted` |
| `repository` | `id`, `owner_id`, `owner_name`, `lower_name`, `is_private`, `is_archived`, `is_mirror`, `is_fork`, `default_branch`, `trust_model` | |
| `authorized_integration` | `id`, `user_id`, `name`, `issuer`, `audience`, `scope`, `resource_all_repos` | `claim_rules`. Only a hash is kept. |

How these column names were checked:

- **From xorm:** the names come from running xorm's `GonicMapper` over the Forgejo v17.0.2 models anvil compiles against (`TableInfo`). xorm gives some fields odd names, for example `WhitelistUserIDs` becomes `whitelist_user_i_ds` and `RuleName` becomes `branch_name`.
- **Not yet confirmed:** Forgejo builds against its own xorm fork, `code.forgejo.org/xorm/xorm`. Stock xorm can't parse the fork's `REFERENCES` tag, so the names of columns declared with it come from the struct definitions instead: `authorized_integration.user_id`, `collaboration.repo_id` and `collaboration.user_id`. The CI schema check below confirms them against a migrated database.
- **Left out on purpose:** `forgejo_auth_token` (remember-me cookies) and `access_token.updated_unix`, which changes every time a token is used.

**From changes to actions.** A `Change` becomes a Gitea action name according to which columns changed. For example:

- an `INSERT` into `access_token` becomes `user:accesstoken:add`;
- an `UPDATE` of `user.is_admin` becomes `user:status:admin`;
- an `INSERT` into `team_user` becomes `organization:team:member:add`.

Updates that change only bookkeeping columns are dropped. Examples: `access_token.updated_unix` changes every time a token is used, and `user.last_login_unix`. Forgejo-only objects with no Gitea counterpart use a `forgejo:` prefix, for example `forgejo:authorizedintegration:add`.

**anvil's own writes.** When anvil itself writes to the forge DB (`ResetAdmin`, `EnsureOAuth2Source` and the rest), it calls `pg_logical_emit_message(true, 'anvil', <operation>)` in the same transaction. The message is delivered with that transaction's changes, so those changes are attributed to `anvil` with origin `system`, not left unattributed.

### Source 2: the access log

Forgejo already logs one line per request, and the line includes the signed-in user. `services/context/access_log.go` takes `Identity` from `ContextDataKeySignedUser`, which is set for both session and API-token auth (`routers/common/auth.go`). The operator adds this to the rendered `app.ini`:

```ini
[log]
LOGGER_ACCESS_MODE = anvil
ACCESS_LOG_TEMPLATE = {{.Start.UnixNano}}	{{printf "%q" .Ctx.RemoteHost}}	{{printf "%q" .Identity}}	{{.Ctx.Req.Method}}	{{printf "%q" .Ctx.Req.URL.RequestURI}}	{{.ResponseWriter.Status}}	{{printf "%q" .Ctx.Req.UserAgent}}	{{printf "%q" .RequestID}}

[log.anvil]
MODE             = conn
PROTOCOL         = unix
ADDR             = /run/anvil/access.sock
RECONNECT_ON_MSG = true
FLAGS            = none

[security]
REVERSE_PROXY_LIMIT           = 1
REVERSE_PROXY_TRUSTED_PROXIES = <ingress pod CIDR>
DISABLE_QUERY_AUTH_TOKEN      = true
```

These settings were checked against the v17 source:

- **The writer's name.** The access logger names its writer `<mode>.access` and reads its type from `[log.<mode>]` (`modules/setting/log.go`). `LOGGER_ACCESS_MODE` is a comma-separated list, so the `anvil` writer can sit alongside an existing one.
- **Why `RECONNECT_ON_MSG` is required.** With only `RECONNECT`, `connWriter` dials once. After a write error it keeps the broken connection and never dials again (`modules/log/event_writer_conn.go`), so one anvil restart would end attribution until the forge restarts too. `RECONNECT_ON_MSG` dials a new connection for each line and closes it afterwards. That is cheap over a Unix socket, and it means each connection carries exactly one record.
- **The real client IP.** Forwarded headers are honoured only when `REVERSE_PROXY_LIMIT` is above 0. The middleware that applies them runs before the access logger (`routers/common/middleware.go`), so the logged IP is the client's, not the ingress's.
- **Query-string tokens.** Forgejo still accepts tokens in the query string unless `DISABLE_QUERY_AUTH_TOKEN` is set (`modules/setting/security.go`, where the default is marked "should be true in future releases"). Setting it keeps tokens out of URLs; the redaction below covers anything that slips through.

- **Format.** Fields are tab-separated and quoted with Go's `%q`, so anvil parses them with `strconv.Unquote` and a field can't inject a line break.
- **The socket.** It lives on an `emptyDir` shared by the forge and anvil containers. anvil listens before the forge starts.
- **Changing the template.** Because the template changes `app.ini`, it rolls the pod through the config hash.
- **Other access-log output.** If the user already sends access logs elsewhere, they keep that: the operator adds the `anvil` writer alongside it (`LOGGER_ACCESS_MODE = console, anvil`).

**Why this can't hurt the forge.** Forgejo's logger hands each line to a buffered queue (1,000 entries by default). When the queue is full it drops the line and logs a fallback error rather than block (`modules/log/logger_impl.go`). Each writer has its own goroutine, so a slow dial to anvil only stalls that writer's queue, never a request. So if anvil is down or slow, the forge only loses access-log lines, and with them attribution.

**Redaction.** anvil drops the query values of `token`, `access_token`, `code`, `state` and `password` from every URI before it is stored.

**Limits.**

- `Identity` is a username, and usernames can change. The change feed sees renames (`user:name:update`), so anvil keeps a name-to-ID map and resolves the name as of the request's time.
- The log doesn't say which credential the user acted with, so `actor_credential` is empty in v1.
- The log line is written only after the request finishes.
- The logged IP is only right if Forgejo trusts the ingress. The operator sets the trusted range from the ingress or Gateway it manages. If it can't tell which range that is, it leaves forwarded headers off and records the ingress's IP, rather than trust spoofable headers.

### Correlation

- **The time window.** A request's database changes are committed between the request's start (`Start`) and the moment its log line reaches anvil. anvil holds each `Change` for up to `audit.correlationWindow` (default 5s) while it waits for a log line.
- **Route table.** Each backend keeps a table mapping a request (method and route pattern) to the actions it can produce. For example, `POST /user/settings/applications` and `POST /api/v1/users/{username}/tokens` can produce `user:accesstoken:add`. Origin comes from the path: `/api/` is `api`, anything else is `ui`.
- **Matching a change to a request.** Candidate requests must fall in the window, map to the action, and fit the change's scope. For example, the token's `uid` must match the user's ID, unless the actor is an admin acting on someone else.

The match sets an attribution level on the event:

| Candidates | `metadata.attribution` | Actor |
|---|---|---|
| 1 | `exact` | That request's user, IP, user agent and request ID |
| More than 1, all the same user | `inferred` | That user; the IP is left empty if the candidates differ |
| More than 1, different users | `ambiguous` | Empty; up to 5 candidates are kept in `metadata.candidates` |
| 0, with an anvil message | `system` | `anvil` |
| 0 | `none` | Empty. For example a cron job, `forgejo admin` run in the pod, or a dropped log line. |

Sign-ins change no audited row, so they come from the access log alone:

- **Success:** `POST /user/login`, or an OAuth callback (`/user/oauth2/{provider}/callback`), that ends in a redirect away from the login page.
- **Failure:** the same request returning 200 with the form, or 401 on the API.
- **2FA:** the same applies to `/user/two_factor`. A failure maps to Gitea's `user:authentication:fail:twofactor`.
- **Success events** use `forgejo:authentication:success`; Gitea's vocabulary has no event for a successful sign-in.

This is heuristic, so these events carry `attribution: inferred`. The route-to-outcome rules are tested against a real Forgejo in the integration suite.

### Event format

anvil writes exactly what Gitea 28 writes (`eventJSON` in `models/audit/audit_event.go`): `action`, `actor{type,id,name}`, `actor_credential`, `impersonator`, `scope{type,id,name}`, `message`, `metadata`, `time`, `ip_address`, `origin`. The extra fields go in `metadata`, which Gitea already leaves open:

```json
{"action":"user:accesstoken:add","actor":{"type":"user","id":7,"name":"triage-bot"},
 "scope":{"type":"user","id":7,"name":"triage-bot"},
 "message":"Added access token agent for user triage-bot with scope write:repository,write:issue.",
 "metadata":{"token":"agent","token_scope":"write:repository,write:issue","token_last_eight":"9f2c01ab",
   "attribution":"exact","source":"changefeed","request_id":"7d1e…","lsn":"0/3A1F2B8","forge":"forgejo",
   "actor_kind":"bot"},
 "time":"2026-12-04T15:02:11Z","ip_address":"10.0.4.17","origin":"api"}
```

`actor_kind` is `bot` when the actor matches a `User` CR with `spec.bot: true` (Phase 1); otherwise it is `human`. This is how the trail separates agents from people.

### Output and retention (v1)

- **The audit stream.** JSONL goes to anvil's **stdout**. controller-runtime's zap logger writes to stderr, so stdout carries only audit events. The CRI log format records which stream each line came from, so Fluent Bit, Vector or Loki can pick the audit stream out.
- **Retention.** Held by the log pipeline; anvil keeps nothing in v1.
- **Metrics:**
  - `anvil_audit_events_total{action, origin, attribution, actor_kind}`;
  - `anvil_audit_slot_lag_bytes`;
  - `anvil_audit_accesslog_lines_total{result}` (parsed, malformed or redacted);
  - `anvil_audit_gaps_total`.

### API

There is one field for both forges:

```yaml
kind: Gitea
spec:
  audit:
    enabled: true
    retention: 720h          # Gitea: [audit] RETENTION_DAYS. Forgejo: unused until stored retention (v2)
    pgaudit: true            # log non-forge roles' writes and DDL in Postgres
    walKeepSize: 2Gi         # Forgejo: max_slot_wal_keep_size cap
    correlationWindow: 5s    # Forgejo
```

`AuditReady` is a new condition, set through `markGitea` like the existing status helpers:

| Reason | Meaning |
|---|---|
| `Native` | Gitea 28 or later; the forge's own log is on |
| `Derived` | Forgejo; the change feed and access log are both connected |
| `Degraded` | Forgejo; the change feed works but no access-log lines have arrived in N minutes |
| `SlotLagging` | The slot's retained WAL is over 80% of `walKeepSize` |
| `Unsupported` | Gitea below 28 (v1) |
| `SchemaDrift` | An allowlisted column is missing. The feed keeps running without it, and the condition names the column. |

How the condition gets from anvil to the operator is the same question the existing anvil work raises: anvil already reports through Kubernetes objects in its namespace. Phase A should choose between an annotation on the pod and a status field.

### pgaudit

pgaudit's settings can only be changed by a superuser. That rules out the obvious design of "log writes by every role except the forge" on CNPG, where superuser access is off by default (`enableSuperuserAccess`). So pgaudit runs at two levels:

- **Default, both providers:** a cluster-wide `pgaudit.log = 'ddl, role'`, `pgaudit.log_parameter = off` and `pgaudit.log_relation = on`. This records schema and role changes from every role, including the forge's. That is low volume, since the forge only runs DDL during migrations, and it catches `GRANT`s, role creation and dropped tables, which are the highest-risk direct edits.
  - **Zalando:** `pgaudit` is already in `shared_preload_libraries`; only the `pgaudit.*` parameters are added.
  - **CNPG** (v1.30.2): adds `pgaudit` to `shared_preload_libraries` itself once any `pgaudit.*` parameter is set (`ManagedExtensions` in `pkg/postgres/configuration.go`). Whether the `postgresql:17` image includes the extension is checked in the integration test.
- **Optional:** write logging for every role except the forge's, set with `ALTER DATABASE <db> SET pgaudit.log = 'write, ddl, role'` and `ALTER ROLE <forge> SET pgaudit.log = 'ddl, role'`. It needs a superuser connection once: Zalando's `postgres` credentials Secret, or CNPG with `enableSuperuserAccess`. Off by default.

**The superuser limit.** A superuser can change pgaudit settings for its own session, so pgaudit can't constrain a superuser role. On Zalando the forge's role has `superuser` (and `createdb`), and has had since the operator's initial commit, with no recorded reason. Nothing appears to need it:

- Forgejo's models run no `CREATE EXTENSION`, `ALTER SYSTEM` or other superuser-only SQL.
- anvil's restore uses no `session_replication_role` or `DISABLE TRIGGER`.
- The CNPG path already runs the forge as a plain database owner.

Dropping it is a separate change, ideally made before Phase C. Check first that the Zalando operator applies `NOSUPERUSER` to an existing role when the flag is removed.

## Failure modes

| Failure | Effect | Detection |
|---|---|---|
| anvil down or restarting | Changes queue in the slot and are emitted on return | `anvil_audit_slot_lag_bytes` |
| anvil down longer than `walKeepSize` allows | Slot invalidated; events for the window are lost | `system:audit:gap` event, `anvil_audit_gaps_total` |
| Postgres failover without slot sync | As above | Gap event |
| Socket down or queue full | Attribution `none` for the affected changes | `AuditReady=Degraded`, fallback errors in the forge log |
| Forgejo upgrade renames or drops a column | That column is missing from events | `AuditReady=SchemaDrift`; CI catches it first |
| Forgejo upgrade adds a sensitive column | Dropped by the allowlist | None needed |
| Burst of concurrent changes | More `inferred` and `ambiguous` events | `anvil_audit_events_total{attribution}` |

## Testing

- **Unit tests:**
  - pgoutput decoding against recorded fixtures;
  - change-to-action mapping for every table;
  - each correlation outcome in the table above;
  - access-log parsing, including hostile `%q` input;
  - URI redaction.
- **Schema check:** `make check-forgejo` is extended to apply Forgejo's migrations and confirm that every allowlisted table and column exists, and that no new column on a published table goes unclassified. This runs on every `FORGEJO_VERSION` bump.
- **Integration** (`make test-integration`, which needs Docker): the Forgejo rootless image on Postgres with `wal_level=logical`. Drive the API and the web UI through token creation, 2FA, team changes, branch protection and a failed and a successful sign-in, then check the JSONL. One case kills anvil mid-run and checks that delivery is at least once and has no gap.
- **End to end:** the minikube environment with `CNPG=1`, plus a Zalando run, covering a Postgres failover.

## Rollout

Each step is its own PR, and each one is useful on its own.

- **A. Change feed.**
  - Postgres setup: `wal_level` on Zalando, `max_slot_wal_keep_size` on both, the audit role, and the failover slot (a Patroni permanent slot on Zalando; CNPG `synchronizeLogicalDecoding` with a `failover` slot).
  - anvil: the publication, the allowlist, action mapping, JSONL and metrics, and gap events.
  - Every event has `attribution: none` at this stage.
- **B. Access log.** The `app.ini` writer (`RECONNECT_ON_MSG`, trusted proxies, `DISABLE_QUERY_AUTH_TOKEN`), the socket and parser, correlation, sign-in events, and the `Degraded` reason.
- **C. pgaudit.** The cluster-wide `ddl, role` level on both providers, then the optional write level. Before this, a separate PR drops `superuser` from the Zalando forge role.
- **D. Gitea native.** `spec.audit` on Gitea 28 and later, the `Native` reason, and docs. This can ship in parallel with A, since it is small.
- **E. Later.** Stored events and retention for Forgejo, then possibly the derived path for Gitea below 28 through the Gitea backend.

User docs go in `docs/gitea/security.md` (a new "Audit log" section) alongside A or D, whichever lands first. A draw.io diagram goes in `hack/diagrams/generate.py`.

## Alternatives considered

- **Polling the tables.** Rejected: it misses rows created and deleted between polls, and can't see deletes at all without keeping a full shadow copy.
- **Triggers in the forge database.** These would write into Forgejo's schema and add work to every forge transaction. Inside a trigger, `current_user` is always the forge role, so they don't solve attribution either. Rejected.
- **Patching or forking Forgejo.** We would be maintaining a fork, and the upstream route is blocked for AI-assisted work. It stays the long-term hope for a human-written contribution.
- **A proxy in front of the forge.** A proxy sees requests but not who the session cookie belongs to, which would mean reimplementing Forgejo's auth. Forgejo's access log already resolves the user. Rejected.
- **pgaudit only.** Rejected: every forge write shows the forge's DB role, so there is no actor, and parameter logging risks leaking hashes. It is kept only for writes from outside the forge.

## Open questions

1. **Stored events.** Should v1 also store events in an `anvil` schema in the forge database, for retention and a future API, or leave storage to the log pipeline?
2. **Older Gitea.** Should the derived path cover Gitea below 28 through the Gitea backend, or should older Gitea stay `Unsupported` until the default image moves to 28?
3. **Superuser.** Should `superuser` be dropped from the Zalando forge role? Nothing found needs it (see pgaudit), and it limits how far pgaudit can be trusted.
4. **Restart window.** Turning audit on for Zalando restarts Postgres once to change `wal_level`. Is that acceptable, or should Zalando clusters get `wal_level: logical` by default at creation, so audit can be turned on later without a restart?
5. **Consumer format.** Does anyone downstream need a type field beyond the stdout/stderr split, for example `"stream":"audit"` at the top level? Gitea's format has none.
