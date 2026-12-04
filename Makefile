# Image URL to use all building/pushing image targets
IMG ?= controller:latest
# VERSION is the release tag (e.g. v0.0.19). It selects the matching anvil
# sidecar image; leave it empty for development builds, which use anvil:latest.
VERSION ?=

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

GO := $(shell which go)
MINIKUBE := $(shell which minikube)
KUBECTL := $(shell which kubectl)

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

K8S_VERSION ?= 1.37.3
CILIUM_VERSION ?= 1.20.5
# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
# envtest assets lag Kubernetes patch releases, so use the minor version and let setup-envtest pick the newest patch.
ENVTEST_K8S_VERSION ?= $(basename $(K8S_VERSION))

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
	$Q$(CONTROLLER_GEN) rbac:roleName=manager-role crd webhook paths="./api/...;./internal/..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$Q$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./api/..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	$Q$(GO) fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	$Q$(GO) vet ./...

.PHONY: test
test: manifests generate fmt vet envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# Integration tests run the controllers and clients against forges and object
# stores started with testcontainers-go, so they need Docker (or another
# runtime testcontainers supports) but no cluster. Override the forge images
# with GITEA_IMAGE and FORGEJO_IMAGE.
.PHONY: test-integration
test-integration: manifests generate envtest ## Run the integration tests against containerised forges and object stores.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" $(GO) test -tags integration ./test/integration/ -timeout 30m -v -ginkgo.v

# Utilize Kind or modify the e2e tests to load the image locally, enabling compatibility with other vendors.
.PHONY: test-e2e  # Run the e2e tests against a Kind k8s instance that is spun up.
test-e2e:
	$Q$(GO) test ./test/e2e/ -v -ginkgo.v

.PHONY: lint lint-fix
lint: golangci-lint ## Run golangci-lint linter
	$Q$(GOLANGCI_LINT) run

lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	$Q$(GOLANGCI_LINT) run --fix

.PHONY: scan-gosec
scan-gosec: gosec ## Run gosec for static security scanning
	$Q$(GOSEC) -exclude-dir=anvil ./...

CLOUDSCAN_OUT ?= $(shell pwd)/cloudscan
CLOUDSCAN_SEVERITY ?= HIGH,CRITICAL
TRIVY ?= trivy

.PHONY: cloudscan-dump
cloudscan-dump: ## Record the AWS/GCP resources the operator creates for internal/controller/testdata/cloudscan as Terraform plans
	$Qrm -rf $(CLOUDSCAN_OUT)
	$QCLOUDSCAN_OUT=$(CLOUDSCAN_OUT) $(GO) test ./internal/controller/ -run '^TestCloudScan$$' -count=1

.PHONY: cloudscan
cloudscan: cloudscan-dump ## Scan the AWS/GCP resources the operator creates with trivy; fails on CLOUDSCAN_SEVERITY findings
	$Q$(TRIVY) fs --scanners misconfig --quiet $(CLOUDSCAN_OUT)
	$Q$(TRIVY) fs --scanners misconfig --quiet --severity $(CLOUDSCAN_SEVERITY) --exit-code 1 $(CLOUDSCAN_OUT) > /dev/null

##@ Build

# The manager is pure Go (CGO_ENABLED=0), so each architecture is a cross
# compile on the build host. The images only COPY these binaries, which lets
# buildx assemble a multi-arch image without emulating the target (no QEMU).
GOARCH ?= amd64
# ARCHES are the architectures the image is published for.
ARCHES ?= amd64 arm64
GO_BUILD = CGO_ENABLED=0 GOOS=linux $(GO) build $(VV) \
		-trimpath \
		-ldflags "-X hyperspike.io/forge-operator/internal/controller.Version=$(VERSION)" \
		-gcflags all="-trimpath=/src -trimpath=$(PWD)" \
		-asmflags all="-trimpath=/src -trimpath=$(PWD)" \
		-installsuffix cgo

