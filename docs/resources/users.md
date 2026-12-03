# Users and access tokens

A `User` is an account in a `Gitea` instance. Its username is the `User`'s
`metadata.name`.

```yaml
apiVersion: hyperspike.io/v1
kind: User
metadata:
  name: alice
spec:
  instance:
    name: gitea              # namespace defaults to the User's
  email: alice@example.com
  fullName: Alice Example
  admin: false
  password:                  # defaults to Secret alice-password, key password
    name: user-passwords
    key: alice
  sshkeys:
  - ssh-ed25519 AAAAC3Nza... alice@laptop
```

## What the operator keeps in sync

| Field | Behaviour |
|-------|-----------|
| `email`, `fullName`, `admin` | Kept matching the spec; edits in the web UI are reverted. |
| active | Always on: an account the operator manages can always sign in. |
| `password` | Read **once**, when the account is created. If the Secret doesn't exist, the operator creates it with a random password. Later changes to either side aren't synced. |
| `sshkeys` | Exact, even when empty: keys added in the web UI are removed. Only use a `User` for accounts whose keys you manage in Kubernetes, such as bots. |
| `sendNotify` | Emails the user when the account is created (needs [mail](../gitea/configuration.md#mail)). |

`visibility` isn't read.

## Signing in through a login source

```yaml
spec:
  sourceId: 2         # the login source's ID, e.g. an Auth's status.sourceID
  loginName: alice@corp.example.com
```

`sourceId` creates the account bound to a login source, such as an
[`Auth`](auth.md), instead of the forge's own passwords. `loginName` is the
user's name at the source, defaulting to `metadata.name`. Accounts that
people create by signing in through SSO don't need a `User` at all; use one
when you want the account to exist (and be in teams) before their first
sign-in.

## Access tokens

```yaml
apiVersion: hyperspike.io/v1
kind: User
metadata:
  name: ci-bot
spec:
  instance:
    name: gitea
  email: ci-bot@example.com
  tokens:
  - name: ci
    scopes: [write:repository, read:package]
    # secretName: ci-bot-ci-token    # the default, <user>-<token>-token
  - name: renovate
    scopes: [write:repository, write:issue]
    secretName: renovate-gitea
```

Each token is written once to its own Secret, owned by the `User`, under
`token`, with the username under `username`:

```sh
kubectl get secret ci-bot-ci-token -o jsonpath='{.data.token}' | base64 -d
```

- Scopes are `all`, or `read:` / `write:` followed by `activitypub`,
  `admin`, `issue`, `misc`, `notification`, `organization`, `package`,
  `repository` or `user`, as your forge version offers them.
- Deleting the Secret, or changing the token's scopes, replaces the token
  and revokes the old one: rotate a token by deleting its Secret.
- Dropping a token from the list, or deleting the `User`, revokes it.
- The forge only creates tokens for a user signing in with its own
  password, so the operator signs in with the password from
  `spec.password`. Tokens fail if that password was changed in the forge,
  and a `User` with a `sourceId` can't have tokens.

## Actions secrets and variables

`spec.actions` sets secrets and variables for the user's own repositories;
see [Actions secrets and variables](actions.md).

## Deleting

Deleting a `User` deletes the account. The forge refuses while the user
owns repositories, or is the last owner of an org; the operator first
removes the user from its orgs, and on a refusal keeps the `User` with a
`DeleteRefused` Warning event until you resolve it (transfer or delete the
repositories). If the `Gitea` itself is gone, the `User` is released
without calling it.

## Status

`Ready` is True once the account exists and matches the spec. While it's
False the reason says why: `GiteaNotFound`, `GiteaNotReady` (the instance
is starting), or `SyncFailed` with the forge's error. `status.tokens` lists
the tokens the operator created and where they were written.
