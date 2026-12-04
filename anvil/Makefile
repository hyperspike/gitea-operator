# Image URL to use all building/pushing image targets
IMG ?= controller:latest
# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
ENVTEST_K8S_VERSION = 1.37.0

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

GO := $(shell which go)

# BACKENDS are the forges anvil is built for. Each lives in its own Go
# module under backends/ because Gitea and Forgejo pin incompatible dependencies.
BACKENDS := gitea forgejo
MODULES := . $(addprefix backends/,$(BACKENDS))
# BACKEND selects the forge for `make run`.
BACKEND ?= gitea

# forgejo.org can't be fetched as a Go module, so the forgejo backend builds
# against a pinned checkout (see backends/forgejo/go.mod).
FORGEJO_VERSION ?= v17.0.2
FORGEJO_REPO ?= https://codeberg.org/forgejo/forgejo.git
FORGEJO_MIRROR ?= https://code.forgejo.org/forgejo/forgejo.git
FORGEJO_SRC := backends/forgejo/.forgejo-src
FORGEJO_STAMP := $(FORGEJO_SRC)/.anvil-$(FORGEJO_VERSION)

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

V ?= 0
ifeq ($(V), 1)
	Q =
	VV = -v
else
	Q = @
	VV =
endif

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$Q$(CONTROLLER_GEN) rbac:roleName=manager-role crd webhook paths="./internal/..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$Q$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./internal/..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	$Qfor m in $(MODULES); do (cd $$m && $(GO) fmt ./...); done

.PHONY: vet
vet: forgejo-src ## Run go vet against code.
	$Qfor m in $(MODULES); do (cd $$m && $(GO) vet ./...); done

.PHONY: test
test: manifests generate fmt vet envtest test-backends ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

.PHONY: test-backends
test-backends: forgejo-src ## Run each backend module's tests, e.g. that backups dump every table.
	$Qfor b in $(BACKENDS); do (cd backends/$$b && $(GO) test ./...) || exit 1; done

# GITEA_IMAGE and FORGEJO_IMAGE (rootless images) pick other forge releases,
# to check anvil against a schema other than the one it was built with.
.PHONY: test-integration
test-integration: forgejo-src ## Run each backend against Postgres migrated by its forge image, and the Azure backup store against Azurite (needs Docker).
	$Qfor b in $(BACKENDS); do (cd backends/$$b && $(GO) test -tags integration -count 1 -v ./...) || exit 1; done
	$Q$(GO) test -tags integration -count 1 -v ./internal/backup/

# The oldest releases the operator supports (minGiteaVersion and
# minForgejoVersion in internal/controller/forge_version.go); keep them in step.
MIN_GITEA_IMAGE ?= gitea/gitea:1.20.0-rootless
MIN_FORGEJO_IMAGE ?= codeberg.org/forgejo/forgejo:11.0.0-rootless

.PHONY: test-integration-minimum
test-integration-minimum: ## Run the integration tests against the oldest supported forge releases.
	$Q$(MAKE) test-integration GITEA_IMAGE=$(MIN_GITEA_IMAGE) FORGEJO_IMAGE=$(MIN_FORGEJO_IMAGE)

# Utilize Kind or modify the e2e tests to load the image locally, enabling compatibility with other vendors.
.PHONY: test-e2e  # Run the e2e tests against a Kind k8s instance that is spun up.
test-e2e:
	go test ./test/e2e/ -v -ginkgo.v

.PHONY: lint
lint: golangci-lint forgejo-src ## Run golangci-lint linter
	$Qfor m in $(MODULES); do (cd $$m && $(GOLANGCI_LINT) run --config $(CURDIR)/.golangci.yml) || exit 1; done

.PHONY: lint-fix
lint-fix: golangci-lint forgejo-src ## Run golangci-lint linter and perform fixes
	$Qfor m in $(MODULES); do (cd $$m && $(GOLANGCI_LINT) run --config $(CURDIR)/.golangci.yml --fix) || exit 1; done

.PHONY: gosec
gosec: gosecbin forgejo-src ## Run gosec security checks
	$Qfor m in $(MODULES); do (cd $$m && $(GOSEC) -exclude-dir=.forgejo-src ./...) || exit 1; done

##@ Build

.PHONY: build
build: $(addprefix manager-,$(BACKENDS)) ## Build a manager binary per backend.

# anvil is pure Go (CGO_ENABLED=0), so each architecture is a cross compile
# on the build host. The images only COPY these binaries, which lets buildx
# assemble a multi-arch image without emulating the target (no QEMU).
GOARCH ?= amd64
# ARCHES are the architectures the images are published for.
ARCHES ?= amd64 arm64
GO_BUILD = CGO_ENABLED=0 GOOS=linux $(GO) build $(VV) \
		-trimpath \
		-gcflags all="-trimpath=/src -trimpath=$(CURDIR)" \
		-asmflags all="-trimpath=/src -trimpath=$(CURDIR)" \
		-installsuffix cgo

.PHONY: $(addprefix manager-,$(BACKENDS))
$(addprefix manager-,$(BACKENDS)): manager-%: manifests generate fmt vet ## Build the manager binary for one backend (manager-gitea, manager-forgejo) for linux/$GOARCH.
	$Qcd backends/$* && GOARCH=$(GOARCH) $(GO_BUILD) -o $(CURDIR)/$@ .

