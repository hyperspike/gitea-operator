# Okta

Sign in to Gitea or Forgejo with Okta (Workforce Identity), and map Okta
groups to teams. The general setup, and what anvil does with an `Auth`, is
in [Single sign-on](../auth.md).

The examples use the Okta org `https://corp.okta.com`, a forge at
`https://git.example.com` and an `Auth` named `okta`.

## 1. Create the app integration

In the Okta admin console, **Applications → Create App Integration**:

1. **Sign-in method:** OIDC – OpenID Connect. **Application type:** Web
   Application.
2. **Grant type:** Authorization Code.
3. **Sign-in redirect URIs:** `https://git.example.com/user/oauth2/okta/callback`.
4. **Assignments:** limit access to selected groups, or allow everyone.
   Only assigned users can sign in.
5. Save, and copy the **Client ID** and **Client secret** from the
   **General** tab.

## 2. Groups

Okta has two kinds of authorization server, with different places for the
groups claim:

- **Org authorization server** (discovery at
  `https://corp.okta.com/.well-known/openid-configuration`): on the app's
  **Sign On** tab, edit **OpenID Connect ID Token** and set **Groups claim
  type** to Filter, **Groups claim filter** to `groups` *Matches regex*
  `.*` (or a narrower pattern). Request the `groups` scope.
- **Custom authorization server** such as `default` (discovery at
  `https://corp.okta.com/oauth2/default/.well-known/openid-configuration`,
  needs the API Access Management feature): **Security → API →
  Authorization Servers → default → Claims → Add Claim**: name `groups`,
  include in **ID Token** (Always), value type Groups, filter *Matches
  regex* `.*`. Add a `groups` scope under **Scopes** if the claim is tied to
  one.

The claim holds group names.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic okta-oidc \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<Client secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: okta
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://corp.okta.com/.well-known/openid-configuration
  clientID:     {name: okta-oidc, key: client-id}
  clientSecret: {name: okta-oidc, key: client-secret}
  scopes: [openid, email, profile, groups]
  groupClaimName: groups
  groupTeamMap:
    platform-eng:
      platform: [Developers]
  groupTeamMapRemoval: true
```

## Usernames and access

- Okta's `preferred_username` is the Okta login, usually an email address;
  the forge's default [`USERNAME`](../auth.md#registration-and-usernames)
  falls back to it and keeps the part before `@`.
- Access is controlled by the app's assignments; unassigned users are
  refused by Okta before they reach the forge.

## Checking the token

On a custom authorization server, **Token Preview** shows the ID token for
a user and scopes. On the org server, sign in once and decode the ID token.
