# Actions runners

A `Runner` runs [act_runner](https://gitea.com/gitea/act_runner) pods
registered to an org, so the org's repositories can run Actions workflows.

```yaml
apiVersion: hyperspike.io/v1
kind: Runner
metadata:
  name: platform-runners
  namespace: ci
spec:
  org:
    name: platform
    namespace: git           # defaults to the Runner's namespace
  replicas: 3
  labels:
  - ubuntu-latest:docker://node:20-bookworm
  - ubuntu-24.04:docker://ubuntu:24.04
  config:
    capacity: 2              # jobs per runner at once; default 1
    timeoutMinutes: 60       # default 180
    # network: host          # Docker network for job containers; default one per job
    cache:
      enabled: true
  storage:
    size: 50Gi               # Docker images and build caches; default 10Gi
  resources:
    requests: {cpu: "1", memory: 2Gi}
  daemonResources:           # the Docker daemon sidecar, when not rootless
    requests: {cpu: "1", memory: 2Gi}
```

The operator fetches a registration token from the org once, keeps it in a
Secret named after the `Runner`, and runs a StatefulSet of `replicas` pods
that register themselves on first start. Each runner has its own volume.
Actions must be enabled on the instance (it is by default on current Gitea
and Forgejo).

- **Labels** are what jobs' `runs-on` matches: a name, then how jobs with it
  run (`docker://<image>`, or `host`). Empty uses act_runner's defaults.
  Runners declare their labels each time they start, so a change rolls the
  pods without registering again.
- **Config** sets the parts of act_runner's `config.yaml` above, kept in the
  ConfigMap `<runner>-config`; a change rolls the pods.
- **TLS.** With `spec.tls` on the instance, runners trust its CA from the
  `<instance>-tls` Secret, so the `Runner` must be able to read it: put
  runners in the instance's namespace, or copy the Secret.

The runner pods are labelled `hyperspike.io/role: runner`, which the
instance's [NetworkPolicies](../gitea/security.md#networkpolicies) let
through.

## Isolation

Jobs run in Docker containers, which needs privileges. Pick the strongest
option your nodes support, and give runners a namespace of their own whose
Pod Security level allows them:

| Mode | Docker daemon | Pod |
|------|---------------|-----|
| default | root, in a privileged `docker:dind` sidecar | privileged |
| `rootless: true` | UID 1000 in a user namespace, in the runner container (`act_runner:*-dind-rootless`) | privileged, which rootless Docker needs to set up its namespaces |
| `rootless: true` + `userNamespaces: true` | as above | **not** privileged: its own user namespace (`hostUsers: false`) with unmasked `/proc`, unconfined seccomp and AppArmor, `SETUID`/`SETGID`, and `/dev/net/tun` |

`userNamespaces` needs nodes with user-namespace support: Kubernetes 1.33+,
Linux 6.3+ and containerd 2.0+ or CRI-O 1.25+. A job that escapes its
container then lands as an unprivileged user on the node.

Treat runners as able to run whatever the org's repositories push. Don't
share a runner between orgs with different trust levels.

## Deleting

Deleting a `Runner` removes its runners from the org, then deletes its
StatefulSet, volumes, Secret and ConfigMap. Scaling `replicas` down deletes
the volumes of the replicas scaled away, and removes their registrations
once they're offline.

Removing registrations needs the forge's org runners API (Gitea 1.25 and
later). Without it, a `RunnersNotRemoved` Warning event names the runners
to remove in the org's settings, and the `Runner` is deleted anyway.

## Status

`Ready` is True once the registration token, ServiceAccount and StatefulSet
are in place. `status.tls` says whether it connects to the instance over
TLS.
