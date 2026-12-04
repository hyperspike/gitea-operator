# Actions runners

A `Runner` runs [gitea-runner](https://gitea.com/gitea/runner) (formerly
act_runner) pods that run Actions workflows. The operator runs
`gitea/runner` 6.1, which needs Gitea 1.26.2 or later; Forgejo 17 accepts
it too. They register in one of three places:

| `spec` | Registered to | Token |
|--------|---------------|-------|
| `org` | an `Org`, for its repositories | minted by the operator |
| `instance` | a whole `Gitea`, or an [external instance](external.md) through `connection`, for every repository on it | minted by the operator |
| `remote` | any forge, such as a Gitea in another cluster | one you mint there |

Set exactly one.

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
  # instance:                # or every repository on a Gitea
  #   name: git
  #   namespace: git
  replicas: 3
  labels:
  - ubuntu-latest:docker://node:20-bookworm
  - ubuntu-24.04:docker://ubuntu:24.04
  config:
    capacity: 2              # jobs per runner at once; default 1
    timeoutMinutes: 60       # default 180
    shutdownTimeoutMinutes: 60  # how long a stopping runner lets jobs finish; default 60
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

For `org` and `instance`, the operator gets a registration token from the
forge, keeps it in a Secret named after the `Runner`, and runs a StatefulSet
of `replicas` pods that register themselves on first start, as
`<runner>-<n>.<namespace>`. Each runner has its own volume and keeps its
credentials there, so the token is only used to register. The forge's
token can be reset in its settings, so the operator fetches the current one
again whenever runners are about to register: when the StatefulSet is
created or scaled up, or the `Runner` moves to another org or instance. Actions must be
enabled on the instance (it is by default on current Gitea and Forgejo).
Instance-wide runners need the operator's site-admin token, which it has
for instances it deploys.

- **Labels** are what jobs' `runs-on` matches: a name, then how jobs with it
  run (`docker://<image>`, or `host`). Empty uses gitea-runner's defaults.
  Runners declare their labels each time they start, so a change rolls the
  pods without registering again.
- **Config** sets the parts of gitea-runner's `config.yaml` above, kept in the
  ConfigMap `<runner>-config`; a change rolls the pods. See
  [Stopping runners](#stopping-runners) for `shutdownTimeoutMinutes`.
- **TLS.** When the instance's certificate is signed by a private CA (its
  own with `spec.tls`, or a connection's `caSecretRef`), the operator copies
  the CA into the ConfigMap `<runner>-ca` in the `Runner`'s namespace, and the runners
  trust it on top of the public CAs, so the `Runner` can be in any
  namespace. A new CA rolls the pods.

## Remote runners

A `Runner` with `spec.remote` registers with a forge the operator doesn't
manage, using a registration token you mint there: from the site
administration, org or repository **Actions → Runners → Create new
runner** page, or its API. The token decides whether the runners serve the
instance, an org or a repository. The operator makes no API calls to that
forge, so the cluster holds no API token for it, only the registration
token. This is how to run jobs for a Gitea in one cluster on another
cluster's nodes: the runners only make outbound connections.

```yaml
apiVersion: hyperspike.io/v1
kind: Runner
metadata:
  name: burst
  namespace: ci
spec:
  remote:
    url: https://git.example.com     # as the runner pods reach it
    registrationTokenSecretRef:
      name: gitea-runner-token
      key: token
    caSecretRef:                     # only for a privately signed certificate
      name: gitea-ca
      key: ca.crt
  replicas: 2
  labels:
  - cluster-b:docker://node:20-bookworm
```

Both Secrets must be in the `Runner`'s namespace; `Ready` is False with
`SecretNotFound` or `SecretKeyNotFound` until they are. The token is read
only when a runner first registers, so it can be one that has since
expired, as long as each runner has already registered with it. Give the
runners a label naming the cluster and pick it with `runs-on`.

The operator can't remove a remote forge's registrations: scaling down or
deleting the `Runner` leaves offline runners named `<runner>-<n>.<namespace>`
for the forge's admins to remove.

The runner pods are labelled `hyperspike.io/role: runner`, which the
instance's [NetworkPolicies](../gitea/security.md#networkpolicies) let
through.

## Ephemeral runners

With `mode: Ephemeral`, the operator follows the forge's job queue instead
of keeping `replicas` runners: it starts a pod for each queued job the
`Runner`'s labels match, the pod's runner takes one job and exits, and the
forge removes its registration. No job ever shares a runner, or its Docker
daemon, with another, and nothing runs while the queue is empty.

```yaml
apiVersion: hyperspike.io/v1
kind: Runner
metadata:
  name: platform-burst
  namespace: ci
spec:
  org:
    name: platform
  mode: Ephemeral
  labels:                      # required: queued jobs are matched on them
  - ubuntu-latest:docker://node:20-bookworm
  autoscaling:
    maxRunners: 20             # pods at once, busy or not; default 10
    minIdle: 1                 # Gitea only: pods waiting for a job; default 0
    pollIntervalSeconds: 20    # how often the queue is read; default 20
    idleTimeoutMinutes: 5      # an unneeded pod waits, or a pod takes to start, this long; default 5
```

It needs the forge's API, so `org` or `instance` (including an
[external](external.md) connection), not `remote`, and Gitea 1.26.2+ or
Forgejo 15+; an older forge sets `Ready` False with
`EphemeralUnsupported`, and its version is checked again every 10 minutes,
so an upgrade is picked up.

