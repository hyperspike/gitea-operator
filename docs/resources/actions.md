# Actions secrets and variables

`Repo`, `Org` and `User` each take `spec.actions`, which sets the Actions
secrets and variables for that repository, every repository in the org, or
the user's own repositories:

```yaml
spec:
  actions:
    secrets:
    - name: REGISTRY_TOKEN
      secretKeyRef: {name: registry, key: token}
    variables:
    - name: REGISTRY
      value: ghcr.io/example
```

Workflows read them as `${{ secrets.REGISTRY_TOKEN }}` and
`${{ vars.REGISTRY }}`.

- **Secrets** come from a key of a Kubernetes Secret in the same namespace.
  The forge never returns a secret's value, so the operator can't compare
  it: it records which version of the Kubernetes Secret it wrote from, and
  writes the value again whenever that Secret changes. Referenced Secrets
  are watched.
- **Variables** take their value from the spec. The forge doesn't accept an
  empty value.
- **Names** are letters, digits and underscores, not starting with a digit,
  `GITEA_` or `GITHUB_`.
- **Removal.** Secrets the operator wrote and variables it created are
  removed when the spec drops them. A variable that already existed is
  updated to the spec's value but left in place when dropped. Secrets and
  variables created in the web UI aren't touched.

The Actions secrets and variables API needs Gitea 1.22 or later; every
supported Forgejo has it.

`status.actions` records what the operator created.
