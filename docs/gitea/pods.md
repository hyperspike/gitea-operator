# Pods and scheduling

The Gitea pod runs from a one-replica StatefulSet `<name>`, with:

- init containers that prepare the data volume and write `app.ini`, then,
  for a [restore](backup-restore.md#restoring), anvil restoring the backup,
  and last the forge binary migrating the database;
- the forge container, `gitea`;
- the anvil sidecar.

Changing any of the settings below rolls the pod.

## Resources

```yaml
spec:
  resources:                 # the forge container and its migrate init container
    requests: {cpu: 500m, memory: 1Gi}
    limits:   {memory: 2Gi}
  anvilResources:            # the anvil sidecar and anvil's init containers
    requests: {cpu: 10m, memory: 64Mi}
    limits:   {memory: 256Mi}
```

Unset, the containers have no requests or limits. Gitea's memory grows with
repository size and concurrent git operations; bleve indexing and large
migrations need more. anvil is idle most of the time, but compresses and
uploads during [backups](backup-restore.md), so give it room if you set a
limit. Resource claims aren't supported.

Postgres resources are under `spec.postgres.resources`; see
[Database and cache](database.md).

## Placement

```yaml
spec:
  nodeSelector:
    node.example.com/public-ip: "true"
  tolerations:
  - key: dedicated
    value: git
    effect: NoSchedule
  affinity:
    nodeAffinity: { ... }
  topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: topology.kubernetes.io/zone
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        app.kubernetes.io/instance: gitea   # every Gitea pod has this label
  priorityClassName: high-priority
```

The data volume is `ReadWriteOnce`, so with zonal storage the pod stays in
the zone its volume was created in.

## Labels and annotations

```yaml
spec:
  podLabels:
    team: platform
  podAnnotations:
    backup.velero.io/backup-volumes: data
```

The operator's own labels (`app.kubernetes.io/*`, which select the pod) and
annotations (such as `hyperspike.io/config-hash`) win over yours.

## Private registries

```yaml
spec:
  image: registry.example.com/mirror/gitea:1.27.3
  imagePullSecrets:
  - name: registry-credentials
```

The Secrets are used for the forge and anvil images. The anvil image is
`ghcr.io/hyperspike/anvil:<operator version>` (with `-forgejo` for
Forgejo); there's no field on the `Forge` to move it, but the operator's
[`--image-registry`](../installation.md#mirrored-and-air-gapped-registries)
pulls it, and every other image the operator defaults, from a mirror.

## ServiceAccount

Gitea runs as the ServiceAccount `<name>`. To bind a workload identity
(GKE Workload Identity, AKS workload identity) for something Gitea reaches
itself:

```yaml
spec:
  serviceAccountAnnotations:
    iam.gke.io/gcp-service-account: gitea@project.iam.gserviceaccount.com
```

Keys under `hyperspike.io/` are ignored, as is
`eks.amazonaws.com/role-arn` while object storage uses `irsa` or
`podIdentity`: the operator sets those.

## Rootless

```yaml
spec:
  rootless: true
```

Runs the `-rootless` variant of `spec.image` with every container as UID
1000, no added capabilities and a read-only root filesystem, meeting the
`restricted` Pod Security Standard. See [Security](security.md#rootless-pods).

## Cluster domain

The operator detects the cluster's DNS domain, falling back to
`cluster.local` (or the manager's `CLUSTER_DOMAIN`). Set `spec.clusterDomain`
if detection picks the wrong one; it goes into certificates' names.