- **Gitea.** Pods run gitea-runner registered with `--ephemeral`, with the
  registration token the operator keeps, which every pod holds. Any pod
  can take any job its labels match. `minIdle` keeps pods registered and
  waiting, so a job doesn't wait for a pod to start.
- **Forgejo.** For each queued job the operator creates an ephemeral
  runner over Forgejo's API and starts a forgejo-runner pod with that
  runner's own credentials, in a Secret the pod owns, that takes exactly
  that job (`one-job --handle`). Pods hold no registration token, and
  `minIdle` doesn't apply, since a pod is started for a job. forgejo-runner
  has no rootless image, so `rootless` isn't supported
  (`RootlessUnsupported`); `config` is written for forgejo-runner.

Several Ephemeral `Runner`s on the same org or instance share its queue:
each queued job goes to the one whose labels match it with the fewest
labels, then the first by namespace and name, so they don't each start a
pod for it. `status.queuedJobs` is the Runner's share, `activeRunners` and
`idleRunners` count its pods, and the `JobsUnmatched` condition is True,
with a Warning event, while queued jobs match no Ephemeral `Runner`'s
labels. The operator exports the same as the metrics
`forge_operator_runner_queued_jobs` and `forge_operator_runner_pods`.
Instance-wide and org `Runner`s don't share a queue, so both may start a
pod for an org's job; the one left without a job is removed after
`idleTimeoutMinutes`.