manager: manifests generate fmt vet ## Build manager binary (linux/$GOARCH, default amd64).
	$QGOARCH=$(GOARCH) $(GO_BUILD) -o $@ ./cmd

.PHONY: $(addprefix manager-linux-,$(ARCHES))
$(addprefix manager-linux-,$(ARCHES)): manager-linux-%: manifests generate fmt vet ## Build the image's manager binary for one architecture.
	$QGOARCH=$* $(GO_BUILD) -o $@ ./cmd

.PHONY: image-binaries
image-binaries: $(addprefix manager-linux-,$(ARCHES)) ## Build the manager binary for every architecture in ARCHES.

build: manager

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd

.PHONY: docker-build
docker-build: manager-linux-$(GOARCH) ## Build docker image with the manager for linux/$GOARCH.
	$(CONTAINER_TOOL) build --platform linux/$(GOARCH) -t ${IMG} .

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# docker-buildx builds and pushes one image for every architecture in ARCHES
# (make docker-buildx IMG=myregistry/forge-operator:0.0.1). The Dockerfile
# only copies the binaries built above, so no emulation is involved.
comma := ,
empty :=
space := $(empty) $(empty)
PLATFORMS ?= $(subst $(space),$(comma),$(addprefix linux/,$(ARCHES)))
.PHONY: docker-buildx
docker-buildx: image-binaries ## Build and push a multi-arch docker image for the manager.
	- $(CONTAINER_TOOL) buildx create --name forge-operator-builder
	$(CONTAINER_TOOL) buildx use forge-operator-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --tag ${IMG} .
	- $(CONTAINER_TOOL) buildx rm forge-operator-builder

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate dist/install.yaml (no CRDs: the operator applies them).
	mkdir -p dist
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/default > dist/install.yaml

# The chart's templates are regenerated from config/helm by Kubebuilder's
# helm/v2-alpha plugin; Chart.yaml, values.yaml, NOTES.txt, _helpers.tpl and
# the ServiceMonitor template are kept, so customise those (or config/).
# hack/helm-chart-patch.sh then applies the chart's own edits to the
# regenerated templates.
.PHONY: helm-chart
helm-chart: manifests kustomize kubebuilder ## Regenerate the Helm chart in dist/chart from config/helm.
	mkdir -p dist
	$(KUSTOMIZE) build config/helm > dist/chart-manifests.yaml
	$(KUBEBUILDER) edit --plugins=helm/v2-alpha --manifests=dist/chart-manifests.yaml
	hack/helm-chart-patch.sh $(HELM_CHART_DIR)

.PHONY: api-docs
api-docs: crd-ref-docs ## Regenerate the API reference in docs/reference/api.md from api/v1.
	$Q$(CRD_REF_DOCS) --source-path=./api/v1 --config=hack/crd-ref-docs/config.yaml \
		--templates-dir=hack/crd-ref-docs/templates --renderer=markdown \
		--output-path=docs/reference/api.md

.PHONY: docs-diagrams
docs-diagrams: ## Regenerate docs/img/*.drawio and their PNGs (needs the draw.io desktop app, or DRAWIO=<path>).
	$Qpython3 hack/diagrams/generate.py

