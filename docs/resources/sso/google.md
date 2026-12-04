# Google and Google Workspace

Sign in to Gitea or Forgejo with Google accounts. The general setup, and
what anvil does with an `Auth`, is in [Single sign-on](../auth.md).

Google doesn't send group membership in its tokens, so `groupTeamMap`
can't be used: manage teams with [`Org`](../orgs.md)s instead.

Use `provider: openidConnect`. The forge's `gplus` provider works too, but
`openidConnect` with discovery is the one the operator's other guides use
and sends the `hd` claim.

The examples use a forge at `https://git.example.com` and an `Auth` named
`google`.

## 1. Create the OAuth client

In the [Google Cloud console](https://console.cloud.google.com), in a
project owned by your Workspace organization:

1. **Google Auth Platform → Branding** (formerly *OAuth consent screen*):
   set the app name and support email.
2. **Audience:** choose **Internal**. Only accounts in your Workspace
   organization can then sign in. **External** lets any Google account
   sign in; restrict it with `requiredClaimName: hd` (below).
3. **Clients → Create client:** type **Web application**.
   **Authorized redirect URIs:** `https://git.example.com/user/oauth2/google/callback`.
4. Copy the **Client ID** and **Client secret**.

## 2. Create the Secret and the Auth

```sh
kubectl -n git create secret generic google-oidc \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<Client secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: google
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://accounts.google.com/.well-known/openid-configuration
  clientID:     {name: google-oidc, key: client-id}
  clientSecret: {name: google-oidc, key: client-secret}
  scopes: [openid, email, profile]
  requiredClaimName: hd            # the Workspace (hosted) domain
  requiredClaimValue: example.com
```

`hd` is only present for Workspace accounts, so with `requiredClaimName: hd`
personal Gmail accounts are refused, and `requiredClaimValue` limits
sign-in to one Workspace domain. Keep it even with an **Internal**
audience; it costs nothing and guards against the audience being changed.

## Usernames and access

- Google sends no `preferred_username` or `nickname`, so the default
  username is empty. Set `USERNAME: email` under
  [`oauth2_client`](../auth.md#registration-and-usernames) to use the part
  of the address before `@`.
- With an **External** audience and no `requiredClaimName`, don't turn
  on `ALLOW_ONLY_EXTERNAL_REGISTRATION` with open registration: any Google
  user could create an account. Keep registration closed and create
  accounts with [`User`](../users.md)s, or let existing users link their
  Google account (the default `ACCOUNT_LINKING: login`).
- Without the `hd` requirement, a Google account can carry any email
  address its owner verified, including one on your domain. Use
  `ACCOUNT_LINKING: auto` only with an **Internal** audience or the `hd`
  requirement.

## Groups through another provider

If you need Google Workspace groups as teams, sign people in through a
provider that reads them and sends a groups claim, such as
[Keycloak](keycloak.md) or [Dex](oidc.md#dex) with Google as their upstream,
and point the `Auth` at that provider.
