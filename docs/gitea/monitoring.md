# Monitoring

## Instance metrics

```yaml
spec:
  prometheus: true
  prometheusLabels:
    release: kube-prometheus-stack   # whatever your Prometheus selects on
```

With the [Prometheus operator](https://prometheus-operator.dev) installed,
`prometheus: true`:

- turns on Gitea's `/metrics` endpoint (`[metrics] ENABLED`, with issue
  counts by repository), protected by a bearer token the operator generates
  into the Secret `<name>-metrics-token`, and adds the Service
  `<name>-metrics` and a ServiceMonitor `<name>` that scrapes with that
  token, over HTTPS when `spec.tls` is set;
- adds the Service `<name>-db-metrics` and a ServiceMonitor `<name>-db` for
  the database: with `zalando`, a
  [postgres-exporter](https://github.com/prometheus-community/postgres_exporter)
  sidecar the operator adds to the database pods; with `cnpg`, the exporter
  CloudNativePG runs in every instance;
- with `valkey`, turns on the Valkey operator's metrics for the cache.

`prometheusLabels` are added to every ServiceMonitor, so your Prometheus's
`serviceMonitorSelector` picks them up.

Gitea serves `/metrics` on the same port as everything else, so without the
token it would be public through the Ingress or Gateway; requests without it
get a 401. To scrape it from another Prometheus, send
`Authorization: Bearer <token>` with the token from `<name>-metrics-token`.
Deleting that Secret makes a new token and rolls the pod. With
`prometheus` set, the operator owns `[metrics] ENABLED` and `TOKEN`, so they
can't be set through `spec.config`. `spec.networkPolicy.metricsFrom` limits
which in-cluster clients reach the port at all.

## Health

Each kind's `Ready` condition is the quickest signal:

```sh
kubectl get gitea,users,orgs,repoes,runners,auths -A
kubectl get gitea -A -o wide        # adds the reason
```

[kube-state-metrics](https://github.com/kubernetes/kube-state-metrics) can
export the conditions of custom resources with a
[custom resource state](https://github.com/kubernetes/kube-state-metrics/blob/main/docs/metrics/extend/customresourcestate-metrics.md)
config, for example:

```yaml
kind: CustomResourceStateMetrics
spec:
  resources:
  - groupVersionKind: {group: hyperspike.io, version: v1, kind: Gitea}
    metrics:
    - name: gitea_condition
      help: Gitea instance conditions
      each:
        type: Gauge
        gauge:
          path: [status, conditions]
          labelsFromPath:
            type: [type]
            reason: [reason]
          valueFrom: [status]
```

An alert on `gitea_condition{type="Ready"} == 0` for more than a few minutes
catches an instance that's down or stuck. Backups can be watched the same
way through `Backup` `status.phase`, or the `Gitea`'s
`status.backup.lastSuccessfulTime`.

## The operator's metrics

The manager serves controller-runtime metrics (reconcile counts, errors and
durations, work queue depth) over HTTPS on port 8443 of the Service
`gitea-operator-controller-manager-metrics-service`. Only callers the API
server allows to `get` the `/metrics` URL can read them: bind the
`gitea-operator-metrics-reader` ClusterRole to your Prometheus's
ServiceAccount.

With Helm, `prometheus.enabled: true` adds a ServiceMonitor for it, and
`certManager.enabled: true` serves the endpoint with a cert-manager
certificate that the ServiceMonitor verifies; otherwise the manager uses a
self-signed certificate.

With the bundle, the `[PROMETHEUS]` and `[CERTMANAGER]` sections of
[`config/default/kustomization.yaml`](../../config/default/kustomization.yaml)
do the same, and `[NETWORK-POLICY]` adds a NetworkPolicy that lets only
namespaces labelled `metrics=enabled` reach the manager. Label Prometheus's
namespace before turning it on, or its scrapes stop:

```sh
kubectl label namespace monitoring metrics=enabled
```

Useful series:

| Metric | |
|--------|---|
| `controller_runtime_reconcile_errors_total{controller="gitea"}` | Failed reconciles, per controller. |
| `controller_runtime_reconcile_time_seconds` | Reconcile duration. |
| `workqueue_depth` | Work waiting, per controller. |
