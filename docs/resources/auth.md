# Single sign-on

An `Auth` adds a login source to an instance, so people sign in with your
identity provider instead of (or as well as) a forge password. With an
OpenID Connect provider it can also map the provider's groups to teams.

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: corp-sso              # the login source's name; also in the callback URL
  namespace: git              # the Forge's namespace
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

```sh
kubectl -n git create secret generic forge-oidc \
  --from-literal=client-id=<client ID> \
  --from-literal=client-secret=<client secret>
```

At your identity provider, register a client with the redirect URI:

```
https://<instance host>/user/oauth2/<Auth name>/callback
```

e.g. `https://git.example.com/user/oauth2/corp-sso/callback`. The `Auth`'s
name is also the label on the sign-in button, so pick one people recognise
(`keycloak`, `google`, `corp-sso`). Renaming the `Auth` changes the
redirect URI.

## Provider guides

Pick your identity provider for the client registration, discovery URL,
scopes and group claim it needs:

| Identity provider | `provider` | Groups to teams | Guide |
|-------------------|------------|-----------------|-------|
| Keycloak | `openidConnect` | Yes | [Keycloak](sso/keycloak.md) |
| authentik | `openidConnect` | Yes | [authentik](sso/authentik.md) |
| Zitadel | `openidConnect` | Yes, with an Action | [Zitadel](sso/zitadel.md) |
| Microsoft Entra ID | `openidConnect` | Yes (group object IDs) | [Entra ID](sso/entra-id.md) |
| Google / Google Workspace | `openidConnect` | No | [Google](sso/google.md) |
| Okta | `openidConnect` | Yes | [Okta](sso/okta.md) |
| Auth0 | `openidConnect` | Yes, with an Action | [Auth0](sso/auth0.md) |
| GitLab (gitlab.com or self-managed) | `openidConnect` | Yes (group paths) | [GitLab](sso/gitlab.md) |
| Dex, Authelia, Kanidm, AWS Cognito, another Gitea or Forgejo | `openidConnect` | Yes | [Other OpenID Connect providers](sso/oidc.md) |
| GitHub, Bitbucket, Discord and other OAuth2 sites | `github`, `bitbucket`, … | No | [OAuth2 providers](sso/oauth2.md) |

Anything that publishes an OpenID discovery document works through
`openidConnect`; the guides cover where each provider differs.

## Fields

