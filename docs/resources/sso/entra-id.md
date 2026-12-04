# Microsoft Entra ID

Sign in to Gitea or Forgejo with Microsoft Entra ID (formerly Azure AD), and
map Entra groups to teams. The general setup, and what anvil does with an
`Auth`, is in [Single sign-on](../auth.md).

Use `provider: openidConnect` with your tenant's discovery URL: it pins
the tenant and carries groups. The forge's built-in `azureadv2` provider
sends no groups, and without
[`customURLs.tenant`](oauth2.md#entra-id-with-azureadv2) lets **any**
Entra work or school account sign in. `azuread` and `microsoftonline` are
older endpoints; don't use them.

The examples use tenant ID `00000000-0000-0000-0000-000000000000`, a forge
at `https://git.example.com` and an `Auth` named `entra`.

## 1. Register the application

In the Microsoft Entra admin center, **Identity → Applications → App
registrations → New registration**:

1. **Name:** `Forge`. **Supported account types:** Accounts in this
   organizational directory only (single tenant).
2. **Redirect URI:** platform **Web**,
   `https://git.example.com/user/oauth2/entra/callback`.
3. Register, then note the **Application (client) ID** and the **Directory
   (tenant) ID** from the Overview page.
4. **Certificates & secrets → New client secret.** Copy the secret's
   **Value** (not its ID). Client secrets expire, after 24 months at most:
   rotate it by updating the Kubernetes Secret, which anvil
   [applies](../auth.md#how-its-applied) and restarts the forge for.
5. **Token configuration → Add optional claim → ID:** add `email` and
   `preferred_username`.
6. **API permissions:** the default `User.Read` delegated permission is
   enough. Add `email` and `profile` (Microsoft Graph, delegated) if
   they're not there, and grant admin consent.

## 2. Groups

1. **Token configuration → Add groups claim.** Choose **Security groups**,
   or better **Groups assigned to the application**, and for the **ID**
   token type pick **Group ID**.
2. With "Groups assigned to the application", assign the groups under
   **Enterprise applications → Forge → Users and groups**.

The claim is `groups`, and holds group **object IDs** (GUIDs), not names.
Use the object IDs as `groupTeamMap` keys; the group's Overview page shows
its object ID. `sAMAccountName` or other names are only available for groups
synced from on-premises Active Directory.

When a user is in more than 200 groups, Entra leaves the `groups` claim out
of the token (the *groups overage* case), and the forge sees no groups.
"Groups assigned to the application" avoids that by sending only the
assigned groups. App roles (**App roles**, assigned per user or group,
sent in the `roles` claim with their value) are another way round it: set
`groupClaimName: roles` and map role values.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic entra-oidc \
  --from-literal=client-id=<Application (client) ID> \
  --from-literal=client-secret=<client secret Value>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: entra
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0/.well-known/openid-configuration
  clientID:     {name: entra-oidc, key: client-id}
  clientSecret: {name: entra-oidc, key: client-secret}
  scopes: [openid, email, profile]
  groupClaimName: groups
  groupTeamMap:
    3f2a8c1e-1111-2222-3333-444455556666:   # Platform Engineering's object ID
      platform: [Developers]
  groupTeamMapRemoval: true
```

Use the tenant ID (or a verified domain) in the discovery URL, not
`common` or `organizations`. Sovereign clouds use their own host, e.g.
`login.microsoftonline.us` for US Government.

## Stable user IDs

Entra's `sub` claim is unique per application: registering a new app
(or moving to a new one) gives every user a new `sub`, and the forge would
treat them as new people. On Gitea, key accounts on the object ID instead,
which stays the same across applications:

```yaml
spec:
  externalIDClaim: oid
```

Set it before anyone signs in: existing links are stored under the old
ID. Forgejo doesn't have this setting, and reports the `Auth` as
`Unsupported` if it's set.

## Admins

Map an Entra group to site administrators by its object ID:

```yaml
spec:
  groupClaimName: groups
  adminGroup: 9a7b5c3d-1111-2222-3333-444455556666   # Forge Admins
```

## Usernames and access

- `preferred_username` is the user's UPN (`alice@corp.example.com`); the
  forge's default [`USERNAME`](../auth.md#registration-and-usernames)
  falls back to it and keeps the part before `@`, giving `alice`. Users
  from two domains with the same local part collide; the second is asked
  to link accounts.
- To let in only some users, open **Enterprise applications → Forge →
  Properties**, set **Assignment required?** to Yes, and assign users or
  groups.
- Entra's `email` claim isn't verified by Entra for every account type.
  Don't use `ACCOUNT_LINKING: auto` unless you control every account in the
  tenant.

## Checking the token

Sign in once, then paste the ID token into [jwt.ms](https://jwt.ms) (or
use the **Token configuration** preview) and check for
`"groups": ["3f2a8c1e-…"]`. A `_claim_names` entry instead of `groups`
means the overage case above.
