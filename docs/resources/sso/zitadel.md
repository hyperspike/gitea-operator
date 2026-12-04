# Zitadel

Sign in to Gitea or Forgejo with [Zitadel](https://zitadel.com), and map
project roles to teams. The general setup, and what anvil does with an
`Auth`, is in [Single sign-on](../auth.md).

The examples use a Zitadel instance at `https://auth.example.com` (on
Zitadel Cloud, `https://<instance>.zitadel.cloud`), a forge at
`https://git.example.com` and an `Auth` named `zitadel`.

## 1. Create the application

In the Zitadel console:

1. Create a **Project** (e.g. `Forge`), or use an existing one.
2. In the project, **New → Application**: type **Web**, authentication
   method **Code** (client secret, Basic).
3. **Redirect URIs:** `https://git.example.com/user/oauth2/zitadel/callback`.
4. Create it and copy the **Client ID** and **Client Secret** (the secret
   is shown once).
5. In the application's **Token Settings**, turn on **User Info inside ID
   Token** and **User roles inside ID Token**.

## 2. Groups

Zitadel puts project roles in the claim
`urn:zitadel:iam:org:project:roles`, as an **object** keyed by role. The
forge only reads [lists or comma-separated strings](../auth.md#group-claims),
so map that object to a plain `groups` list with an Action.

1. In the project's **Roles**, add roles (e.g. `platform-eng`, `sre`) and
   grant them to users under **Authorizations**. In the project's general
   settings, turn on **Assert Roles on Authentication**.
2. Under **Actions**, create an action named `groupsClaim`:

   ```js
   function groupsClaim(ctx, api) {
     if (ctx.v1.user.grants == undefined || ctx.v1.user.grants.count == 0) {
       return;
     }
     let groups = [];
     ctx.v1.user.grants.grants.forEach(grant => {
       grant.roles.forEach(role => groups.push(role));
     });
     api.v1.claims.setClaim('groups', groups);
   }
   ```

   The function's name must match the action's name. This collects roles
   from every project the user has grants in; compare `grant.projectId`
   to keep only the forge's project.
3. Under **Flows**, choose **Complement Token** and add the action to the
   **Pre Userinfo creation** and **Pre access token creation** triggers.

This is the Actions v1 API. Zitadel is moving to Actions v2, where the
same result comes from a webhook *target* on the `preuserinfo` function
that returns `{"append_claims": [{"key": "groups", "value": [...]}]}`.
Use whichever your Zitadel version offers.

Without the Action, sign-in still works; leave `groupClaimName` and
`groupTeamMap` out.

## 3. Create the Secret and the Auth

```sh
kubectl -n git create secret generic zitadel-oidc \
  --from-literal=client-id=<Client ID> \
  --from-literal=client-secret=<Client Secret>
```

```yaml
apiVersion: hyperspike.io/v1
kind: Auth
metadata:
  name: zitadel
  namespace: git
spec:
  instance:
    name: gitea
  provider: openidConnect
  autoDiscoveryURL: https://auth.example.com/.well-known/openid-configuration
  clientID:     {name: zitadel-oidc, key: client-id}
  clientSecret: {name: zitadel-oidc, key: client-secret}
  scopes: [openid, email, profile]
  groupClaimName: groups
  groupTeamMap:
    platform-eng:
      platform: [Developers]
  groupTeamMapRemoval: true
```

The discovery URL is the instance's, not the project's or the
organization's.

## Usernames and access

- Zitadel's `preferred_username` is the login name, often
  `alice@corp.auth.example.com`; the forge's default
  [`USERNAME`](../auth.md#registration-and-usernames) falls back to it and
  keeps the part before `@`.
- To let in only users with a role in the project, turn on **Check
  authorization on Authentication** in the project's settings.

## Checking the token

The console's application page has a token preview; or sign in once and
decode the ID token: it should contain `"groups": ["platform-eng", …]`
alongside the `urn:zitadel:iam:org:project:roles` object.