# manager-<backend>-linux-<arch>: the binaries the images copy.
IMAGE_BINARIES := $(foreach b,$(BACKENDS),$(foreach a,$(ARCHES),manager-$(b)-linux-$(a)))
.PHONY: $(IMAGE_BINARIES)
$(IMAGE_BINARIES): manifests generate fmt vet
	$Qcd backends/$(word 2,$(subst -, ,$@)) && GOARCH=$(lastword $(subst -, ,$@)) $(GO_BUILD) -o $(CURDIR)/$@ .

.PHONY: image-binaries
image-binaries: $(IMAGE_BINARIES) ## Build every backend's manager binary for every architecture in ARCHES.

.PHONY: $(addprefix image-binaries-,$(BACKENDS))
$(addprefix image-binaries-,$(BACKENDS)): image-binaries-%: ## Build one backend's manager binary for every architecture in ARCHES.
	$Q$(MAKE) $(foreach a,$(ARCHES),manager-$*-linux-$(a))

.PHONY: check-forgejo
check-forgejo: forgejo-src ## Check the Forgejo backend matches the Forgejo the sample deploys, and Forgejo's go.mod replaces.
	hack/check-forgejo.sh $(FORGEJO_VERSION) $(FORGEJO_SRC) backends/forgejo/go.mod ../gitea.yaml

# The modules reach the operator's root module through replace directives,
# so a dependency bump there can leave their go.mod and go.sum untidy, and
# the build fails with "updates to go.mod needed".
.PHONY: check-tidy
check-tidy: forgejo-src ## Check each module's go.mod and go.sum are tidy; run go mod tidy in the module that isn't.
	$Qfor m in $(MODULES); do (cd $$m && $(GO) mod tidy -diff) || { echo "anvil/$$m is not tidy: run go mod tidy in it"; exit 1; }; done

.PHONY: forgejo-src
forgejo-src: $(FORGEJO_STAMP) ## Fetch the pinned Forgejo source the forgejo backend builds against.
# Codeberg sometimes answers CI with a 504, so each source is tried a few
# times, then the mirror on Forgejo's own instance.
$(FORGEJO_STAMP):
	$Qfor repo in $(FORGEJO_REPO) $(FORGEJO_MIRROR); do \
		for try in 1 2 3; do \
			rm -rf $(FORGEJO_SRC); \
			git -c advice.detachedHead=false clone -q --depth 1 --branch $(FORGEJO_VERSION) $$repo $(FORGEJO_SRC) && \
				touch $@ && exit 0; \
			echo "cloning $$repo failed (attempt $$try)"; sleep $$((try * 5)); \
		done; \
	done; exit 1

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host (BACKEND=gitea|forgejo).
	cd backends/$(BACKEND) && $(GO) run .

.PHONY: docker-build
docker-build: manager-gitea-linux-$(GOARCH) manager-forgejo-linux-$(GOARCH) ## Build docker images for linux/$GOARCH: ${IMG} for Gitea, ${IMG}-forgejo for Forgejo.
	$Q$(CONTAINER_TOOL) build --platform linux/$(GOARCH) --build-arg BACKEND=gitea -t ${IMG} .
	$Q$(CONTAINER_TOOL) build --platform linux/$(GOARCH) --build-arg BACKEND=forgejo -t ${IMG}-forgejo .

.PHONY: docker-push
docker-push: ## Push docker images with the manager.
	$(CONTAINER_TOOL) push ${IMG}
	$(CONTAINER_TOOL) push ${IMG}-forgejo

# docker-buildx builds and pushes multi-arch images for every architecture in
# ARCHES: ${IMG} for Gitea and ${IMG}-forgejo for Forgejo. The Dockerfile only
# copies the binaries built above, so no emulation is involved.
comma := ,
empty :=
space := $(empty) $(empty)
PLATFORMS ?= $(subst $(space),$(comma),$(addprefix linux/,$(ARCHES)))
.PHONY: docker-buildx
docker-buildx: image-binaries ## Build and push multi-arch docker images for both backends.
	- $(CONTAINER_TOOL) buildx create --name anvil-builder
	$(CONTAINER_TOOL) buildx use anvil-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --build-arg BACKEND=gitea --tag ${IMG} .
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --build-arg BACKEND=forgejo --tag ${IMG}-forgejo .
	- $(CONTAINER_TOOL) buildx rm anvil-builder

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/default > dist/install.yaml

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) apply -f -

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/default | $(KUBECTL) apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/default | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
KUBECTL ?= kubectl
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
GOSEC ?= $(LOCALBIN)/gosec

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.3
CONTROLLER_TOOLS_VERSION ?= v0.23.0
ENVTEST_VERSION ?= release-0.25
GOLANGCI_LINT_VERSION ?= v2.15.0
GOSEC_VERSION ?= v2.30.0

.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

.PHONY: gosec
gosecbin: $(GOSEC) ## Download gosec locally if necessary.
$(GOSEC): $(LOCALBIN)
	$(call go-install-tool,$(GOSEC),github.com/securego/gosec/v2/cmd/gosec,${GOSEC_VERSION})

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f $(1) || true ;\
GOBIN=$(LOCALBIN) go install $${package} ;\
mv $(1) $(1)-$(3) ;\
} ;\
ln -sf $(1)-$(3) $(1)
endef
