# OAuth2 applications

Gitea and Forgejo are OAuth2 and OpenID Connect providers, so other tools,
such as Argo CD, Grafana, Harbor, Vault or Backstage, can sign their users in
through the forge. An `OAuthApp` registers one of those tools with the forge
and writes its client credentials, and the forge's endpoints, to a Secret
the tool can read. Without it, someone creates the application in the
forge's settings and copies its client secret by hand.

This is the opposite direction to [`Auth`](auth.md), which signs the forge's
own users in through another identity provider.

```yaml
apiVersion: hyperspike.io/v1
kind: OAuthApp
metadata:
  name: argocd
  namespace: argocd
spec:
  instance:
    name: git
    namespace: git
  redirectURIs:
  - https://argocd.example.com/auth/callback
```

The forge's admin account, the one the operator uses, owns the application.
Users see its name, `spec.name` or else the OAuthApp's name, when the forge
asks them to authorize it.

| Field | Default | Effect |
|-------|---------|--------|
| `redirectURIs` | required | Where the forge may send users back after they sign in |
| `name` | `metadata.name` | The application's name in the forge |
| `confidential` | `true` | A confidential client authenticates with its client secret. Set `false` for a CLI or single-page app, which uses PKCE |
| `skipSecondaryAuthorization` | `false` | Signs users in without asking them to authorize the application. Gitea 1.23 and later: Forgejo and older Gitea ignore it |
| `secretName` | `<name>-oauth-client` | The Secret the credentials are written to |
| `secretLabels` | none | Labels put on the Secret, such as `app.kubernetes.io/part-of: argocd`. Kept when the Secret is written again, and removed once the spec drops them; other labels are left alone |

Like the other in-forge resources, `instance` can be a
[`connection`](external.md) to a forge the operator doesn't deploy.

## The Secret

| Key | Value |
|-----|-------|
| `clientID` | The application's client ID |
| `clientSecret` | Its client secret |
| `issuer` | The forge's OpenID Connect issuer, its `ROOT_URL`, such as `https://git.example.com/` |
| `discoveryURL` | `<issuer>/.well-known/openid-configuration` |
| `authorizationURL`, `tokenURL`, `userinfoURL` | The endpoints, for tools that take them one by one instead of discovering them |
| `ca.crt` | The CA that signed the forge's public certificate, when it is a private one (see below) |

The endpoints come from the forge's own discovery document, so they are its
public address, even though the operator reaches the forge in-cluster. The
issuer includes Gitea's trailing slash; tools that compare the issuer
exactly, such as Argo CD, must be given it as written.

`ca.crt` is the `ca.crt` cert-manager wrote with the public certificate the
operator requested through `spec.ingress.certificate` or
`spec.gateway.certificate`. An ACME issuer such as Let's Encrypt writes
none, since that certificate is publicly trusted. For a `connection`, it is
the CA in `caSecretRef`.

The Secret belongs to the OAuthApp: deleting the OAuthApp deletes it, and
the operator won't write to a Secret of that name it didn't create.

## Client secret rotation

The forge shows a client secret only when it creates an application, and
generates a new one every time the application is updated. So:

- **Deleting the Secret** regenerates the client secret. The client ID stays
  the same.
- **Changing the spec** (`redirectURIs`, `name`, `confidential`,
  `skipSecondaryAuthorization`), or editing the application in the forge's
  settings, updates it, which also regenerates the client secret. The new
  one is written to the Secret straight away.
- **Deleting the application in the forge** creates a new one, with a new
  client ID.

A tool that reads its credentials only at start needs restarting after any
of these; one that mounts the Secret as a volume, or watches it, picks the
change up. A ClientSecretRegenerated event on the OAuthApp records each
regeneration.

## Wiring up a tool

### Argo CD

Argo CD reads `$<secret>:<key>` references from Secrets labelled
`app.kubernetes.io/part-of: argocd` in its namespace, so put the OAuthApp in
Argo CD's namespace and label its Secret through `secretLabels`. The
references keep the credentials out of the ConfigMap:

```yaml
apiVersion: hyperspike.io/v1
kind: OAuthApp
metadata:
  name: argocd
  namespace: argocd
spec:
  instance:
    name: git
    namespace: git
  redirectURIs:
  - https://argocd.example.com/auth/callback
  secretLabels:
    app.kubernetes.io/part-of: argocd
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: argocd-cm
  namespace: argocd
data:
  url: https://argocd.example.com
  oidc.config: |
    name: Gitea
    issuer: https://git.example.com/   # the Secret's issuer, as written
    clientID: $argocd-oauth-client:clientID
    clientSecret: $argocd-oauth-client:clientSecret
    requestedScopes: [openid, profile, email, groups]
```

With a private CA, give `oidc.config` the PEM in the Secret's `ca.crt` as
`rootCA`.

### Grafana

```yaml
env:
- name: GF_AUTH_GENERIC_OAUTH_ENABLED
  value: "true"
- name: GF_AUTH_GENERIC_OAUTH_CLIENT_ID
  valueFrom: {secretKeyRef: {name: grafana-oauth-client, key: clientID}}
- name: GF_AUTH_GENERIC_OAUTH_CLIENT_SECRET
  valueFrom: {secretKeyRef: {name: grafana-oauth-client, key: clientSecret}}
- name: GF_AUTH_GENERIC_OAUTH_AUTH_URL
  valueFrom: {secretKeyRef: {name: grafana-oauth-client, key: authorizationURL}}
- name: GF_AUTH_GENERIC_OAUTH_TOKEN_URL
  valueFrom: {secretKeyRef: {name: grafana-oauth-client, key: tokenURL}}
- name: GF_AUTH_GENERIC_OAUTH_API_URL
  valueFrom: {secretKeyRef: {name: grafana-oauth-client, key: userinfoURL}}
- name: GF_AUTH_GENERIC_OAUTH_SCOPES
  value: openid profile email
```

Environment variables are read at start, so restart Grafana after the client
secret is regenerated.

## Status

`status.applicationID`, `status.clientID`, `status.issuer` and
`status.secretName` record the application and where its credentials are.
The `Ready` condition is True once the application exists, matches the spec,
and its credentials are in the Secret; see
[Status conditions](../reference/conditions.md).

```sh
kubectl -n argocd get oauthapps -o wide
```

Deleting the OAuthApp deletes the application from the forge. A Gitea that
is gone, or one that never became ready before the application was created,
doesn't hold up the deletion.
