# OAuth2 providers

Besides OpenID Connect, Gitea and Forgejo can sign people in with a number
of OAuth2 sites through built-in provider types. They only sign people in:
none of them send groups, so `groupTeamMap`, `adminGroup` and
`restrictedGroup` do nothing with them. The general setup is in
[Single sign-on](../auth.md).

Where the site also speaks OpenID Connect, `openidConnect` is usually the
better choice because it brings group claims: [GitLab](gitlab.md),
[Google](google.md), [Entra ID](entra-id.md),
[another Gitea or Forgejo](oidc.md#another-gitea-or-forgejo).

## Provider names

| `provider` | Signs in with | `customURLs` |
|------------|---------------|--------------|
| `openidConnect` | Any OpenID Connect provider (uses `autoDiscoveryURL`) | – |
| `github` | github.com, or GitHub Enterprise Server | `authURL`, `tokenURL`, `profileURL`, `emailURL` (optional) |
| `gitlab` | gitlab.com, or a self-managed GitLab | `authURL`, `tokenURL`, `profileURL` (optional) |
| `gitea` | gitea.com, or another Gitea/Forgejo | `authURL`, `tokenURL`, `profileURL` (needed for anything but gitea.com) |
| `nextcloud` | Your Nextcloud | `authURL`, `tokenURL`, `profileURL` (needed) |
| `mastodon` | A Mastodon instance | `authURL`: the instance URL (defaults to mastodon.social) |
| `azureadv2` | Entra ID | `tenant` (needed: without it any tenant's accounts can sign in) |
| `azuread`, `microsoftonline` | Older Microsoft endpoints | Avoid; use [`openidConnect`](entra-id.md). |
| `bitbucket`, `discord`, `dropbox`, `facebook`, `twitter`, `yandex` | Those sites | – |
| `gplus` | Google | – (prefer [`openidConnect`](google.md)) |
| `aws-cognito` | Cognito, Gitea only | – (prefer [`openidConnect`](oidc.md#aws-cognito)) |

The names are case-sensitive, and an unknown name isn't rejected by the
`Auth`: the forge logs an error when someone uses the button. Gitea and
Forgejo share them, except `aws-cognito`, which only Gitea has.

For these types leave out `autoDiscoveryURL` and `groupClaimName`. Leaving
out `scopes` requests the provider's defaults; list scopes to add more.

## GitHub

1. On GitHub, **Settings → Developer settings → OAuth Apps → New OAuth
   App** (under an organization's settings to own it as the org).
2. **Homepage URL:** `https://git.example.com`. **Authorization callback
   URL:** `https://git.example.com/user/oauth2/github/callback`. An OAuth
   App has one callback URL.
3. Copy the **Client ID** and generate a **client secret**.

```sh
kubectl -n git create secret generic github-oauth \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<client secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: github
  namespace: git
spec:
  instance:
    name: gitea
  provider: github
  clientID:     {name: github-oauth, key: client-id}
  clientSecret: {name: github-oauth, key: client-secret}
```

The forge adds the `user:email` scope itself when automatic registration
is on. The username is the GitHub login.

A GitHub App's OAuth credentials work too, with its callback URL set the
same way.

## Custom URLs

`customURLs` points a built-in provider at a server other than its public
default. A change restarts the forge.

### GitHub Enterprise Server

```yaml
spec:
  provider: github
  customURLs:
    authURL: https://github.example.com/login/oauth/authorize
    tokenURL: https://github.example.com/login/oauth/access_token
    profileURL: https://github.example.com/api/v3/user
    emailURL: https://github.example.com/api/v3/user/emails
```

### Self-managed GitLab

```yaml
spec:
  provider: gitlab
  customURLs:
    authURL: https://gitlab.example.com/oauth/authorize
    tokenURL: https://gitlab.example.com/oauth/token
    profileURL: https://gitlab.example.com/api/v4/user
```

[`openidConnect`](gitlab.md) does the same with one discovery URL, and adds
GitLab groups.

### Nextcloud

```yaml
spec:
  provider: nextcloud
  customURLs:
    authURL: https://cloud.example.com/apps/oauth2/authorize
    tokenURL: https://cloud.example.com/apps/oauth2/api/v1/token
    profileURL: https://cloud.example.com/ocs/v2.php/cloud/user?format=json
```

Create the client in Nextcloud under **Administration settings → Security
→ OAuth 2.0 clients**, with the forge's callback URL.

### Mastodon

```yaml
spec:
  provider: mastodon
  customURLs:
    authURL: https://mastodon.example
```

### Entra ID with azureadv2

```yaml
spec:
  provider: azureadv2
  customURLs:
    tenant: 00000000-0000-0000-0000-000000000000   # or a verified domain
```

Without `tenant`, `azureadv2` uses the `organizations` endpoint and anyone
with an Entra work or school account in **any** tenant can sign in. Prefer
[`openidConnect`](entra-id.md), which also carries groups.

Each provider uses only the URLs listed for it in the
[table](#provider-names); others are ignored.

## Who can sign in

Anyone with an account on a public site (github.com, gitlab.com, Discord,
…) can use the button. Before you turn on registration through them
(`ALLOW_ONLY_EXTERNAL_REGISTRATION`, see
[Registration and usernames](../auth.md#registration-and-usernames)),
decide whether that's acceptable. To let only your people in, keep
registration closed and have existing users link their accounts (the
default `ACCOUNT_LINKING: login`), or put an OpenID Connect provider such as
[Dex](oidc.md#dex) or [Keycloak](keycloak.md) in front, which can restrict
by GitHub organization or team and send them as groups.

`requiredClaimName` works with OAuth2 providers too: the claim is looked
up in the profile the provider returns (for GitHub, the `/user` response).

## Other sites

The rest follow the same pattern: create an OAuth application on the site,
set its callback URL to `https://<forge host>/user/oauth2/<Auth name>/callback`,
and create an `Auth` with the provider name. Bitbucket calls the client ID
the *Key*; Discord's is the *Client ID* under **OAuth2** in the Developer
Portal.
