# Other OpenID Connect providers

Any provider that publishes an OpenID discovery document works with
`provider: openidConnect`. The general setup, and what anvil does with an
`Auth`, is in [Single sign-on](../auth.md). The pattern is always:

1. Register a confidential client using the authorization code flow, with
   redirect URI `https://<forge host>/user/oauth2/<Auth name>/callback`.
2. Find the discovery URL: the issuer followed by
   `/.well-known/openid-configuration`.
3. Find the claim that lists groups, and the scope that adds it.
4. Put the client ID and secret in a Secret, and create the `Auth`.

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: sso
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://<issuer>/.well-known/openid-configuration
  clientID:     {name: sso-oidc, key: client-id}
  clientSecret: {name: sso-oidc, key: client-secret}
  scopes: [openid, email, profile, groups]
  groupClaimName: groups
```

| Provider | Discovery URL | Group claim (scope) |
|----------|---------------|---------------------|
| [Dex](#dex) | `https://dex.example.com/.well-known/openid-configuration` (the issuer, including any path) | `groups` (`groups`) |
| [Authelia](#authelia) | `https://auth.example.com/.well-known/openid-configuration` | `groups` (`groups`) |
| [Kanidm](#kanidm) | `https://idm.example.com/oauth2/openid/<client name>/.well-known/openid-configuration` | `groups` (`groups`) |
| [AWS Cognito](#aws-cognito) | `https://cognito-idp.<region>.amazonaws.com/<user pool ID>/.well-known/openid-configuration` | `cognito:groups` (none) |
| [Gitea or Forgejo](#another-gitea-or-forgejo) | `https://<other forge>/.well-known/openid-configuration` | `groups` (`groups`) |

## Dex

Add a static client to Dex's config:

```yaml
staticClients:
- id: forge
  name: Forge
  secretEnv: FORGE_CLIENT_SECRET
  redirectURIs:
  - https://git.example.com/user/oauth2/dex/callback
```

Dex sends `groups` when the `groups` scope is requested and the upstream
connector supplies them (LDAP, GitHub teams as `org:team`, Google Workspace
groups with a service account, and so on). Dex's issuer can include a path
(`https://sso.example.com/dex`); the discovery URL then is
`https://sso.example.com/dex/.well-known/openid-configuration`.

## Authelia

Register a client under `identity_providers.oidc.clients`:

```yaml
- client_id: forge
  client_name: Forge
  client_secret: '<hashed secret>'
  authorization_policy: two_factor
  redirect_uris:
  - https://git.example.com/user/oauth2/authelia/callback
  scopes: [openid, email, profile, groups]
  token_endpoint_auth_method: client_secret_basic
```

Store the plain secret in the Kubernetes Secret and Authelia's hash of it in
its config. `groups` holds the user's group names.

## Kanidm

```sh
kanidm system oauth2 create forge Forge https://git.example.com
kanidm system oauth2 add-redirect-url forge https://git.example.com/user/oauth2/kanidm/callback
kanidm system oauth2 update-scope-map forge forge_users openid email profile groups
kanidm system oauth2 show-basic-secret forge
```

The client ID is `forge`. Kanidm names groups `name@domain`
(`platform@idm.example.com`); use those as `groupTeamMap` keys. Kanidm
rejects clients without PKCE by default. Forgejo sends PKCE; Gitea
doesn't, so with Gitea run
`kanidm system oauth2 warning-insecure-client-disable-pkce forge`.

## AWS Cognito

Create an app client on the user pool with a client secret, the
authorization code grant, the `openid`, `email` and `profile` scopes, and
the callback URL. Cognito puts the user's pool groups in the ID token's
`cognito:groups` claim with no extra scope: set
`groupClaimName: "cognito:groups"`.

Gitea also has an `aws-cognito` provider name; it behaves the same as
`openidConnect` but Forgejo doesn't have it, so prefer `openidConnect`.

## Another Gitea or Forgejo

A forge can sign people in to another. On the source forge, create an
OAuth2 application (**Site Administration → Applications**, or an
[`OAuthApp`](../oauthapps.md)) with the redirect URI, and leave it
confidential. Requesting the `groups` scope adds a `groups` claim with the
user's organizations and `org:team` pairs, e.g. `hyperspike` and
`hyperspike:platform`.

The built-in `gitea` provider also works, with
[`customURLs`](oauth2.md#provider-names) pointing at the other forge's
`/login/oauth/authorize`, `/login/oauth/access_token` and `/api/v1/user`,
but sends no groups; `openidConnect` is simpler.