.PHONY: helm-lint
helm-lint: helm ## Lint the Helm chart and render it with every option on.
	$(HELM) lint $(HELM_CHART_DIR)
	$(HELM) template test $(HELM_CHART_DIR) >/dev/null
	$(HELM) template test $(HELM_CHART_DIR) --set certManager.enabled=true --set prometheus.enabled=true \
		--set rbac.helpers.enabled=true >/dev/null
	$(HELM) template test $(HELM_CHART_DIR) --set metrics.enabled=false --set networkPolicy.enabled=false >/dev/null
	@# Overriding args keeps leader election, which can only be turned off
	@# with one replica, and prometheus without metrics renders no ServiceMonitor.
	$(HELM) template test $(HELM_CHART_DIR) --set 'manager.args={--watch-namespaces=git}' | grep -q -- '- --leader-elect'
	! $(HELM) template test $(HELM_CHART_DIR) --set manager.leaderElection=false >/dev/null 2>&1
	$(HELM) template test $(HELM_CHART_DIR) --set manager.leaderElection=false --set manager.replicas=1 >/dev/null
	! $(HELM) template test $(HELM_CHART_DIR) --set metrics.enabled=false --set prometheus.enabled=true | grep -q 'kind: ServiceMonitor'
	@# The cloud identities: ACK with Pod Identity and with IRSA, Config
	@# Connector, and Azure Service Operator, whose args reach the manager.
	$(HELM) template test $(HELM_CHART_DIR) --set cloud.aws.ack.enabled=true --set-string cloud.aws.ack.accountID=011122223333 \
		--set cloud.aws.ack.clusterName=eks --set cloud.aws.ack.clusterRegion=us-east-2 | grep -q -- '- --aws-permissions-boundary=arn:aws:iam::011122223333:policy/ForgeOperatorBoundary'
	$(HELM) template test $(HELM_CHART_DIR) --set cloud.aws.ack.enabled=true --set-string cloud.aws.ack.accountID=111122223333 \
		--set cloud.aws.ack.identity=irsa --set cloud.aws.ack.oidcProvider=oidc.eks.us-east-2.amazonaws.com/id/EXAMPLE | grep -q 'eks.amazonaws.com/role-arn'
	! $(HELM) template test $(HELM_CHART_DIR) --set cloud.aws.ack.enabled=true --set cloud.aws.ack.accountID=111122223333 >/dev/null 2>&1
	$(HELM) template test $(HELM_CHART_DIR) --set cloud.gcp.configConnector.enabled=true --set cloud.gcp.configConnector.projectID=example \
		--set-string cloud.gcp.configConnector.projectNumber=123456789012 | grep -q 'kind: IAMCustomRole'
	$(HELM) template test $(HELM_CHART_DIR) --set cloud.azure.serviceOperator.enabled=true --set cloud.azure.serviceOperator.subscriptionID=sub \
		--set cloud.azure.serviceOperator.resourceGroup=rg --set cloud.azure.serviceOperator.location=westeurope \
		--set cloud.azure.serviceOperator.oidcIssuer=https://issuer.example --set cloud.azure.serviceOperator.encryptionIdentityID=/enc \
		--set cloud.azure.serviceOperator.keyVaultID=/kv --set 'cloud.azure.serviceOperator.subnets={/subnet}' | grep -q 'name: AZURE_CLIENT_ID'

# CHART_VERSION is the release's chart version: VERSION without its "v".
CHART_VERSION = $(patsubst v%,%,$(VERSION))
# CHART_REPO is the OCI repository releases push the chart to.
CHART_REPO ?= oci://ghcr.io/hyperspike/charts

.PHONY: helm-package
helm-package: helm ## Package the chart for a release into dist/: make helm-package VERSION=v1.2.3
	@test -n "$(VERSION)" || { echo "VERSION is required, e.g. VERSION=v1.2.3"; exit 1; }
	$(HELM) package $(HELM_CHART_DIR) --version $(CHART_VERSION) --app-version $(VERSION) -d dist

.PHONY: helm-push
helm-push: helm-package ## Push the packaged chart to CHART_REPO (log in with helm registry login first).
	$(HELM) push dist/forge-operator-$(CHART_VERSION).tgz $(CHART_REPO)

.PHONY: helm-registry-login
helm-registry-login: helm ## Log helm in to a registry: HELM_REGISTRY, HELM_REGISTRY_USER and HELM_REGISTRY_PASSWORD.
	@echo "$$HELM_REGISTRY_PASSWORD" | $(HELM) registry login $(HELM_REGISTRY) -u "$$HELM_REGISTRY_USER" --password-stdin

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: minikube tunnel proxy minikube-destroy
minikube: ## Spool up a local minikube cluster for development
	$QK8S_VERSION=$(K8S_VERSION) \
	  CILIUM_VERSION=$(CILIUM_VERSION) \
	  CNPG=$(CNPG) \
		hack/minikube.sh
	$QTLS=$(TLS) \
	  PROMETHEUS=$(PROMETHEUS) \
	  VALKEY=$(VALKEY) \
	  CNPG=$(CNPG) \
		hack/quickstart.sh

