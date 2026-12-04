# Organizations and teams

```yaml
apiVersion: hyperspike.io/v1
kind: Org
metadata:
  name: platform
spec:
  instance:
    name: gitea
  # name: Platform           # the org's name in the forge; defaults to metadata.name
  fullname: Platform Engineering
  description: Shared infrastructure
  visibility: private        # public, limited or private (anything else is private)
  teams:
  - name: Developers
    permission: write
    includeAllRepos: true
    createOrgRepo: true
    members: [alice, bob]
  - name: Reviewers
    permission: read
    unitsMap:
      repo.code: read
      repo.pulls: write
      repo.issues: write
    members: [carol]
  webhooks:
  - url: https://chat.example.com/hooks/forge
    type: msteams
    events: [push, pull_request, release]
```

- `spec.name` is for forge names that aren't valid Kubernetes names, such as
  ones with capitals. It can't change after creation.
- `website` defaults to `https://<ingress host>/<org>`.
- Every org has the forge's built-in `Owners` team; you don't declare it.

## Teams

| Field | |
|-------|---|
| `permission` | `none`, `read`, `write`, `admin` or `owner` on the org's repositories. |
| `includeAllRepos` | Access to every repository, including later ones. Without it, give the team a repository through the `Repo`'s [`teams`](repos.md#teams). |
| `createOrgRepo` | Members can create repositories in the org. |
| `unitsMap` | Per-unit access, as in the web UI's table: `repo.code`, `repo.issues`, `repo.pulls`, `repo.ext_issues`, `repo.wiki`, `repo.ext_wiki`, `repo.releases`, `repo.projects`, `repo.packages`, `repo.actions`, each `none`, `read` or `write`. Units left out get no access. Needs a `permission` of `none`, `read` or `write`. |
| `members` | Usernames. |
| `memberPolicy` | How `members` is applied; see below. |

Teams in the spec are created, or adopted if they already exist, and kept
matching it; `status.teams` lists them. Removing a team from the spec
deletes it (with a `TeamDeleted` event). Teams created in the forge that
were never in the spec are left alone, and the built-in `Owners` team is
never touched.

### Membership

| `memberPolicy` | |
|----------------|---|
| `Exact` | Members match the list; anyone else is removed. |
| `Additive` | Listed members are added; nobody is removed, so people added in the web UI or by group sync stay. |
| `Ignore` | Membership is left alone. |

Unset, it's `Ignore` for a team that an [`Auth`](auth.md) on the same
instance maps an identity-provider group to, since group sync owns that
team, and `Exact` otherwise.

A member who doesn't exist in the forge yet (a `User` not yet created, or
someone who hasn't signed in through SSO) leaves `TeamsSynced` False with
reason `MemberNotFound`; the team is applied once they exist. An unknown
unit in `unitsMap` leaves the team unchanged with reason `UnknownUnit`.

## Webhooks

Org webhooks receive the events of every repository in the org. They behave
like [repository webhooks](repos.md#webhooks).

## Actions secrets and variables

`spec.actions` sets secrets and variables every repository in the org can
use; see [Actions secrets and variables](actions.md). Runners are
registered per org; see [Actions runners](runners.md).

## Deleting

Deleting an `Org` deletes the org in the forge. The forge refuses while
the org still owns repositories; the `Org` is then kept, with a
`DeleteFailed` Warning event, until they're deleted or transferred. Delete
the org's `Repo`s first.

## Status

```sh
kubectl get orgs
# NAME       READY   TEAMS   AGE
# platform   True    True    5m
```

`Ready` is True once the org exists and matches the spec; `TeamsSynced`
once every team and its members are applied.
