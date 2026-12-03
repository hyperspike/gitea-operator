# Exposing Gitea

A `Gitea` is always reachable in-cluster on the Service `<name>`: HTTP on
port 80 (443 with `spec.tls`) and SSH on port 22. From outside, it's
exposed through an Ingress (the default) or through Gateway API routes, and
SSH optionally through its own LoadBalancer.

The external hostname sets Gitea's `ROOT_URL` (always `https://<host>`),
`DOMAIN` and `SSH_DOMAIN`, so set it even if you reach Gitea some other way:
links in mail, clone URLs and OAuth redirects use it.

## Ingress

```yaml
spec:
  ingress:
    host: git.example.com
    className: nginx            # default
    certificate:                # issue the public certificate
      issuer: letsencrypt-prod  # defaults to spec.certIssuer
      # issuerKind: ClusterIssuer
    annotations:
      nginx.ingress.kubernetes.io/proxy-body-size: "0"   # large pushes and LFS
```

The Ingress `<name>` serves `host` with TLS from the Secret
`<name>-ingress-tls`. With `certificate`, the operator has cert-manager issue
it; without, the Secret is yours to provide, by creating it or through
cert-manager's ingress-shim annotations (`cert-manager.io/cluster-issuer`).
Use one or the other: both would write the same Certificate. Annotations you
add with `kubectl` are kept; the ones in the spec are applied on top.

With `spec.tls`, Gitea serves HTTPS on its Service too, and the operator adds
`nginx.ingress.kubernetes.io/backend-protocol: HTTPS`. Other ingress
controllers need their own equivalent in `annotations`.

## TLS inside the cluster

```yaml
spec:
  tls: true
  certIssuer: selfsigned        # a cert-manager issuer
  certIssuerType: ClusterIssuer # or Issuer, in the Gitea's namespace
```

`spec.tls` gives Gitea a cert-manager Certificate (`<name>`, Secret
`<name>-tls`) for `<name>.<namespace>.svc` and serves HTTPS on port 443 of
its Service, so traffic between the ingress or Gateway and Gitea is
encrypted. Valkey and runners use the same issuer and CA. It's a different
certificate from the public one users see, so a private CA issuer suits it.

## Gateway API

With `spec.gateway` instead of `spec.ingress`, the operator attaches an
`HTTPRoute` (and, with `ssh.enabled`, a `TCPRoute`) to Gateways you already
run, and deletes the Ingress it created.

```yaml
spec:
  gateway:
    host: git.example.com
    parentRefs:
    - name: shared-gateway
      namespace: gateway-system
      sectionName: https        # optional: the HTTPS listener
    certificate:                # optional: issue the listener's certificate
      issuer: letsencrypt-prod  # defaults to spec.certIssuer
    ssh:
      enabled: true
      sectionName: ssh          # the Gateway's TCP listener
      port: 22                  # its port, advertised in clone URLs
```

- **TLS** terminates on the Gateway's listener. Its certificate is the
  Gateway owner's to provide, or set `certificate` to have cert-manager issue
  one into the Secret `<name>-gateway-tls`. Reference that Secret from the
  listener's `certificateRefs`; for a Gateway in another namespace the
  operator adds the `ReferenceGrant` that allows it.
- **Backend TLS.** With `spec.tls`, the operator adds a `BackendTLSPolicy`
  (Gateway API v1.4+) so the Gateway verifies Gitea's certificate against
  its issuer's CA, copied into the ConfigMap `<name>-gateway-ca`. The issuer
  must put a `ca.crt` in its Secrets, as CA issuers do.
- **Cross-namespace Gateways** must allow routes from the Gitea's namespace
  in the listener's `allowedRoutes`.
- **SSH** needs the TCPRoute CRD, in the standard channel from Gateway API
  v1.5 and in the experimental channel before.

The `GatewayReady` condition reports whether the certificate is issued and
the Gateways accepted the routes and the policy. The operator runs without
the Gateway API CRDs; a `Gitea` that sets `spec.gateway` then reports
`GatewayAPIMissing` until they're installed.

`ingress` and `gateway` are mutually exclusive; the API server rejects a
`Gitea` with both.

## SSH

SSH is always served in-cluster on port 22 of the Service `<name>`, which
is enough for runners and in-cluster CI. To expose it outside the cluster,
use a Gateway `TCPRoute` (above) or a LoadBalancer Service:

```yaml
spec:
  externalSSH: true
  sshHostname: ssh.git.example.com   # when SSH isn't on the web hostname
  sshService:
    annotations:
      metallb.universe.tf/loadBalancerIPs: 203.0.113.10
    loadBalancerClass: service.k8s.aws/nlb   # set only at creation
    externalTrafficPolicy: Local             # keep client source IPs
    loadBalancerSourceRanges:
    - 198.51.100.0/24
```

`externalSSH` creates the Service `<name>-ssh` on port 22. `sshHostname` is
what clone URLs show; point its DNS at the LoadBalancer. Gitea listens on
2222 inside the pod, so it runs without privileges.

## OpenShift

The operator detects OpenShift when it starts. Set
`spec.ingress.className: openshift-default` and the router serves the
Ingress as an edge Route with its default certificate: the operator leaves
the Ingress's TLS section out, and, when `spec.tls` is false, adds
`route.openshift.io/termination: edge`. With `spec.tls` true, set that
annotation yourself to `reencrypt` or `passthrough`.

OpenShift support is not yet verified on a real OpenShift cluster.

## Pinning to nodes

Some clusters only have public addresses on some nodes. `nodeSelector`,
`tolerations` and `affinity` place the Gitea pod; see
[Pods and scheduling](pods.md).
