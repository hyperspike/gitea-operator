# Keycloak

Sign in to Gitea or Forgejo with a Keycloak realm, and map Keycloak groups
to teams. The general setup, and what anvil does with an `Auth`, is in
[Single sign-on](../auth.md).

The examples use realm `corp` at `https://sso.example.com`, a forge at
`https://git.example.com` and an `Auth` named `keycloak`.

## 1. Create the client

In the Keycloak admin console, in your realm, go to **Clients → Create
client**:

1. **Client type:** OpenID Connect. **Client ID:** `forge` (any name).
2. **Client authentication:** On. **Authentication flow:** Standard flow
   only. Turn off Direct access grants.
3. **Valid redirect URIs:** `https://git.example.com/user/oauth2/keycloak/callback`.
   **Web origins:** `https://git.example.com`.
4. Save, then copy the secret from the **Credentials** tab.

## 2. Send groups in the token

Keycloak doesn't send group membership by default. Add a client scope that
does:

1. **Client scopes → Create client scope.** Name: `groups`, type: None,
   protocol: OpenID Connect, **Include in token scope:** On.
2. In the new scope, **Mappers → Configure a new mapper → Group Membership**:
   - **Token Claim Name:** `groups`
   - **Full group path:** Off, so the claim holds `platform-eng` rather than
     `/platform-eng`. Leave it on if group names repeat under different
     parents, and use the full paths as `groupTeamMap` keys.
   - **Add to ID token** and **Add to userinfo:** On.
3. **Clients → forge → Client scopes → Add client scope**, choose `groups`,
   and add it as **Optional**. The `Auth` requests it by name.

To send client roles instead of groups, use a **User Client Role** mapper
with Token Claim Name `groups` and Multivalued on, in the same scope.

To hand out SSH keys from Keycloak, store them in a multivalued user
attribute (e.g. `sshPublicKey`), add a **User Attribute** mapper with
Multivalued and **Add to userinfo** on and Token Claim Name `ssh_keys`, and
set `sshPublicKeyClaim: ssh_keys` on the `Auth`.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic keycloak-oidc \
  --from-literal=client-id=forge \
  --from-literal=client-secret=<secret from the Credentials tab>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: keycloak
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://sso.example.com/realms/corp/.well-known/openid-configuration
  clientID:     {name: keycloak-oidc, key: client-id}
  clientSecret: {name: keycloak-oidc, key: client-secret}
  scopes: [openid, email, profile, groups]
  groupClaimName: groups
  groupTeamMap:
    platform-eng:
      platform: [Developers]
  groupTeamMapRemoval: true
  adminGroup: forge-admins        # site administrators, kept in sync at sign-in
```

Keycloak before version 17, and newer servers started with
`--http-relative-path=/auth`, serve realms under `/auth`:
`https://sso.example.com/auth/realms/corp/.well-known/openid-configuration`.
Open the discovery URL in a browser to check it.

## Usernames and access

- The forge's default [`USERNAME`](../auth.md#registration-and-usernames)
  (`nickname`) falls back to `preferred_username`, the Keycloak username,
  so names carry over. With "Email as username" on in the realm, the forge
  keeps the part before `@`.
- Mark emails as verified in Keycloak (or require verification) before
  using `ACCOUNT_LINKING: auto`.
- Everyone in the realm can sign in by default. To limit it, add a
  realm or client role check in an authentication flow, or keep forge
  registration closed and create accounts with [`User`](../users.md)s.

## Checking the token

**Clients → forge → Client scopes → Evaluate**, pick a user, add the
`groups` scope, and look at **Generated ID token**: it should contain
`"groups": ["platform-eng", …]`.
