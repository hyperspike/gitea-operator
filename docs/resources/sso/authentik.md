# authentik

Sign in to Gitea or Forgejo with [authentik](https://goauthentik.io), and
map authentik groups to teams. The general setup, and what anvil does with
an `Auth`, is in [Single sign-on](../auth.md).

The examples use authentik at `https://auth.example.com`, an application
slug `forge`, a forge at `https://git.example.com` and an `Auth` named
`authentik`.

## 1. Create the provider and application

In the authentik admin interface, **Applications → Applications → Create
with provider** (or create the provider and application separately):

1. **Application:** name `Forge`, slug `forge`. The slug is part of the
   discovery URL.
2. **Provider type:** OAuth2/OpenID Provider.
3. **Authorization flow:** the default explicit or implicit consent flow.
4. **Client type:** Confidential. Note the **Client ID** and **Client
   Secret**.
5. **Redirect URIs:** Strict, `https://git.example.com/user/oauth2/authentik/callback`.
   On authentik 2026.5 and later, mark it as an Authorization redirect URI.
6. **Signing Key:** pick a certificate, e.g. `authentik Self-signed
   Certificate`, so tokens are signed with RS256.
7. **Scopes:** keep the defaults (`openid`, `email`, `profile`).

## 2. Groups

authentik's default `profile` scope mapping already adds a `groups` claim,
a list of the user's group names. Nothing more is needed unless you want a
different claim: then add a **Scope Mapping** (Customization → Property
Mappings) with your own expression, add it to the provider's scopes, and
request its scope name in the `Auth`.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic authentik-oidc \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<Client Secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: authentik
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://auth.example.com/application/o/forge/.well-known/openid-configuration
  clientID:     {name: authentik-oidc, key: client-id}
  clientSecret: {name: authentik-oidc, key: client-secret}
  scopes: [openid, email, profile]
  groupClaimName: groups
  groupTeamMap:
    platform-eng:
      platform: [Developers]
  groupTeamMapRemoval: true
```

The discovery URL is per application: `/application/o/<slug>/.well-known/openid-configuration`.
The **OpenID Configuration URL** on the provider's page shows it.

## Usernames and access

- The forge's default [`USERNAME`](../auth.md#registration-and-usernames)
  (`nickname`) gives the authentik username.
- Restrict who can sign in with **policy bindings** on the application
  (e.g. bind a group). Unbound applications are open to every authentik
  user.

## Checking the token

After a sign-in, **Events → Logs** has a *Token issued* event (or open the
provider's **Preview** tab and pick a user): its ID token should contain
`"groups": ["platform-eng", …]`.