minikube-destroy: ## Destroy the local minikube cluster
	$Q$(MINIKUBE) delete -p north

tunnel: ## turn on minikube's tunnel to test ingress and get UI access
	$Q$(MINIKUBE) tunnel -p north

registry-proxy: ## turn on a port to push locally built containers into the cluster
	$Q$(KUBECTL) port-forward --namespace kube-system service/registry 5000:80
prometheus-proxy: ## turn on a port to access The Prometheus UI
	$Q$(KUBECTL) port-forward --namespace kube-system service/prometheus 9090:9090

aws: ## Set an EKS cluster for development
	$Qpushd hack/aws && \
	tofu init && \
	tofu apply -auto-approve
aws-destroy: ## Destroy the development EKS cluster
	$Qpushd hack/aws && \
	tofu destroy -auto-approve
hack/aws/kubeconfig: aws
quickstart-aws: hack/aws/kubeconfig ## Set an EKS cluster for development
	$QKUBECONFIG=$< \
		TLS=$(TLS) \
		PROMETHEUS=$(PROMETHEUS) \
		VALKEY=$(VALKEY) \
		PROVIDER=aws \
		hack/quickstart.sh
	$Qecho export KUBECONFIG=$(shell pwd)/$<

gcp: ## Set a GKE cluster for development
	$Qpushd hack/gcp && \
	tofu init && \
	GOOGLE_PROJECT=$(shell cat hack/gcp/gcp-creds.json |jq -Mr .project_id) \
	tofu apply -auto-approve
gcp-destroy: ## Set a GKE cluster for development
	$Qpushd hack/gcp && \
	GOOGLE_PROJECT=$(shell cat hack/gcp/gcp-creds.json |jq -Mr .project_id) \
	tofu destroy -auto-approve
hack/gcp/kubeconfig: gcp
quickstart-gcp: hack/gcp/kubeconfig ## Set an EKS cluster for development
	$QKUBECONFIG=$< \
		TLS=$(TLS) \
		PROMETHEUS=$(PROMETHEUS) \
		VALKEY=$(VALKEY) \
		PROVIDER=gcp \
		hack/quickstart.sh
	$Qecho export KUBECONFIG=$(shell pwd)/$<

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
KUSTOMIZE ?= $(LOCALBIN)/kustomize-$(KUSTOMIZE_VERSION)
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen-$(CONTROLLER_TOOLS_VERSION)
ENVTEST ?= $(LOCALBIN)/setup-envtest-$(ENVTEST_VERSION)
GOLANGCI_LINT_BASE = $(LOCALBIN)/golangci-lint-$(GOLANGCI_LINT_VERSION)
# golangci-lint with the plugins in .custom-gcl.yml built in.
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint-$(GOLANGCI_LINT_VERSION)-custom
GOSEC ?= $(LOCALBIN)/gosec-$(GOSEC_VERSION)
HELM ?= $(LOCALBIN)/helm-$(HELM_VERSION)
KUBEBUILDER ?= $(LOCALBIN)/kubebuilder-$(KUBEBUILDER_VERSION)
CRD_REF_DOCS ?= $(LOCALBIN)/crd-ref-docs-$(CRD_REF_DOCS_VERSION)

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.3
CONTROLLER_TOOLS_VERSION ?= v0.23.0
ENVTEST_VERSION ?= release-0.25
GOLANGCI_LINT_VERSION ?= v2.15.0
GOSEC_VERSION ?= v2.30.0
HELM_VERSION ?= v4.3.2
KUBEBUILDER_VERSION ?= v4.16.0
CRD_REF_DOCS_VERSION ?= v0.3.0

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
golangci-lint: $(GOLANGCI_LINT) ## Build golangci-lint with the .custom-gcl.yml plugins locally if necessary.
$(GOLANGCI_LINT_BASE): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT_BASE),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,${GOLANGCI_LINT_VERSION})
$(GOLANGCI_LINT): $(GOLANGCI_LINT_BASE) .custom-gcl.yml
	@grep -q "^version: $(GOLANGCI_LINT_VERSION) " .custom-gcl.yml || \
		{ echo ".custom-gcl.yml's version doesn't match GOLANGCI_LINT_VERSION"; exit 1; }
	$Q$(GOLANGCI_LINT_BASE) custom --destination $(LOCALBIN) --name $(notdir $(GOLANGCI_LINT))
	@touch $(GOLANGCI_LINT)

