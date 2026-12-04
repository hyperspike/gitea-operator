# Auth0

Sign in to Gitea or Forgejo with Auth0, and map Auth0 roles to teams. The
general setup, and what anvil does with an `Auth`, is in
[Single sign-on](../auth.md).

The examples use the Auth0 tenant `corp.us.auth0.com`, a forge at
`https://git.example.com` and an `Auth` named `auth0`.

## 1. Create the application

In the Auth0 dashboard, **Applications → Applications → Create
Application**:

1. Type **Regular Web Applications**.
2. In **Settings**, set **Allowed Callback URLs** to
   `https://git.example.com/user/oauth2/auth0/callback`.
3. Copy the **Domain**, **Client ID** and **Client Secret**.
4. Under **Connections**, enable only the connections (database, social,
   enterprise) whose users may sign in.

## 2. Groups

Auth0 sends no group claim by default. Assign **roles** to users
(**User Management → Roles**) and add them to the ID token with a
post-login Action (**Actions → Library → Create Action**, trigger *Login /
Post Login*):

```js
exports.onExecutePostLogin = async (event, api) => {
  const roles = event.authorization?.roles ?? [];
  api.idToken.setCustomClaim('https://git.example.com/groups', roles);
};
```

Deploy it and add it to the **Login** flow (**Actions → Triggers →
post-login**). Auth0 recommends namespaced custom claims (a URL you
own); the claim name is whatever you put in `groupClaimName`.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic auth0-oidc \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<Client Secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: auth0
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://corp.us.auth0.com/.well-known/openid-configuration
  clientID:     {name: auth0-oidc, key: client-id}
  clientSecret: {name: auth0-oidc, key: client-secret}
  scopes: [openid, email, profile]
  groupClaimName: https://git.example.com/groups
  groupTeamMap:
    platform-eng:
      platform: [Developers]
  groupTeamMapRemoval: true
```

With a custom domain, use it in the discovery URL
(`https://login.example.com/.well-known/openid-configuration`).

## Usernames and access

- Auth0 sends `nickname` (the part of the email before `@` for database
  users), which is the forge's default `USERNAME`.
- To refuse sign-in to users without a role, call
  `api.access.deny('…')` in the same Action when `roles` is empty.
- Social connections don't always verify email addresses; check
  `email_verified` before using `ACCOUNT_LINKING: auto`.
