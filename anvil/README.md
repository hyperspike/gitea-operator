# anvil

anvil (formerly [gitea-spoon](https://github.com/hyperspike/gitea-spoon)) is the sidecar the operator runs in each Gitea or Forgejo pod. It lives in this repository as its own Go modules, builds against the operator's local `api/v1`, and is released with the operator: every tag publishes `ghcr.io/hyperspike/anvil:<tag>` and `:<tag>-forgejo`.

Run `make` targets from this directory.

## Description

anvil is a sidecar controller that handles a forge's administrative tasks, for both Gitea and Forgejo. It takes a pull-based approach: it watches the operator's resources and applies them to the forge running in the same pod.

## Gitea and Forgejo

Forgejo is a hard fork of Gitea and their databases have diverged, so
anvil is built once per forge:

| Backend | Go module                   | Image tag suffix | Binary            |
|---------|-----------------------------|------------------|-------------------|
| Gitea   | `backends/gitea`            | _(none)_         | `manager-gitea`   |
| Forgejo | `backends/forgejo`          | `-forgejo`       | `manager-forgejo` |

The forge-independent controllers live in `internal/` and call the
`internal/backend.Backend` interface. Each backend module implements it against
that forge's own packages.

`forgejo.org` cannot be fetched as a Go module, so `make forgejo-src` clones
Forgejo at `FORGEJO_VERSION` into `backends/forgejo/.forgejo-src`, which
`backends/forgejo/go.mod` replaces `forgejo.org` with. When bumping
`FORGEJO_VERSION`, also re-copy the `replace` lines from Forgejo's `go.mod`.

Build both with `make build`, or one with `make manager-gitea` /
`make manager-forgejo` (linux/amd64; set `GOARCH` for another). The images
are published for `linux/amd64` and `linux/arm64`: `make image-binaries`
cross-compiles `manager-<backend>-linux-<arch>` for each of `ARCHES`, the
Dockerfile copies the one for `TARGETARCH`, and `make docker-buildx` pushes
both backends' multi-arch images without QEMU.

## Getting Started

### Prerequisites
- go version v1.27.0+
- docker version 17.03+.
- kubectl version v1.11.3+.
- Access to a Kubernetes v1.11.3+ cluster.

### To Deploy on the cluster
**Build and push your image to the location specified by `IMG`:**

```sh
make docker-build docker-push IMG=<some-registry>/anvil:tag
```

**NOTE:** This image ought to be published in the personal registry you specified.
And it is required to have access to pull the image from the working environment.
Make sure you have the proper permission to the registry if the above commands don’t work.

**Install the CRDs into the cluster:**

```sh
make install
```

**Deploy the Manager to the cluster with the image specified by `IMG`:**

```sh
make deploy IMG=<some-registry>/anvil:tag
```

> **NOTE**: If you encounter RBAC errors, you may need to grant yourself cluster-admin
privileges or be logged in as admin.

**Create instances of your solution**
You can apply the samples (examples) from the config/sample:

```sh
kubectl apply -k config/samples/
```

>**NOTE**: Ensure that the samples has default values to test it out.

### To Uninstall
**Delete the instances (CRs) from the cluster:**

```sh
kubectl delete -k config/samples/
```

**Delete the APIs(CRDs) from the cluster:**

```sh
make uninstall
```

**UnDeploy the controller from the cluster:**

```sh
make undeploy
```

## Project Distribution

Following are the steps to build the installer and distribute this project to users.

1. Build the installer for the image built and published in the registry:

```sh
make build-installer IMG=<some-registry>/anvil:tag
```

NOTE: The makefile target mentioned above generates an 'install.yaml'
file in the dist directory. This file contains all the resources built
with Kustomize, which are necessary to install this project without
its dependencies.

2. Using the installer

Users can just run kubectl apply -f <URL for YAML BUNDLE> to install the project, i.e.:

```sh
kubectl apply -f https://raw.githubusercontent.com/<org>/gitea-operator/<tag or branch>/anvil/dist/install.yaml
```

## Contributing
// TODO(user): Add detailed information on how you would like others to contribute to this project

**NOTE:** Run `make help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder Documentation](https://book.kubebuilder.io/introduction.html)

## License

Copyright 2024 Dan Molik.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

