# Single sign-on

An `Auth` adds an OpenID Connect login source to an instance, so people sign
in with your identity provider (Keycloak, Dex, Authentik, Okta, Entra ID,
Google and so on), and can map the provider's groups to teams.

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: corp-sso              # the login source's name; also in the callback URL
  namespace: git              # the Gitea's namespace
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://sso.example.com/realms/corp/.well-known/openid-configuration
  clientID:     {name: forge-oidc, key: client-id}
  clientSecret: {name: forge-oidc, key: client-secret}
  scopes: [openid, email, profile, groups]
  groupClaimName: groups
  groupTeamMap:
    platform-eng:             # the provider's group
      platform: [Developers]  # forge org: teams
    sre:
      platform: [Developers, Owners]
  groupTeamMapRemoval: true   # also remove people from mapped teams when they leave the group
```

At your identity provider, register a client with the redirect URI:

```
https://<instance host>/user/oauth2/<Auth name>/callback
```

e.g. `https://git.example.com/user/oauth2/corp-sso/callback`.

## How it's applied

The operator itself doesn't touch `Auth`s: the [anvil](../architecture.md#anvil)
sidecar in the named instance's pod watches them and writes the login source
into the forge's database, matching it by the `Auth`'s name. So:

- Create the `Auth` in the **same namespace** as its `Gitea`. With several
  instances in a namespace, each anvil only takes the `Auth`s whose
  `spec.instance.name` names its own.
- The forge only reads a login source's provider settings (client ID,
  secret, discovery URL, scopes) when it starts. When they change, anvil
  updates the source and restarts the forge pod. `RestartPending` is True
  until the forge is back with the new settings.
- The client Secret is watched: rotating it updates the source and restarts
  the forge.
- Group mapping changes take effect at each user's next sign-in, without a
  restart.
- Deleting the `Auth` deletes the login source.

`status.sourceID` is the source's ID in the forge, which a
[`User`](users.md#signing-in-through-a-login-source) can name in
`spec.sourceId` to create an account bound to it in advance.

## Teams and group sync

Teams that `groupTeamMap` maps a group to are owned by group sync. An
[`Org`](orgs.md) on the same instance that declares such a team, without an
explicit `memberPolicy`, leaves its membership alone (`Ignore`). Set
`memberPolicy: Additive` to add people from both sources, or `Exact` to have
the `Org` win.

## Other settings

Settings the `Auth` doesn't model, such as automatic registration or
restricting sign-in to SSO, are `app.ini` settings set through
[`spec.config`](../gitea/configuration.md):

```yaml
spec:
  config:
  - section: oauth2_client
    settings:
      ENABLE_AUTO_REGISTRATION: "true"
      ACCOUNT_LINKING: auto
      USERNAME: preferred_username
  - section: service
    settings:
      DISABLE_REGISTRATION: "true"
      ALLOW_ONLY_EXTERNAL_REGISTRATION: "true"
```

LDAP login sources aren't supported.