.PHONY: helm
helm: $(HELM) ## Download helm locally if necessary.
$(HELM): $(LOCALBIN)
	$(call go-install-tool,$(HELM),helm.sh/helm/v4/cmd/helm,$(HELM_VERSION))

.PHONY: kubebuilder
kubebuilder: $(KUBEBUILDER) ## Download kubebuilder locally if necessary.
$(KUBEBUILDER): $(LOCALBIN)
	$(call go-install-tool,$(KUBEBUILDER),sigs.k8s.io/kubebuilder/v4,$(KUBEBUILDER_VERSION))

.PHONY: crd-ref-docs
crd-ref-docs: $(CRD_REF_DOCS) ## Download crd-ref-docs locally if necessary.
$(CRD_REF_DOCS): $(LOCALBIN)
	$(call go-install-tool,$(CRD_REF_DOCS),github.com/elastic/crd-ref-docs,$(CRD_REF_DOCS_VERSION))

.PHONY: gosec
gosec: $(GOSEC) ## Download gosec locally if necessary.
$(GOSEC): $(LOCALBIN)
	$(call go-install-tool,$(GOSEC),github.com/securego/gosec/v2/cmd/gosec,${GOSEC_VERSION})

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary (ideally with version)
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f $(1) ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
GOBIN=$(LOCALBIN) go install $${package} ;\
mv "$$(echo "$(1)" | sed "s/-$(3)$$//")" $(1) ;\
}
endef

##@ Helm Deployment

## Namespace to deploy the Helm release
HELM_NAMESPACE ?= forge-operator-system
## Name of the Helm release
HELM_RELEASE ?= forge-operator
## Path to the Helm chart directory
HELM_CHART_DIR ?= dist/chart
## Additional arguments to pass to helm commands
HELM_EXTRA_ARGS ?=

.PHONY: helm-deploy
helm-deploy: helm ## Deploy manager to the K8s cluster via Helm. Specify an image with IMG.
	@# Split IMG into repository and tag: a ":" is a tag only after the last
	@# "/" (before it, it is a registry port), and a digest stays whole in
	@# repository, which the chart then uses without a tag.
	IMG="$(IMG)"; repo="$$IMG"; tag=""; \
	case "$$IMG" in *@*) ;; *) case "$${IMG##*/}" in *:*) repo="$${IMG%:*}"; tag="$${IMG##*:}";; esac;; esac; \
	$(HELM) upgrade --install $(HELM_RELEASE) $(HELM_CHART_DIR) \
		--namespace $(HELM_NAMESPACE) \
		--create-namespace \
		--set manager.image.repository="$$repo" \
		--set manager.image.tag="$$tag" \
		--wait \
		--timeout 5m \
		$(HELM_EXTRA_ARGS)

.PHONY: helm-uninstall
helm-uninstall: helm ## Uninstall the Helm release from the K8s cluster.
	$(HELM) uninstall $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)

.PHONY: helm-status
helm-status: helm ## Show Helm release status.
	$(HELM) status $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)

.PHONY: helm-history
helm-history: helm ## Show Helm release history.
	$(HELM) history $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)

.PHONY: helm-rollback
helm-rollback: helm ## Rollback to previous Helm release.
	$(HELM) rollback $(HELM_RELEASE) --namespace $(HELM_NAMESPACE)
