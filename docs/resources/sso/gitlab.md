# GitLab

Sign in to Gitea or Forgejo with GitLab accounts, on gitlab.com or a
self-managed GitLab, and map GitLab groups to teams. The general setup, and
what anvil does with an `Auth`, is in [Single sign-on](../auth.md).

Use `provider: openidConnect`, which carries GitLab groups. The forge's
built-in `gitlab` provider also works, with
[`customURLs`](oauth2.md#self-managed-gitlab) for a self-managed GitLab,
but sends no groups.

The examples use `https://gitlab.example.com` (or `https://gitlab.com`), a
forge at `https://git.example.com` and an `Auth` named `gitlab`.

## 1. Create the application

In GitLab, create an OAuth application. A group or instance application
(**Admin → Applications** on self-managed) is better than a personal one,
so it doesn't depend on one person's account:

1. **Redirect URI:** `https://git.example.com/user/oauth2/gitlab/callback`.
2. **Confidential:** on.
3. **Scopes:** `openid`, `profile`, `email`.
4. Save, and copy the **Application ID** and **Secret**.

## 2. Groups

GitLab's userinfo response includes a `groups` claim: the full paths of
every group and subgroup the user belongs to (`platform`,
`platform/infra`). Use those paths as `groupTeamMap` keys. Nothing to
configure in GitLab.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic gitlab-oidc \
  --from-literal=client-id=<Application ID> \
  --from-literal=client-secret=<Secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: gitlab
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://gitlab.example.com/.well-known/openid-configuration
  clientID:     {name: gitlab-oidc, key: client-id}
  clientSecret: {name: gitlab-oidc, key: client-secret}
  scopes: [openid, profile, email]
  groupClaimName: groups
  groupTeamMap:
    platform/infra:
      platform: [Developers]
  groupTeamMapRemoval: true
```

## Usernames and access

- `nickname` is the GitLab username, the forge's default `USERNAME`.
- On gitlab.com anyone with an account can authorize the application.
  Keep forge registration closed, or rely on `groupTeamMap` only for
  access to private repositories and leave new accounts with no
  permissions.
