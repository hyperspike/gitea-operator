# Repositories

## Repo

A `Repo` is a repository owned by a [`User`](users.md) or an
[`Org`](orgs.md), on that owner's instance:

```yaml
apiVersion: hyperspike.io/v1
kind: Repo
metadata:
  name: platform-infra       # unique in the namespace
spec:
  name: infra                # the forge name; defaults to metadata.name
  org:
    name: platform           # or user: {name: alice}
  description: Terraform for the platform
  private: true
  # Applied only when the repository is created:
  auto_init: true
  default_branch: main
  gitignores: Go
  license: Apache-2.0
  readme: Default
  issue_labels: Default
  template: false
  trust_model: default
```

`spec.name` lets two orgs both have an `infra` repository while the `Repo`s'
own names stay unique in the namespace. It can't change after creation.

The operator creates the repository, then keeps `description`, `private` and
`archived` matching the spec. The other fields above only apply at creation.

### Archiving

`archived: true` makes the repository read-only. The operator applies the
rest of the spec first; while it stays archived, setting changes wait until
it's unarchived (`archived: false`).

### Units and merge settings

```yaml
spec:
  settings:
    hasIssues: true
    hasWiki: false
    hasPullRequests: true
    hasProjects: true
    hasReleases: true
    hasPackages: true
    hasActions: true
    projectsMode: repo            # all, repo or owner; Gitea only
    allowMergeCommits: false
    allowRebase: true
    allowRebaseExplicit: false
    allowSquashMerge: true
    allowFastForwardOnlyMerge: true
    allowManualMerge: false
    autodetectManualMerge: false
    allowRebaseUpdate: true
    defaultMergeStyle: squash     # merge, rebase, rebase-merge, squash, fast-forward-only or manually-merged
    defaultUpdateStyle: rebase    # merge or rebase
    defaultDeleteBranchAfterMerge: true
    defaultAllowMaintainerEdit: true
    ignoreWhitespaceConflicts: false
```

Each setting is optional: one left out stays as the forge has it, so a
setting changed in the web UI is put back only if the spec sets it. The
operator compares the settings with what the forge reports and edits only
the ones that differ.

- `defaultMergeStyle` must be a style the spec doesn't disallow, and
  `defaultUpdateStyle: rebase` needs `allowRebaseUpdate` left on. The API
  server rejects a `Repo` that breaks either rule.
- The merge settings live in the pull request unit, and `projectsMode` in
  the projects unit. They can't be set with `hasPullRequests: false` or
  `hasProjects: false`. If the unit is off in the forge and the spec doesn't
  set it, they're left alone until it's turned on.
- Forgejo doesn't have `projectsMode`; setting it there leaves `Ready`
  False. Forgejo accepts `allowManualMerge` and `autodetectManualMerge` but
  doesn't report them, so the operator sends them only when the spec
  changes them (`status.managed.unreportedSettings` records their hash).
  It can't see a change made to them in the web UI.

### Settings

```yaml
spec:
  topics: [infra, terraform]
  collaborators:
  - user: alice
    permission: write          # read, write (default) or admin
  teams: [deployers]           # teams of the owning org; see below
  branchProtections:
  - rule: main                 # a branch name or glob, e.g. release/*
    requiredApprovals: 1
    approvalsAllowlistTeams: [reviewers]
    dismissStaleApprovals: true
    blockOnRejectedReviews: true
    blockOnOfficialReviewRequests: true
    enableStatusCheck: true
    statusCheckContexts: [ci/build]
    enablePush: true
    pushAllowlistTeams: [Owners]
    pushAllowlistDeployKeys: true
    mergeAllowlistTeams: [release-managers]
    unprotectedFilePatterns: "docs/**"
    # Gitea only:
    enableForcePush: true
    forcePushAllowlistUsers: [alice]
    bypassAllowlistTeams: [Owners]
    priority: 1
  deployKeys:
  - title: argocd
    publicKeySecretRef: {name: argocd-deploy-key, key: ssh-publickey}
    # readOnly: true           # default
  webhooks:
  - url: https://ci.example.com/hook
    events: [push, pull_request]
    secretRef: {name: hook, key: secret}
  labels:
  - name: kind/bug
    color: "#ee0701"
    exclusive: true            # one kind/* label per issue
```

How each list is applied:

| List | Matched by | Rule |
|------|------------|------|
| `topics` | value | **Exact** while the list is non-empty; emptying it removes only the topics the operator set. |
| `collaborators` | username | **Exact** while non-empty: collaborators added by hand are removed. Emptying it removes only the ones the operator added. |
| `teams` | team name | The operator gives each team access and takes it from the teams it added once the spec drops them. Teams that already had access are left alone. |
| `branchProtections` | `rule` | The operator removes rules it created when the spec drops them. A rule that was already there is edited to match and left in place when dropped. |
| `deployKeys` | `title` | As branch protections. Keys can't be edited in the forge, so a changed key or `readOnly` replaces it. |
| `webhooks` | `url` | As branch protections; see below. |
| `labels` | `name` | As branch protections. Labels from `issue_labels` can be edited here and survive being dropped. |

Branch protection notes:

- Without `enablePush`, matching branches only change through pull requests.
  The push allowlist applies only with it. `pushAllowlistDeployKeys` lets
  deploy keys with write access push as well; on its own, it lets only
  them push.
- An allowlist is on while it lists anyone, so there are no `enable…`
  flags to keep in step with the lists. The merge allowlist limits who can
  merge. The approvals allowlist limits whose approvals count towards
  `requiredApprovals`.