Pods that finish are deleted. A pod the queue no longer needs, waiting
longer than `idleTimeoutMinutes`, is deleted with its registration; one
that took a job meanwhile finishes it first ([Stopping
runners](#stopping-runners)). Registrations left by pods that are gone,
such as one killed mid-job, are removed once offline.

A pod still Pending after `idleTimeoutMinutes`, because it can't be
scheduled or can't pull an image, is deleted with its registration, and the
next poll starts another for its job. `Ready` turns False with reason
`RunnerPodsNotStarting`, a Warning event and the pod's scheduling or
image error, and stays False while the replacement is Pending, so a pod
that can never start doesn't make `Ready` flap.

The queue is read
every `pollIntervalSeconds`, which is how long a job may wait for its pod
to be created; the pod then has to start, and every job pulls its images
into an empty Docker daemon. A registry mirror (dockerd
`--registry-mirror`) and an external `actions/cache` server cut that.

Switching a `Runner` to Ephemeral deletes its StatefulSet and volumes;
switching back deletes its ephemeral pods, which finish their jobs. Either
way, the registrations the old pods leave are removed once they're
offline, except on Forgejo after switching back: only an Ephemeral
`Runner` reads Forgejo's runner list, so remove those in the forge's
settings.

### Starting pods on job events

Polling means a job can wait up to `pollIntervalSeconds` for its pod to be
created. When the operator runs with `--runner-webhook-url`, each Ephemeral
`Runner` of an org gets an org webhook of its own, signed with a secret in
the Secret `<runner>-webhook`, and the forge tells the operator as soon as a
job is queued (Gitea's `workflow_job`, Forgejo's `workflow_job_waiting`).
The operator then reads the queue at once; the poll still runs, so a missed
delivery only costs time. Instance-wide `Runner`s keep polling: neither
forge sends job events to system webhooks.

The manager listens on `--runner-webhook-bind-address` (`:9444`), behind the
`forge-operator-runner-webhook` Service; the install and the chart include
it, and its NetworkPolicy admits any source, since deliveries are checked
against their `Runner`'s secret. Set the URL forges reach it at:

```yaml
args:
- --runner-webhook-url=http://forge-operator-runner-webhook.forge-operator-system.svc:9444
```

Gitea and Forgejo only deliver to private addresses they allow. The
operator adds the URL's host to the `[webhook] ALLOWED_HOST_LIST` of the
Giteas it deploys (rolling them once when it is first set); a forge outside
the cluster needs the operator reachable from it, and its own allowlist
set. A failure to create the webhook is a `WebhookFailed` event, and the
Runner keeps polling. `status.webhookID` is the org webhook's id; it is
removed with the `Runner`, when it stops being Ephemeral, and when the
operator runs without the URL.

## Stopping runners

A runner pod stops when `replicas` is scaled down, when a change rolls the
pods, and when its node is drained. A stopping runner takes no new jobs and
lets the ones it is running finish for up to `config.shutdownTimeoutMinutes`
(default 60), then cancels what is left. The pods' termination grace
period is that plus a minute, so:

- a node drain, or a cluster upgrade that drains nodes, waits up to that
  long for each busy runner. Lower it if that is too long to wait; `0`
  cancels running jobs at once, as gitea-runner does by default.
- jobs that run longer than the shutdown timeout are still cancelled.
- a StatefulSet always removes its highest-numbered pods when scaled down,
  idle or not, so a scale-down can wait on a busy pod while others sit
  idle.

The Docker daemon has to outlive the runner for this, since the jobs'
containers run in it. Without `rootless`, the daemon is a
[native sidecar](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/)
(Kubernetes 1.29+), which the kubelet stops only after the runner has
exited. With `rootless`, the runner image stops gitea-runner first and the
daemon after it.

Runner pods started by an operator release from before this behaviour
still have Kubernetes' default 30-second grace period and act_runner's
`shutdown_timeout` of 0. Upgrading the operator rolls them once onto the
new template, and that roll cancels the jobs they are running. Upgrade
when the runners are idle, or expect those jobs to need a re-run.

## Scaling persistent runners

A Persistent `Runner` has the scale subresource, so `kubectl scale
runner/<name> --replicas=5`, a HorizontalPodAutoscaler or a KEDA
`ScaledObject` can set `replicas`; `status.replicas` and `status.selector`
report the StatefulSet's pods. That scales on whatever metric you give
it, not on the job queue, and a StatefulSet removes its highest-numbered
pods first, idle or not: those finish their jobs before stopping
([Stopping runners](#stopping-runners)), so a scale-down can wait on a busy
pod while others sit idle. To follow the queue, use
[Ephemeral runners](#ephemeral-runners); don't let an autoscaler own the
replicas of a `Runner` you also scale by hand.

KEDA (2.18+) has a `forgejo-runner` scaler, for clusters that already run
KEDA and prefer it to Ephemeral runners on Forgejo. It starts a Job per
matching job in the queue, counting running jobs as well as waiting ones,
and each Job's pod runs `forgejo-runner one-job` as one runner registered
beforehand (`forgejo-runner register`), whose `.runner` file every pod
shares; the scaler reads the queue with a user's access token. A sketch of
KEDA's example, with the Docker daemon as a native sidecar so it outlives
the runner:

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledJob
metadata:
  name: forgejo-runner
  namespace: ci
spec:
  minReplicaCount: 0
  maxReplicaCount: 10
  jobTargetRef:
    template:
      spec:
        restartPolicy: Never
        initContainers:
        - name: daemon
          image: docker:29.10.1-dind
          restartPolicy: Always
          securityContext: {privileged: true}
          env: [{name: DOCKER_TLS_CERTDIR, value: /certs}]
          startupProbe: {tcpSocket: {port: 2376}, periodSeconds: 2, failureThreshold: 150}
          volumeMounts: [{name: certs, mountPath: /certs}]
        containers:
        - name: runner
          image: data.forgejo.org/forgejo/runner:13.3.0
          command: [sh, -c, "cp /registration/.runner /data/.runner && exec forgejo-runner -c /registration/config.yaml one-job"]
          env:
          - {name: DOCKER_HOST, value: tcp://localhost:2376}
          - {name: DOCKER_TLS_VERIFY, value: "1"}
          - {name: DOCKER_CERT_PATH, value: /certs/client}
          volumeMounts:
          - {name: certs, mountPath: /certs}
          - {name: data, mountPath: /data}
          - {name: registration, mountPath: /registration}   # .runner and config.yaml
        volumes:
        - {name: certs, emptyDir: {}}
        - {name: data, emptyDir: {}}
        - {name: registration, secret: {secretName: forgejo-runner-registration}}
  triggers:
  - type: forgejo-runner
    metadata:
      name: burst                    # the registered runner
      address: https://git.example.com
      org: platform                  # or owner and repo, or global: "true"
      labels: ubuntu-latest
    authenticationRef:
      name: forgejo-runner-creds     # a TriggerAuthentication with parameter token
```

`.runner` holds the runner's credentials, so keep it in a Secret. Check the
scaler's current parameters in
[KEDA's documentation](https://keda.sh/docs/latest/scalers/forgejo/); the
operator doesn't manage any of this.

## Isolation

Jobs run in Docker containers, which needs privileges, unless the
[Kubernetes backend](#kubernetes-backend) runs them as pods. Pick the
strongest option your nodes support, and give runners a namespace of their
own whose Pod Security level allows them:

| Mode | Docker daemon | Pod |
|------|---------------|-----|
| default | root, in a privileged `docker:dind` sidecar | privileged |
| `rootless: true` | UID 1000 in a user namespace, in the runner container (`gitea/runner:*-dind-rootless`) | privileged, which rootless Docker needs to set up its namespaces |
| `rootless: true` + `userNamespaces: true` | as above | **not** privileged: its own user namespace (`hostUsers: false`) with unmasked `/proc`, unconfined seccomp and AppArmor, `SETUID`/`SETGID`, and `/dev/net/tun` |

`userNamespaces` needs nodes with user-namespace support: Kubernetes 1.33+,
Linux 6.3+ and containerd 2.0+ or CRI-O 1.25+. A job that escapes its
container then lands as an unprivileged user on the node.

Treat runners as able to run whatever the org's repositories push. Don't
share a runner between orgs with different trust levels.

### Kubernetes backend

`backend: Kubernetes` runs no Docker daemon: gitea-runner starts each job
as a pod in the `Runner`'s namespace, through the API server, and the
runner pod itself is unprivileged (UID 1000, read-only root filesystem, no
capabilities). Labels name the job image with `kubernetes://`:

```yaml
spec:
  backend: Kubernetes
  labels:
  - ubuntu-latest:kubernetes://docker.gitea.com/runner-images:ubuntu-latest
```

The operator grants the runners' ServiceAccount the Role `<runner>-jobs` in
that namespace: pods (create, get, list, delete), `pods/exec` (create,
get), `pods/log` (get) and Secrets (create, delete), which it holds itself
to grant. Job pods are only as privileged as the namespace's Pod Security
level and the job images allow, so the namespace's level, not the
runner's, is the boundary. Jobs can't use Docker actions or `docker://`
steps, and a job container's `options`, `volumes` and `credentials` fail
the job; see gitea-runner's
[Kubernetes backend](https://gitea.com/gitea/runner/src/branch/main/docs/kubernetes.md).
It needs Kubernetes 1.30+, works with Persistent and, on Gitea, Ephemeral
runners, and isn't available to Ephemeral runners on Forgejo
(`KubernetesBackendUnsupported`), which run forgejo-runner.

## Deleting

Deleting a `Runner` removes its runners from the org or instance, then
deletes its StatefulSet, volumes, Secret and ConfigMaps. Scaling `replicas`
down deletes the volumes of the replicas scaled away, and removes their
registrations once they're offline. Remote runners are only deleted from
the cluster.

Removing registrations needs the forge's runners API (Gitea 1.25 and
later). Without it, a `RunnersNotRemoved` Warning event names the runners
to remove in the forge's settings, and the `Runner` is deleted anyway.

## Status

`Ready` is True once the registration token, ServiceAccount and StatefulSet
are in place, or, for an Ephemeral `Runner`, once it follows the job queue
([Ephemeral runners](#ephemeral-runners) covers `RunnerPodsNotStarting`). `status.url` is the URL the runners connect to (the
instance's in-cluster Service for `org` and `instance`), and `status.tls`
says whether that is over TLS.