| Field | What it's for |
|-------|---------------|
| `instance.name` | The `Forge` to add the source to, in the same namespace. |
| `provider` | The forge's provider type: `openidConnect` for any OIDC provider, or one of the [OAuth2 provider names](sso/oauth2.md#provider-names). An unknown name isn't rejected by the `Auth`; the forge logs an error when someone uses the button. An empty provider makes anvil ignore the `Auth`. |
| `clientID`, `clientSecret` | Secret keys holding the client's credentials, in the `Auth`'s namespace. |
| `autoDiscoveryURL` | The provider's full discovery URL, ending in `/.well-known/openid-configuration`. Required for `openidConnect` (and Gitea's `aws-cognito`); the others don't use it. |
| `customURLs` | `authURL`, `tokenURL`, `profileURL`, `emailURL` and `tenant`: point a built-in OAuth2 provider at your own server (GitHub Enterprise, self-managed GitLab, Nextcloud, Mastodon) or pin `azureadv2` to a tenant. See [OAuth2 providers](sso/oauth2.md#custom-urls). |
| `scopes` | Scopes requested at sign-in, on top of the provider's defaults. `openidConnect` adds `openid` if it's missing, so leaving it out requests only `openid`: list `email` and `profile` too. |
| `iconURL` | An image for the sign-in button, instead of the provider's icon. |
| `requiredClaimName`, `requiredClaimValue` | Refuse sign-in unless the token carries this claim, with this value when one is given (a list claim must contain it). E.g. `hd: example.com` for a [Google Workspace domain](sso/google.md). |
| `groupClaimName` | The ID token or userinfo claim listing the user's groups. Required by `adminGroup`, `restrictedGroup` and `groupTeamMap`; leave all four out to turn off group sync. |
| `adminGroup` | Members of this group are made site administrators at each sign-in, and lose the role when they leave it. |
| `restrictedGroup` | Members of this group are made [restricted users](#admin-and-restricted-users) at each sign-in. |
| `groupTeamMap` | Provider group → forge org → teams. Orgs and teams must already exist (create them with an [`Org`](orgs.md)); missing ones are skipped with a warning in the forge's log. |
| `groupTeamMapRemoval` | Also remove people from mapped teams when they're no longer in the group. |
| `externalIDClaim` | The claim that identifies a user instead of `sub`, e.g. `oid` for [Entra ID](sso/entra-id.md#stable-user-ids). Gitea only: on Forgejo the `Auth` reports `Unsupported`. |
| `sshPublicKeyClaim` | A claim holding a list of the user's SSH public keys. At each sign-in, the keys the user got from this source are replaced with the claim's, so people can push over SSH without uploading keys. Keys they added themselves are left alone. |
| `skipLocalTwoFactor` | Don't ask for the forge's own second factor after signing in through this source. See [Two-factor authentication](#two-factor-authentication). |

The `Auth` rejects an `openidConnect` provider without `autoDiscoveryURL`,
`requiredClaimValue` without `requiredClaimName`, and `adminGroup`,
`restrictedGroup` or `groupTeamMap` without `groupClaimName`. Without the
claim the forge would see no groups at all, and `adminGroup` would take the
admin role from everyone who signs in through the source.

### Group claims

The forge reads `groupClaimName` from the ID token and the userinfo response.
It understands a JSON list of strings (`["platform-eng", "sre"]`) or a single
comma-separated string. A claim that's an object, such as Zitadel's role
claim, matches nothing; the [Zitadel guide](sso/zitadel.md#2-groups) shows how
to flatten it. Group names are matched exactly and case-sensitively, so
`groupTeamMap` keys must be the values the provider sends: Keycloak's group
path (`/platform-eng`) if full paths are on, Entra ID's group object IDs,
GitLab's full group path.

Only OpenID Connect providers send groups. The OAuth2 providers (GitHub,
Bitbucket, Discord, …) can sign people in, but group sync does nothing with
them.

## How it's applied

The operator itself doesn't touch `Auth`s: the [anvil](../architecture.md#anvil)
sidecar in the named instance's pod watches them and writes the login source
into the forge's database, matching it by the `Auth`'s name. So:

- Create the `Auth` in the **same namespace** as its `Forge`. With several
  instances in a namespace, each anvil only takes the `Auth`s whose
  `spec.instance.name` names its own. `instance.connection` isn't
  supported: anvil only runs in instances the operator deploys.
- The forge only reads a login source's provider settings (provider, client
  ID, secret, discovery URL, custom URLs, scopes and `externalIDClaim`)
  when it starts. When they change, anvil updates the source and restarts
  the forge pod. `RestartPending` is True until the forge is back with the
  new settings.
- The client Secret is watched: rotating it updates the source and restarts
  the forge.
- Everything else (icon, required claim, group claim, admin and
  restricted groups, team mapping, SSH keys, two-factor) takes effect at each user's
  next sign-in, without a restart.
- Deleting the `Auth` deletes the login source. A source of the same name
  that isn't OAuth2 (one made by hand) is never changed or deleted; the
  `Auth` reports `SourceConflict` instead.
- The `Auth` owns every field above: a value changed in the forge's admin
  UI is put back, and a field left out of the `Auth` is cleared. Settings it
  doesn't have, such as Gitea's full name claim or Forgejo's quota groups,
  are kept when anvil updates the source.

`status.sourceID` is the source's ID in the forge, which a
[`User`](users.md#signing-in-through-a-login-source) can name in
`spec.sourceId` to create an account bound to it in advance.

```console
$ kubectl -n git get auth
NAME       READY   AGE
keycloak   True    3m
```

`kubectl describe auth` shows the conditions; see
[Status conditions](../reference/conditions.md) and
[Troubleshooting](#troubleshooting).

## Teams and group sync

Teams that `groupTeamMap` maps a group to are owned by group sync. An
[`Org`](orgs.md) on the same instance that declares such a team, without an
explicit `memberPolicy`, leaves its membership alone (`Ignore`). Set
`memberPolicy: Additive` to add people from both sources, or `Exact` to have
the `Org` win.

Group sync runs when someone signs in: a person removed from a group at the
provider stays in the team until their next sign-in through this source.

## Admin and restricted users

```yaml
spec:
  groupClaimName: groups
  adminGroup: forge-admins        # site administrators
  restrictedGroup: contractors    # see only what they're added to
```

Both are checked against `groupClaimName` at every sign-in through the
source: people added to `adminGroup` at the provider become site
administrators, and people removed from it lose the role. Restricted users
can't see public or internal repositories and orgs unless they're added to
them, which suits contractors and guests. Leave either out to leave the
flag alone.

Site administrators can do anything in the forge, including changing other
login sources. Keep `adminGroup` small, and make sure only trusted people
can change its membership at the provider.

## Registration and usernames

How accounts are created on first sign-in is set in the forge's `app.ini`,
through [`spec.config`](../gitea/configuration.md), and applies to every
login source:

```yaml
spec:
  config:
  - section: oauth2_client
    settings:
      ENABLE_AUTO_REGISTRATION: "true"   # create the account on first sign-in, no form
      USERNAME: nickname                 # or preferred_username, email, userid
      ACCOUNT_LINKING: auto              # link to an existing account with the same email
      UPDATE_AVATAR: "true"
  - section: service
    settings:
      DISABLE_REGISTRATION: "false"
      ALLOW_ONLY_EXTERNAL_REGISTRATION: "true"   # no sign-up form, SSO only
      SHOW_REGISTRATION_BUTTON: "false"
```

| `oauth2_client` setting | Effect |
|-------------------------|--------|
| `ENABLE_AUTO_REGISTRATION` | `true` creates the account straight away; `false` (the default) shows a form to pick a username or link an existing account. |
| `USERNAME` | Which claim becomes the username: `nickname` (default; for OpenID Connect, the `nickname` claim or else `preferred_username`), `preferred_username`, `email` or `userid` (`sub`, used as is). The forge drops everything from `@` on and replaces characters usernames can't hold, so `alice@corp.example.com` becomes `alice`. Pick a claim every user has: Google, for one, sends neither `nickname` nor `preferred_username`, so it needs `email`. |
| `ACCOUNT_LINKING` | When the username or email is taken: `login` (default) asks the person to sign in to the existing account to link it, `auto` links it without asking, `disabled` refuses. `auto` trusts the provider's email claim; only use it with a provider you control. |
| `OPENID_CONNECT_SCOPES` | Scopes requested from **every** `openidConnect` source. When set, it replaces each `Auth`'s `scopes`; leave it unset. |

`ALLOW_ONLY_EXTERNAL_REGISTRATION: "true"` with
`DISABLE_REGISTRATION: "false"` lets people create accounts only by signing
in through a login source. Anyone your provider lets through gets an
account, so restrict who can sign in at the provider: assign the client to
specific users or groups (each guide says how), or keep registration closed
and create accounts with [`User`](users.md)s.

Changing `spec.config` rolls the forge pod.

## Two-factor authentication

People who sign in through a login source still get the forge's own
second-factor prompt if they've enrolled one. When your provider already
enforces MFA, skip it for this source:

```yaml
spec:
  skipLocalTwoFactor: true
```

Only do this when the provider requires MFA for everyone who can use the
client; otherwise an account with a forge second factor becomes reachable
with the provider's password alone.

## Troubleshooting

| Symptom | Likely cause |
|---------|--------------|
| `Ready` False, `SecretError` | The client Secret or one of its keys is missing from the `Auth`'s namespace. |
| `Ready` False, `SourceConflict` | A non-OAuth2 login source (made by hand) already has this name. Rename the `Auth` or delete the other source; the `Auth` checks again every five minutes. |
| `RestartPending` stays True | The forge pod hasn't come back; check the pod and its events. |
| No sign-in button | The `Auth` is in another namespace, names another instance, or has an empty `provider`. |
| `Ready` False, `Unsupported` | The `Auth` sets something this forge doesn't have, such as `externalIDClaim` on Forgejo. |
| "Sign-In Prohibited" page after signing in at the provider | The token lacks `requiredClaimName`, or its value isn't `requiredClaimValue`. |
| Button errors with `invalid redirect_uri` | The redirect URI at the provider doesn't match `https://<host>/user/oauth2/<Auth name>/callback` exactly, or the forge's `ROOT_URL` (its external URL) has a different host or scheme. |
| Forge log: `Failed to create OpenID Connect Provider` | The discovery URL is wrong or the forge can't reach it. Test from the pod: `kubectl exec <pod> -c gitea -- wget -qO- <autoDiscoveryURL>`. A [NetworkPolicy](../gitea/security.md) may need egress to the provider. |
| TLS error reaching the provider | The provider's certificate isn't signed by a CA the forge trusts. Mount your CA into the forge image or use a publicly trusted certificate. |
| Sign-in works, teams don't change | The group claim is missing or named differently, or the values don't match the `groupTeamMap` keys. Decode an ID token from the provider (most have a token preview) and compare. |
| First sign-in shows a form with an empty username, or fails | The claim chosen by `USERNAME` is missing from the token. Pick one the provider sends (`email` always works when the `email` scope is granted). |
| First sign-in asks to link an existing account | The derived username or email is already taken, e.g. `alice@corp.example.com` and `alice@contractor.example` both become `alice`. That's `ACCOUNT_LINKING: login`; see [Registration and usernames](#registration-and-usernames). |

LDAP login sources aren't supported.