- Allowlisted users and teams need access to the repository: write access
  to push, force-push or merge, and read access to approve. The forge
  quietly drops anyone without it. The operator then reports that the forge
  "didn't keep every setting" in `Ready`.
- Allowlist teams belong to the owning org. The API server rejects them on
  a repository a user owns.
- `protectedFilePatterns` (semicolon-separated globs) blocks pushes that
  touch those files even when pushing is allowed. `unprotectedFilePatterns`
  lets pushes change those files even when pushing is otherwise refused.
- `requireSignedCommits` rejects commits the forge can't verify.
- `blockOnOfficialReviewRequests` blocks merging while a review is
  requested from an official reviewer.
- Gitea only: `enableForcePush` (needs `enablePush`) with its
  `forcePushAllowlist{Users,Teams,DeployKeys}`; the `bypassAllowlist{Users,Teams}`,
  whose members can merge and push past status checks, required approvals
  and protected files; and `priority`, which orders overlapping rules
  (lowest first; unset leaves the forge's order). Forgejo 17 has none of
  these: a rule that sets them is left as it is, and `Ready` is False.

A setting that fails doesn't stop the others; the error is in the `Ready`
condition and events.

### Teams

```yaml
spec:
  org: {name: platform}
  teams: [deployers, reviewers]
```

`teams` gives teams of the owning org access to the repository. Each team
gets the permission and units its [`Org`](orgs.md#teams) entry gives it.
It needs `org`: a user's repository has no teams.

The `Repo` is where per-repository team access is declared; a team's
`includeAllRepos` covers every repository instead. The operator adds the
listed teams that don't have access yet and records them in
`status.managed.teams`. Once the spec drops a team, the operator takes
access only from teams it added. Teams that already had access, through
`includeAllRepos` or a grant in the web UI, keep it.

A team that doesn't exist yet leaves `Ready` False with reason
`TeamNotFound`. The `Repo` is reconciled again when its `Org` changes, so
the team is added as soon as the `Org` creates it; a team created in the
web UI is picked up within a minute.

### Webhooks

```yaml
webhooks:
- url: https://hooks.example.com/forge
  type: gitea             # gitea (default), forgejo, gogs, discord, dingtalk, telegram, msteams, feishu, wechatwork
  contentType: json       # json (default) or form, for gitea, forgejo and gogs
  events: [push]          # default push; also pull_request, issues, release, create, ...
  branchFilter: "{main,release/*}"
  active: true
  secretRef: {name: hook, key: secret}   # the forge signs payloads with it
```

A hook already in the forge with the same `url` and `type` is adopted, so a
lost status doesn't duplicate hooks; from then on it's treated as one the
operator created. Hooks the spec doesn't list, such as a CI system's own,
are left alone. Changing `type` replaces the hook. The signing secret is
written again when its Secret changes. Types that need settings beyond a URL
(Slack, Matrix) aren't offered.

### Push mirrors

```yaml
spec:
  push_mirror:
    remote_url: https://github.com/example/infra.git
    user_name: mirror-bot
    password: <token>
    interval: 8h0m0s
    sync_on_commit: true
```

The forge pushes the repository to `remote_url`. The mirror is added when
the repository is created, or later when it's added to the spec; mirrors are
matched by URL. Removing it from the spec, or changing settings other than
`remote_url`, leaves the forge's mirror as it is. The credentials are stored
in the `Repo` itself, so keep such `Repo`s in a namespace with tight RBAC.

### Actions

`spec.actions` sets the repository's Actions secrets and variables; see
[Actions secrets and variables](actions.md).

### Deleting

Deleting a `Repo` deletes the repository in the forge, with its issues,
pull requests and wiki. If its owner or instance is already gone, the
`Repo` is released without calling the forge.

### Status

`Ready` is True once the repository exists and matches the spec. While its
owner isn't ready, the reason is `OwnerNotReady`, and while a team in
`teams` doesn't exist, `TeamNotFound`. `status.managed` records the topics,
collaborators, teams, rules, keys, webhooks and labels the operator
created, which is how it knows what it may remove.

## Migrating repositories

A `MigrateRepo` imports a repository from elsewhere, once, or as a pull
mirror that keeps syncing:

```yaml
apiVersion: hyperspike.io/v1
kind: MigrateRepo
metadata:
  name: forge-operator
spec:
  url: https://github.com/hyperspike/forge-operator.git
  org:
    name: platform           # or user: {name: alice}
  service: github            # git, github, gitlab, gogs or gitea
  authToken: {name: github-token, key: token}
  mirror: true               # keep pulling from the source
  private: false
  description: Mirror of the operator
```

- `service: git` clones over git, without credentials for a public source.
  `github`, `gitlab`, `gogs` and `gitea` go through the source's API, which
  also brings issues, pull requests and releases, and need `authToken`.
- Both forges refuse sources on local or private networks (an in-cluster
  Service, say) unless `[migrations] ALLOW_LOCALNETWORKS` is set in
  [`spec.config`](../gitea/configuration.md), and Forgejo refuses `http://`
  and `git://` sources unless `[migrations] ALLOW_UNENCRYPTED` is.
- After the migration, `description` and `private` are kept in sync.
  `url` and `mirror` can't change: a change sets `Synced` False with reason
  `ImmutableFieldChanged`; delete and recreate the `MigrateRepo` to migrate
  again.
- A failed migration's empty repository is removed, so the next attempt
  starts clean.
- Deleting a `MigrateRepo` deletes the repository.

The repository's name is the `MigrateRepo`'s `metadata.name`.
