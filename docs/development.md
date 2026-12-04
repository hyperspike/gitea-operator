# Development

## Prerequisites

- Go 1.27+
- Docker (for images and the integration suites)
- kubectl
- minikube for the local cluster, or any Kubernetes cluster

Tool binaries (controller-gen, kustomize, golangci-lint, envtest, helm,
kubebuilder, crd-ref-docs) are versioned under `bin/` and downloaded by the
Makefile on demand. `make help` lists every target.

## Layout

| Path | |
|------|---|
| `api/v1/` | CRD types. Doc comments become the CRD schema and the [API reference](reference/api.md). |
| `cmd/` | Manager entrypoint and flags. |
| `internal/controller/` | Reconcilers. `gitea_controller.go` and its `gitea_*.go` files build instances. |
| `internal/client/` | The forge API client and the cloud object storage clients. |
| `internal/crds/` | Applies the embedded CRDs at startup. |
| `anvil/` | The sidecar; separate Go modules, with their own Makefile. |
| `config/` | Kustomize: CRDs and RBAC (generated), the bundle, the chart's input, samples. |
| `dist/` | The generated bundle and Helm chart. |
| `hack/` | Cluster scripts and cloud OpenTofu. |
| `test/integration/`, `test/e2e/` | Suites outside `make test`. |

## Build and test

```sh
make                    # manifests, generate, fmt, vet, then build ./manager
make test               # envtest and unit tests, writes cover.out
make test-integration   # controllers against Gitea, Forgejo and object stores in containers
make test-e2e           # end-to-end against a cluster
make lint               # golangci-lint, with kube-api-linter for api/
make scan-gosec         # gosec
make cloudscan          # trivy over the cloud resources the operator creates
```

One spec, without the whole chain:

```sh
KUBEBUILDER_ASSETS="$(bin/setup-envtest-release-0.25 use 1.37 --bin-dir "$PWD/bin" -p path)" \
  go test ./internal/controller/ -ginkgo.focus "some spec"
```

anvil: `cd anvil && make test`, `make build`, `make lint`, and
`make test-integration` against Postgres migrated by each forge's image.

## Generated files

Commit these with the change that causes them:

| After changing | Run |
|----------------|-----|
| `api/v1` types or any `+kubebuilder` marker | `make manifests generate` |
| `api/v1` doc comments | `make api-docs` |
| `hack/diagrams/generate.py` | `make docs-diagrams` (draw.io desktop app; commit the `.drawio` and `.png` in `docs/img/`) |
| RBAC markers or `config/` | `make helm-chart` (and `make helm-lint`) |
| the root `go.mod` | `make check-tidy` in `anvil/` |

## Local cluster

```sh
make minikube              # minikube with Cilium, a registry and ingress
                           # TLS=1 VALKEY=1 PROMETHEUS=1 CNPG=1 add the backing operators
make registry-proxy        # in another shell: the in-cluster registry on :5000

TAG=latest
make docker-build IMG=localhost:5000/controller:$TAG
docker push localhost:5000/controller:$TAG
make build-installer IMG=localhost:5000/controller:$TAG
kubectl apply -f dist/install.yaml
kubectl -n forge-operator-system rollout status deployment/forge-operator-controller-manager

kubectl apply -f config/samples/v1_gitea.yaml
make tunnel                # in another shell: reach the ingress
```

A build without `VERSION=` is a development build, whose instances use the
`anvil:latest` sidecar. `make minikube-destroy` removes the cluster.
`make aws` / `make gcp` (with `quickstart-aws` / `quickstart-gcp`) stand up
EKS or GKE clusters with OpenTofu.

## Deploying from source

```sh
make docker-build docker-push IMG=<registry>/forge-operator:<tag>
make deploy IMG=<registry>/forge-operator:<tag>
# or: make helm-deploy IMG=<registry>/forge-operator:<tag>
```

`make docker-build` builds for `linux/amd64`; `GOARCH=arm64` builds for arm64
nodes instead. `make docker-buildx IMG=...` pushes one image for every
architecture in `ARCHES` (`amd64 arm64`), the way releases are built: Go
cross-compiles a `manager-linux-<arch>` binary per architecture on the host
and the Dockerfile only copies the one for `TARGETARCH`, so buildx needs no
QEMU. anvil's Makefile has the same targets, producing
`manager-<backend>-linux-<arch>`.

`make undeploy` (or `make helm-uninstall`) removes it; the CRDs stay.

## Contributing

Work on a branch and open a pull request against `main`. Commits and PR
titles use [Conventional Commits](https://www.conventionalcommits.org) with a
scope, e.g. `feat(gitea): ...`, `fix(anvil): ...`, `docs: ...`. Update the
docs in the same pull request as the behaviour they describe.
