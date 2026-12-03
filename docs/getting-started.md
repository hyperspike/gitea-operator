# Getting started

This walks through a Gitea instance on a cluster of your own, then a user,
an organization and a repository in it, all declared as Kubernetes resources.
It takes about fifteen minutes, most of it waiting for images.

You need:

- a Kubernetes cluster you can create namespaced and cluster-scoped resources
  in, such as [kind](https://kind.sigs.k8s.io) or
  [minikube](https://minikube.sigs.k8s.io), with a default StorageClass;
- an ingress controller, if you want to reach Gitea through a hostname
  (ingress-nginx is the default class; optional for this walk-through);
- `kubectl` and `helm`.

## 1. Install a Postgres operator

Every instance gets its own Postgres cluster, run by an operator you install
once. The operator supports the
[Zalando Postgres Operator](https://github.com/zalando/postgres-operator)
(the default) and [CloudNativePG](https://cloudnative-pg.io). This guide
uses CloudNativePG:

```sh
CNPG=$(curl -sL https://api.github.com/repos/cloudnative-pg/cloudnative-pg/releases/latest | jq -r .tag_name | sed 's/^v//')
kubectl apply --server-side -f \
  "https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-${CNPG%.*}/releases/cnpg-$CNPG.yaml"
kubectl -n cnpg-system rollout status deployment cnpg-controller-manager
```

cert-manager, the Valkey operator and the Prometheus operator are optional;
[`hack/quickstart.sh`](../hack/quickstart.sh) installs any of them for you
(`CNPG=1 TLS=1 VALKEY=1 PROMETHEUS=1 hack/quickstart.sh`).

## 2. Install the operator

```sh
helm install gitea-operator oci://ghcr.io/hyperspike/charts/gitea-operator \
  --namespace gitea-operator-system --create-namespace
kubectl -n gitea-operator-system rollout status deployment -l control-plane=controller-manager
```

The operator applies its CustomResourceDefinitions when it starts, so once
it's ready `kubectl get crd | grep hyperspike.io` lists them. See
[Installation](installation.md) for the other ways to install it.

## 3. Create an instance

```yaml
# gitea.yaml
apiVersion: hyperspike.io/v1
kind: Gitea
metadata:
  name: gitea
  namespace: git
spec:
  postgres:
    provider: cnpg
  ingress:
    host: git.example.test
```

```sh
kubectl create namespace git
kubectl apply -f gitea.yaml
kubectl -n git get gitea gitea -w
```

The operator creates a Postgres cluster, waits for it, then starts Gitea in a
StatefulSet with the anvil sidecar beside it. `READY` turns `True` once
Gitea's API answers, usually within a few minutes. To see what it's waiting
for:

```sh
kubectl -n git get gitea gitea -o wide
kubectl -n git describe gitea gitea   # conditions and events
```

## 4. Sign in

The operator creates a site administrator called `gitea`, with a random
password, and keeps its credentials and an API token in the Secret
`<name>-admin`:

```sh
kubectl -n git get secret gitea-admin -o jsonpath='{.data.password}' | base64 -d; echo
```

With an ingress controller, point `git.example.test` at it (an `/etc/hosts`
entry does for a local cluster) and open `https://git.example.test`. Without
one, forward the Service and open `http://localhost:3000`:

```sh
kubectl -n git port-forward svc/gitea 3000:80
```

Gitea warns that the URL differs from its configured `ROOT_URL`; that's
expected through a port-forward.

## 5. Add a user, an org and a repository

```yaml
# content.yaml
apiVersion: hyperspike.io/v1
kind: User
metadata:
  name: alice
  namespace: git
spec:
  email: alice@example.test
  instance:
    name: gitea
---
apiVersion: hyperspike.io/v1
kind: Org
metadata:
  name: platform
  namespace: git
spec:
  instance:
    name: gitea
  teams:
  - name: Developers
    permission: write
    members: [alice]
---
apiVersion: hyperspike.io/v1
kind: Repo
metadata:
  name: infra
  namespace: git
spec:
  org:
    name: platform
  private: true
  auto_init: true
  default_branch: main
  branchProtections:
  - rule: main
    requiredApprovals: 1
```

```sh
kubectl apply -f content.yaml
kubectl -n git get users,orgs,repoes
```

`alice` has no password in the spec, so the operator generates one into the
Secret `alice-password`. Sign in as her with it, and `platform/infra` is
there with `main` protected.

## 6. Try the samples

[`config/samples`](../config/samples) has an example of every kind, built
to work together against a `Gitea` named `gitea` on CloudNativePG:

| Sample | Creates |
|--------|---------|
| [`v1_gitea.yaml`](../config/samples/v1_gitea.yaml) | The instance, with every optional feature commented in place. It sets `valkey: true`, so install the Valkey operator or remove that line |
| [`user.yaml`](../config/samples/user.yaml) | Users `demo` and `demo2`, their password Secret, and an access token for `demo` (Secret `demo-ci-token`) |
| [`org.yaml`](../config/samples/org.yaml) | Org `test` with a team containing `demo` |
| [`repo.yaml`](../config/samples/repo.yaml) | `test/repo-sample` with topics, branch protection, a label and an Actions variable, and `demo/demo-dotfiles` |
| [`runner.yaml`](../config/samples/runner.yaml) | A runner for `test` (needs a namespace that allows privileged pods) |
| [`v1_migraterepo.yaml`](../config/samples/v1_migraterepo.yaml) | A pull mirror of this operator's repository in `test` |
| [`v1_auth.yaml`](../config/samples/v1_auth.yaml) | An OIDC login source; needs a real provider and the `oidc-client` Secret |
| [`v1_backup.yaml`](../config/samples/v1_backup.yaml) | A backup; needs `spec.backup` and cloud object storage on the instance |

Apply the ones you want into a fresh namespace, the instance first:

```sh
kubectl create namespace samples
kubectl -n samples apply -f config/samples/v1_gitea.yaml
kubectl -n samples wait gitea/gitea --for=condition=Ready --timeout=10m
kubectl -n samples apply -f config/samples/user.yaml \
  -f config/samples/org.yaml -f config/samples/repo.yaml \
  -f config/samples/v1_migraterepo.yaml
kubectl -n samples get users,orgs,repoes,migraterepoes
```

Resources that arrive before what they depend on wait for it (the `Repo`s
report `OwnerNotReady` until `test` and `demo` exist), so the order within
the second command doesn't matter. Sign in as `demo` with the password
`test1234` from the sample Secret.

## 7. Clean up

Deleting a `User`, `Org` or `Repo` deletes it in Gitea. Deleting the `Gitea`
deletes the instance and its database cluster. Gitea's data volume, which
holds the repositories, is kept unless `spec.storage.whenDeleted` is
`Delete`, so delete its claim too:

```sh
kubectl delete -f content.yaml
kubectl delete -f gitea.yaml
kubectl -n git delete pvc data-gitea-0
```

## Next steps

- Put Gitea behind TLS and expose SSH: [Exposing Gitea](gitea/exposing.md).
- Keep attachments, LFS and packages in a bucket, and turn on backups:
  [Object storage](object-storage/README.md) and
  [Backup and restore](gitea/backup-restore.md).
- Let people sign in with your identity provider: [Single sign-on](resources/auth.md).
- Run CI: [Actions runners](resources/runners.md).
