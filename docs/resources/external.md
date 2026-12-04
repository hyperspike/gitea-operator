# External instances

`User`, `Org`, `Repo`, `MigrateRepo`, `Runner` and `OAuthApp` can manage a Gitea or
Forgejo the operator doesn't deploy, such as one outside the cluster or
installed some other way. In place of a `Forge` by name, their `instance`
holds a `connection`: the forge's URL and a Secret with a site
administrator's access token.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: corp-git-admin
  namespace: platform
stringData:
  token: <access token>
---
apiVersion: hyperspike.io/v1
kind: Org
metadata:
  name: platform
  namespace: platform
spec:
  instance:
    connection:
      url: https://git.example.com
      tokenSecretRef:
        name: corp-git-admin
        key: token
      # caSecretRef:              # only for a privately signed certificate
      #   name: corp-git-ca
      #   key: ca.crt
```

A `Repo` takes its instance from its owner, so a repository in this org
needs nothing more. A `Runner` takes a connection in `spec.instance` to
register instance-wide; a `Runner` with `spec.org` uses the org's.

- **Secrets** are read from the namespace of the resource holding the
  connection. Each resource that connects needs its own copy, or put them
  in one namespace.
- **The token** belongs to a site administrator: the operator creates
  users, acts as them through the `Sudo` header for their Actions secrets,
  and mints runner registration tokens. Give it the `write:admin`,
  `write:organization`, `write:repository` and `write:user` scopes, or
  `all`. The token Secret is watched, so rotating the token in place
  applies at once.
- **Reachability.** The operator must reach the URL. A `Runner`'s pods
  register at the same URL, so it must work from them too. While the forge
  can't be reached, or the CA Secret is missing, `Ready` is False with the
  error and the operator retries with backoff.
- **Deleting the token Secret** counts as the forge going away, as deleting
  a `Forge` does: `Ready` is False with `GiteaNotFound` until the Secret is
  back, and a resource deleted meanwhile is released without removing what
  it made in the forge. That keeps a namespace being deleted, which takes
  the Secret with it, from being held by the resources' finalizers.

## What isn't available

Features that run inside the forge's pod, through the operator's anvil
sidecar, need a `Forge` the operator deploys, and the API rejects a
connection for them:

- `Auth` login sources.
- `Backup`s.

An `Org` without `spec.website` doesn't default it from the instance's
ingress host, since there is no `Forge` resource to read it from.

## Runners without an API token

A `Runner` with a connection holds a site-admin token in its namespace. To
run runners for a forge in another cluster without one, use
[`spec.remote`](runners.md#remote-runners) and a registration token
instead.
