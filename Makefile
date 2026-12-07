# Key environment variables (all optional, shown with defaults):
#   REGISTRY=quay.io            Container image registry
#   REGISTRY_ORG=kubev2v        Registry organization / namespace
#   REGISTRY_TAG=devel          Image tag for builds and bundles
#   NAMESPACE=konveyor-forklift Target Kubernetes namespace for deployment
#   PLATFORM=linux/amd64        Container build platform (linux/amd64 or linux/arm64)
#   CONTAINER_RUNTIME=          Force docker or podman (auto-detected if empty)

.DEFAULT_GOAL := help

GOOS ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)
GOPATH ?= $(shell go env GOPATH)
GOBIN ?= $(GOPATH)/bin
# GO111MODULE is enabled by default in modern Go; uncomment to force
# GO111MODULE = on

ENVTEST_K8S_VERSION = 1.31.0
ENVTEST_VERSION ?= release-0.19

CONTAINER_RUNTIME ?=

ifeq ($(CONTAINER_RUNTIME),)
# Try Docker first (better Rosetta 2 support on macOS ARM64)
CONTAINER_CMD ?= $(shell command -v docker 2>/dev/null)
ifeq ($(CONTAINER_CMD),)
CONTAINER_CMD := $(shell command -v podman 2>/dev/null)
endif
CONTAINER_RUNTIME=$(shell basename $(CONTAINER_CMD))
else
CONTAINER_CMD := $(shell command -v $(CONTAINER_RUNTIME) 2>/dev/null)
endif

# Platform for container builds, default is amd64
# To explicitly set platform:
#   make build-controller-image PLATFORM=linux/amd64
#   make build-controller-image PLATFORM=linux/arm64
PLATFORM ?= linux/amd64
ifneq ($(PLATFORM),)
PLATFORM_FLAG := --platform $(PLATFORM)
else
PLATFORM_FLAG :=
endif

# Docker buildx adds attestation manifests by default, turning single-platform
# images into manifest lists. This breaks `docker manifest create` which expects
# plain images. Disable provenance to keep images as single-platform manifests.
ifeq ($(CONTAINER_RUNTIME),docker)
PLATFORM_FLAG += --provenance=false
endif

# Extract architecture from PLATFORM for image tag suffix
# e.g., linux/amd64 -> amd64, linux/arm64 -> arm64
PLATFORM_ARCH ?= $(shell echo $(PLATFORM) | cut -d'/' -f2)
PLATFORM_SUFFIX := -$(PLATFORM_ARCH)

REGISTRY ?= quay.io
REGISTRY_ORG ?= kubev2v
REGISTRY_TAG ?= devel

VERSION ?= 99.0.0
GIT_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +'%Y-%m-%dT%H:%M:%SZ')
BUILD_LABEL_ARGS := --build-arg GIT_COMMIT=$(GIT_COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE)
NAMESPACE ?= konveyor-forklift
OPERATOR_NAME ?= forklift-operator
CHANNELS ?= development
DEFAULT_CHANNEL ?= development
CATALOG_NAMESPACE ?= konveyor-forklift
CATALOG_NAME ?= forklift-catalog
CATALOG_DISPLAY_NAME ?= Konveyor Forklift
CATALOG_PUBLISHER ?= Community

# Defaults for local development
VSPHERE_OS_MAP ?= forklift-virt-customize
OVIRT_OS_MAP ?= forklift-ovirt-osmap
VIRT_CUSTOMIZE_MAP ?= forklift-virt-customize
METRICS_PORT ?= 8888
METRICS_PORT_INVENTORY ?= 8889
INVENTORY_SERVICE_SCHEME ?= http

# Use OPM_OPTS="--use-http" when using a non HTTPS registry
# Use OPM_OPTS="--skip-tls-verify" when using an HTTPS registry with self-signed certificate
OPM_OPTS ?=

# By default use the controller gen installed by the
# 'controller-gen' target
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen

# By default use the operator-sdk installed by the
# 'operator-sdk' target
OPERATOR_SDK ?= $(LOCALBIN)/operator-sdk
OPERATOR_SDK_VERSION ?= v1.42.3

# By default use the kubectl installed by the
# 'kubectl' target
DEFAULT_KUBECTL = $(GOBIN)/kubectl
KUBECTL ?= $(DEFAULT_KUBECTL)

# By default use the kustomize installed by the
# 'kustomize' target
DEFAULT_KUSTOMIZE = $(GOBIN)/kustomize
KUSTOMIZE ?= $(DEFAULT_KUSTOMIZE)

# Local bin directory for tools
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)


# By default use the envtest installed by the
# 'envtest' target
ENVTEST ?= $(LOCALBIN)/setup-envtest

# Image URLs to use all building/pushing image targets
# Each build image target overrides the variable of that image
# This is used for the bundle build so we don't need to build all images
# So the bundle will point to latest available images and to those which were built.
# Example: REGISTRY_ORG=mnecas0 make build-controller-image build-operator-bundle-image
# This will build controller and bundle pointing to that controller

### Components
CONTROLLER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-controller:$(REGISTRY_TAG)
API_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-api:$(REGISTRY_TAG)
VALIDATION_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-validation:$(REGISTRY_TAG)
VIRT_V2V_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-virt-v2v:$(REGISTRY_TAG)
VIRT_V2V_IMAGE_RHEL9 ?= $(VIRT_V2V_RHEL9KERNEL_IMAGE)
# RHEL 10 userspace + RHEL 9 kernel (XFSv4 + NFC)
VIRT_V2V_RHEL9KERNEL_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-virt-v2v-rhel9kernel:$(REGISTRY_TAG)
OPERATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-operator:$(REGISTRY_TAG)
POPULATOR_CONTROLLER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/populator-controller:$(REGISTRY_TAG)
OVIRT_POPULATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/ovirt-populator:$(REGISTRY_TAG)
OPENSTACK_POPULATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/openstack-populator:$(REGISTRY_TAG)
NUTANIX_NFS_POPULATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/nutanix-nfs-populator:$(REGISTRY_TAG)
NUTANIX_HTTP_POPULATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/nutanix-http-populator:$(REGISTRY_TAG)
OVA_PROVIDER_SERVER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-ova-provider-server:$(REGISTRY_TAG)
HYPERV_PROVIDER_SERVER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-hyperv-provider-server:$(REGISTRY_TAG)
OVA_PROXY_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-ova-proxy:$(REGISTRY_TAG)
CLI_DOWNLOAD_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-cli-download:$(REGISTRY_TAG)
VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/vsphere-copy-offload-populator:$(REGISTRY_TAG)
DEEP_INSPECTION_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-deep-inspection:$(REGISTRY_TAG)
COPY_APPLIANCE_TEMPLATE_BUILDER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/copy-appliance-template-builder:$(REGISTRY_TAG)
NBD_CONTAINER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/nbd-container:$(REGISTRY_TAG)

### OLM
OPERATOR_BUNDLE_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-operator-bundle:$(REGISTRY_TAG)
OPERATOR_INDEX_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-operator-index:$(REGISTRY_TAG)

### External images
# These are built in separate repositories but referenced by the bundle
MUST_GATHER_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-must-gather:$(REGISTRY_TAG)
UI_PLUGIN_IMAGE ?= $(REGISTRY)/$(REGISTRY_ORG)/forklift-console-plugin:$(REGISTRY_TAG)

# Golangci-lint version
GOLANGCI_LINT_VERSION ?= v2.12
GOLANGCI_LINT_BIN ?= $(GOBIN)/golangci-lint

##@ Main Targets

.PHONY: help
help: ## Show this help message
	@printf "\n\033[1mForklift – VM migration toolkit (VMware, oVirt, OpenStack, OVA → KubeVirt)\033[0m\n"
	@printf "\n\033[1mQuick start:\033[0m\n"
	@printf "  make all                  Run tests and build the controller binary\n"
	@printf "  make ci                   Run the full CI pipeline\n"
	@printf "  make build-all-images     Build every container image\n"
	@printf "\n\033[1mKey environment variables (all optional, shown with defaults):\033[0m\n"
	@printf "  \033[36m%-28s\033[0m %s\n" "REGISTRY=quay.io"            "Container image registry"
	@printf "  \033[36m%-28s\033[0m %s\n" "REGISTRY_ORG=kubev2v"        "Registry organization / namespace"
	@printf "  \033[36m%-28s\033[0m %s\n" "REGISTRY_TAG=devel"          "Image tag for builds and bundles"
	@printf "  \033[36m%-28s\033[0m %s\n" "NAMESPACE=konveyor-forklift" "Target Kubernetes namespace for deployment"
	@printf "  \033[36m%-28s\033[0m %s\n" "PLATFORM=linux/amd64"        "Container build platform (linux/amd64 or linux/arm64)"
	@printf "  \033[36m%-28s\033[0m %s\n" "CONTAINER_RUNTIME="          "Force docker or podman (auto-detected if empty)"
	@printf "\n\033[1mExample:\033[0m  REGISTRY_ORG=myuser make build-controller-image push-controller-image\n"
	@awk 'BEGIN {FS = ":.*##"; printf "\n\033[1mTargets:\033[0m\n"} \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } \
		/^[a-zA-Z_0-9-]+:.*?## / { printf "  \033[36m%-40s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: ci
ci: all tidy vendor generate-verify lint ## Run full CI pipeline

.PHONY: all
all: test forklift-controller ## Run tests and build controller binary

##@ Testing

# Download setup-envtest locally if necessary.
.PHONY: envtest
envtest: $(ENVTEST) ## Install setup-envtest tool
$(ENVTEST): $(LOCALBIN)
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)

test: generate fmt vet manifests validation-test ## Run unit tests with coverage
	go test -coverprofile=cover.out ./pkg/... ./cmd/...

e2e-sanity: e2e-sanity-ovirt e2e-sanity-vsphere ## Run all e2e sanity suites

e2e-sanity-ovirt: ## Run oVirt e2e tests
	KUBEVIRT_CLIENT_GO_SCHEME_REGISTRATION_VERSION=v1 go test ./tests/suit -v -ginkgo.focus ".*oVirt.*|.*Forklift.*"

e2e-sanity-vsphere: ## Run vSphere e2e tests
	go test ./tests/suit -v -ginkgo.focus ".*vSphere.*"

e2e-sanity-openstack: ## Run OpenStack e2e tests
	go test ./tests/suit -v -ginkgo.focus ".*Migration tests for OpenStack.*"

e2e-sanity-openstack-extended: ## Run OpenStack extended e2e tests
	sudo bash -c 'grep -qE "^[[:space:]]*127\.0\.0\.1[[:space:]]+packstack\.konveyor-forklift(\s|$$)" /etc/hosts || echo "127.0.0.1 packstack.konveyor-forklift" >> /etc/hosts'
	go test ./tests/suit -v -ginkgo.focus ".*Migration Extended tests for OpenStack.*" -ginkgo.parallel.total 1

e2e-sanity-ova: ## Run OVA e2e tests
	go test ./tests/suit -v -ginkgo.focus ".*OVA.*"

.PHONY: validation-test
validation-test: opa-bin ## Run OPA validation policy tests
	ENVIRONMENT=test ${OPA} test validation/policies --explain fails

# CRD API changelog (hack/crd_changelog_diff.py)
TO_REF ?= HEAD
# Set SHOW_CHANGE_DIFFS=1 to pass --show-change-diffs (large output)
SHOW_CHANGE_DIFFS ?=

.PHONY: crd-api-changelog
crd-api-changelog: ## Print CRD API changelog as Markdown (optional FROM_REF, default latest v* tag; TO_REF default HEAD)
	python3 hack/crd_changelog_diff.py $(if $(FROM_REF),--from-ref "$(FROM_REF)",) --to-ref "$(TO_REF)" $(if $(filter 1 true yes,$(SHOW_CHANGE_DIFFS)),--show-change-diffs,)

.PHONY: integration-test
integration-test: generate fmt vet manifests envtest ## Run integration tests with envtest
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) -i --bin-dir $(LOCALBIN) -p path)" go test ./pkg/controller/migration/... -coverprofile cover.out

##@ Build & Development

forklift-controller: generate fmt vet ## Build the forklift-controller binary
	go build -o bin/forklift-controller github.com/kubev2v/forklift/cmd/forklift-controller

# Ensure temporary directories for forklift services
.PHONY: ensure-temp-dirs
ensure-temp-dirs:
	install -d -m 700 /tmp/forklift-controller
	install -d -m 700 /tmp/forklift-inventory

.PHONY: run
run: generate fmt vet ensure-temp-dirs ## Run controller locally against cluster
	VSPHERE_OS_MAP=$(VSPHERE_OS_MAP) \
	OVIRT_OS_MAP=$(OVIRT_OS_MAP) \
	VIRT_V2V_IMAGE=$(VIRT_V2V_IMAGE) \
	VIRT_CUSTOMIZE_MAP=$(VIRT_CUSTOMIZE_MAP) \
	METRICS_PORT=$(METRICS_PORT) \
	AUTH_REQUIRED=false \
	INVENTORY_SERVICE_SCHEME=$(INVENTORY_SERVICE_SCHEME) \
	WORKING_DIR=/tmp/forklift-controller \
		KUBEVIRT_CLIENT_GO_SCHEME_REGISTRATION_VERSION=v1 go run ./cmd/forklift-controller/main.go

.PHONY: run-inventory
run-inventory: generate fmt vet ensure-temp-dirs ## Run inventory service locally against cluster
	VSPHERE_OS_MAP=$(VSPHERE_OS_MAP) \
	OVIRT_OS_MAP=$(OVIRT_OS_MAP) \
	VIRT_V2V_IMAGE=$(VIRT_V2V_IMAGE) \
	VIRT_CUSTOMIZE_MAP=$(VIRT_CUSTOMIZE_MAP) \
	METRICS_PORT=$(METRICS_PORT_INVENTORY) \
	ROLE=inventory \
	AUTH_REQUIRED=false \
	INVENTORY_SERVICE_SCHEME=$(INVENTORY_SERVICE_SCHEME) \
	WORKING_DIR=/tmp/forklift-inventory \
		KUBEVIRT_CLIENT_GO_SCHEME_REGISTRATION_VERSION=v1 go run ./cmd/forklift-controller/main.go

.PHONY: dist-cli
dist-cli: ## Build kubectl-mtv release archives for all platforms
	$(MAKE) -C cmd/kubectl-mtv dist-all

##@ Code Generation & Quality

fmt: ## Run go fmt
	go fmt ./pkg/... ./cmd/...

vet: ## Run go vet
	go vet ./pkg/... ./cmd/...

tidy: ## Run go mod tidy
	go mod tidy

vendor: ## Run go mod vendor
	go mod vendor

generate: controller-gen ## Generate deepcopy and CRD code
	$(CONTROLLER_GEN) object:headerFile="./hack/boilerplate.go.txt" paths="./pkg/apis/..."

generate-verify: generate ## Verify generated code is up to date
	./hack/verify-generate.sh

##@ Kubernetes Manifests

.PHONY: manifests
manifests: controller-gen ## Generate CRD and webhook manifests
	$(CONTROLLER_GEN) crd:allowDangerousTypes=true rbac:roleName=manager-role webhook paths="./pkg/apis/..." output:dir=operator/config/crd/bases

.PHONY: generate-csv
generate-csv: operator-sdk ## Generate CSV specDescriptors from Go markers
	cd operator && $(OPERATOR_SDK) generate kustomize manifests \
		--plugins go.kubebuilder.io/v4 --package $(OPERATOR_NAME) \
		--apis-dir ../pkg/apis --interactive=false -q

MANIFEST_VARS = $${CSV_NAME} $${CSV_DISPLAYNAME} $${NAMESPACE} $${CSV_CERTIFIED} $${CSV_SUPPORT} $${MAINTAINER_NAME} $${MAINTAINER_EMAIL} $${PROVIDER} $${DOCS_LINK_NAME} $${DOCS_LINK_URL}

.PHONY: generate-manifests
generate-manifests: kubectl manifests ## Generate upstream and downstream manifests
	. operator/streams/upstream/operator.conf && \
		$(KUBECTL) kustomize operator/streams/upstream | envsubst '$(MANIFEST_VARS)' > operator/.upstream_manifests
	. operator/streams/downstream/operator.conf && \
		$(KUBECTL) kustomize operator/streams/downstream | envsubst '$(MANIFEST_VARS)' > operator/.downstream_manifests

.PHONY: update-manifests
update-manifests: generate generate-csv generate-manifests ## Regenerate all code and manifests
	@echo "All manifests updated successfully!"
	@echo "  - Upstream deployment: operator/.upstream_manifests"
	@echo "  - Downstream deployment: operator/.downstream_manifests"

.PHONY: install
install: manifests kubectl ## Install CRDs into cluster
	$(KUBECTL) apply -k operator/config/crd

##@ Container Images

build-controller-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(CONTROLLER_IMAGE)$(PLATFORM_SUFFIX) -f build/forklift-controller/Containerfile .

push-controller-image: build-controller-image
	$(CONTAINER_CMD) push $(CONTROLLER_IMAGE)$(PLATFORM_SUFFIX)

build-api-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(API_IMAGE)$(PLATFORM_SUFFIX) -f build/forklift-api/Containerfile .

push-api-image: build-api-image
	$(CONTAINER_CMD) push $(API_IMAGE)$(PLATFORM_SUFFIX)

build-validation-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) --build-arg TARGETARCH=$(PLATFORM_ARCH) -t $(VALIDATION_IMAGE)$(PLATFORM_SUFFIX) -f build/validation/Containerfile .

push-validation-image: build-validation-image
	$(CONTAINER_CMD) push $(VALIDATION_IMAGE)$(PLATFORM_SUFFIX)

build-operator-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OPERATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/forklift-operator/Containerfile .

push-operator-image: build-operator-image
	$(CONTAINER_CMD) push $(OPERATOR_IMAGE)$(PLATFORM_SUFFIX)

VIRTIO_WIN_LEGACY_PREFETCH := build/virt-v2v/prefetch
VIRTIO_WIN_LEGACY_RPM := $(VIRTIO_WIN_LEGACY_PREFETCH)/virtio-win-0.1.160-1.noarch.rpm
KERNEL_MODULES_INTERNAL_RPM := $(VIRTIO_WIN_LEGACY_PREFETCH)/kernel-modules-internal-6.12.0-279.el10.x86_64.rpm

fetch-virtio-win-legacy:
	bash build/virt-v2v/scripts/fetch-virtio-win-legacy.sh

fetch-kernel-modules-internal:
	bash build/virt-v2v/scripts/fetch-kernel-modules-internal.sh

ensure-virtio-win-legacy:
	@if [ -s "$(VIRTIO_WIN_LEGACY_RPM)" ]; then :; \
	elif ls build/virt-v2v/prefetch/virtio-win-*.noarch.rpm >/dev/null 2>&1; then :; \
	else bash build/virt-v2v/scripts/fetch-virtio-win-legacy.sh || \
		echo "Note: legacy virtio-win RPM not prefetched; the winlegacyiso stage will fail without it."; fi

ensure-kernel-modules-internal:
	@if [ -s "$(KERNEL_MODULES_INTERNAL_RPM)" ]; then :; \
	elif ls build/virt-v2v/prefetch/kernel-modules-internal-*.x86_64.rpm >/dev/null 2>&1; then :; \
	else bash build/virt-v2v/scripts/fetch-kernel-modules-internal.sh || \
		echo "Note: kernel-modules-internal RPM not prefetched; the runtime stage will fail without it."; fi

build-virt-v2v-image: check_container_runtime ensure-virtio-win-legacy ensure-kernel-modules-internal
	# virt-v2v dependencies (libguestfs, nbdkit, etc.) are AMD64-only
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: virt-v2v image build is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping virt-v2v image build."; \
	else \
		$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) \
			-t $(VIRT_V2V_IMAGE)$(PLATFORM_SUFFIX) -f build/virt-v2v/Containerfile .; \
	fi

push-virt-v2v-image: build-virt-v2v-image
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: virt-v2v image push is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping virt-v2v image push."; \
	else \
		$(CONTAINER_CMD) push $(VIRT_V2V_IMAGE)$(PLATFORM_SUFFIX); \
	fi

build-virt-v2v-rhel9kernel-image: check_container_runtime ensure-virtio-win-legacy
	# RHEL 10.2 virt-v2v (NFC aware) with the RHEL 9 kernel;
	# see build/virt-v2v-rhel9kernel/README.md
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: virt-v2v image build is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping virt-v2v rhel9kernel image build."; \
	else \
		$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) \
			-t $(VIRT_V2V_RHEL9KERNEL_IMAGE)$(PLATFORM_SUFFIX) \
			-f build/virt-v2v-rhel9kernel/Containerfile .; \
	fi

push-virt-v2v-rhel9kernel-image: build-virt-v2v-rhel9kernel-image
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: virt-v2v image push is only supported on amd64 platform."; \
	else \
		$(CONTAINER_CMD) push $(VIRT_V2V_RHEL9KERNEL_IMAGE)$(PLATFORM_SUFFIX); \
	fi

build-operator-bundle-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) \
		-t $(OPERATOR_BUNDLE_IMAGE)$(PLATFORM_SUFFIX) \
		-f build/forklift-operator-bundle/Containerfile . \
		--build-arg STREAM=dev \
		--build-arg VERSION=$(VERSION) \
		--build-arg CONTROLLER_IMAGE=$(CONTROLLER_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg API_IMAGE=$(API_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg VALIDATION_IMAGE=$(VALIDATION_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg VIRT_V2V_IMAGE=$(VIRT_V2V_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg OPERATOR_IMAGE=$(OPERATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg POPULATOR_CONTROLLER_IMAGE=$(POPULATOR_CONTROLLER_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg OVIRT_POPULATOR_IMAGE=$(OVIRT_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg OPENSTACK_POPULATOR_IMAGE=$(OPENSTACK_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg NUTANIX_NFS_POPULATOR_IMAGE=$(NUTANIX_NFS_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg MUST_GATHER_IMAGE=$(MUST_GATHER_IMAGE) \
		--build-arg UI_PLUGIN_IMAGE=$(UI_PLUGIN_IMAGE) \
		--build-arg CLI_DOWNLOAD_IMAGE=$(CLI_DOWNLOAD_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg OVA_PROVIDER_SERVER_IMAGE=$(OVA_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg HYPERV_PROVIDER_SERVER_IMAGE=$(HYPERV_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg OVA_PROXY_IMAGE=$(OVA_PROXY_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE=$(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg NUTANIX_HTTP_POPULATOR_IMAGE=$(NUTANIX_HTTP_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg VIRT_V2V_IMAGE_RHEL9=$(VIRT_V2V_IMAGE_RHEL9)$(PLATFORM_SUFFIX) \
		--build-arg COPY_APPLIANCE_TEMPLATE_BUILDER_IMAGE=$(COPY_APPLIANCE_TEMPLATE_BUILDER_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg NBD_CONTAINER_IMAGE=$(NBD_CONTAINER_IMAGE)$(PLATFORM_SUFFIX)

push-operator-bundle-image: build-operator-bundle-image
	$(CONTAINER_CMD) push $(OPERATOR_BUNDLE_IMAGE)$(PLATFORM_SUFFIX)

build-operator-index-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OPERATOR_INDEX_IMAGE)$(PLATFORM_SUFFIX) -f build/forklift-operator-index/Containerfile . \
		--build-arg VERSION=$(VERSION) \
		--build-arg OPERATOR_BUNDLE_IMAGE=$(OPERATOR_BUNDLE_IMAGE)$(PLATFORM_SUFFIX) \
		--build-arg CHANNELS=$(CHANNELS) \
		--build-arg DEFAULT_CHANNEL=$(DEFAULT_CHANNEL) \
		--build-arg OPM_OPTS=$(OPM_OPTS)

push-operator-index-image: build-operator-index-image
	$(CONTAINER_CMD) push $(OPERATOR_INDEX_IMAGE)$(PLATFORM_SUFFIX)

build-operator-bundle-image-multiarch: check_container_runtime
	$(MAKE) build-operator-bundle-image PLATFORM_SUFFIX=

push-operator-bundle-image-multiarch: build-operator-bundle-image-multiarch
	$(CONTAINER_CMD) push $(OPERATOR_BUNDLE_IMAGE)

build-operator-index-image-multiarch: check_container_runtime
	$(MAKE) build-operator-index-image PLATFORM_SUFFIX=

push-operator-index-image-multiarch: build-operator-index-image-multiarch
	$(CONTAINER_CMD) push $(OPERATOR_INDEX_IMAGE)

build-populator-controller-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(POPULATOR_CONTROLLER_IMAGE)$(PLATFORM_SUFFIX) -f build/populator-controller/Containerfile .

push-populator-controller-image: build-populator-controller-image
	$(CONTAINER_CMD) push $(POPULATOR_CONTROLLER_IMAGE)$(PLATFORM_SUFFIX)

build-ovirt-populator-image: check_container_runtime
	# ovirt-populator dependencies (python3-ovirt-engine-sdk4, ovirt-imageio-client) are AMD64-only
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: ovirt-populator image build is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping ovirt-populator image build."; \
	else \
		$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OVIRT_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/ovirt-populator/Containerfile-upstream .; \
	fi

push-ovirt-populator-image: build-ovirt-populator-image
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: ovirt-populator image push is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping ovirt-populator image push."; \
	else \
		$(CONTAINER_CMD) push $(OVIRT_POPULATOR_IMAGE)$(PLATFORM_SUFFIX); \
	fi

build-openstack-populator-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OPENSTACK_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/openstack-populator/Containerfile .

push-openstack-populator-image: build-openstack-populator-image
	$(CONTAINER_CMD) push $(OPENSTACK_POPULATOR_IMAGE)$(PLATFORM_SUFFIX)

build-nutanix-nfs-populator-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(NUTANIX_NFS_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/nutanix-nfs-populator/Containerfile .

push-nutanix-nfs-populator-image: build-nutanix-nfs-populator-image
	$(CONTAINER_CMD) push $(NUTANIX_NFS_POPULATOR_IMAGE)$(PLATFORM_SUFFIX)
build-nutanix-http-populator-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(NUTANIX_HTTP_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/nutanix-http-populator/Containerfile .

push-nutanix-http-populator-image: build-nutanix-http-populator-image
	$(CONTAINER_CMD) push $(NUTANIX_HTTP_POPULATOR_IMAGE)$(PLATFORM_SUFFIX)

build-vsphere-copy-offload-populator-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)$(PLATFORM_SUFFIX) -f build/vsphere-copy-offload-populator/Containerfile .

push-vsphere-copy-offload-populator-image: build-vsphere-copy-offload-populator-image
	$(CONTAINER_CMD) push $(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)$(PLATFORM_SUFFIX)

build-copy-appliance-template-builder-image: check_container_runtime
	# libguestfs appliance generation is AMD64-only
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: copy-appliance-template-builder image build is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping copy-appliance-template-builder image build."; \
	else \
		$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) \
			--build-arg USE_BSDTAR=$$([ "$$(uname -s)" = Darwin ] && echo true || echo false) \
			-t $(COPY_APPLIANCE_TEMPLATE_BUILDER_IMAGE)$(PLATFORM_SUFFIX) \
			-f build/copy-appliance-template/Containerfile.builder .; \
	fi

push-copy-appliance-template-builder-image: build-copy-appliance-template-builder-image
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: copy-appliance-template-builder image push is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping copy-appliance-template-builder image push."; \
	else \
		$(CONTAINER_CMD) push $(COPY_APPLIANCE_TEMPLATE_BUILDER_IMAGE)$(PLATFORM_SUFFIX); \
	fi

build-nbd-container-image: check_container_runtime ## Build nbdkit container image loaded onto copy appliances
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(NBD_CONTAINER_IMAGE)$(PLATFORM_SUFFIX) -f build/nbd-container/Containerfile .

push-nbd-container-image: build-nbd-container-image ## Push nbd-container image
	$(CONTAINER_CMD) push $(NBD_CONTAINER_IMAGE)$(PLATFORM_SUFFIX)

build-ova-provider-server-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OVA_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX) -f build/ova-provider-server/Containerfile .

push-ova-provider-server-image: build-ova-provider-server-image
	$(CONTAINER_CMD) push $(OVA_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX)

build-hyperv-provider-server-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(HYPERV_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX) -f build/hyperv-provider-server/Containerfile .

push-hyperv-provider-server-image: build-hyperv-provider-server-image
	$(CONTAINER_CMD) push $(HYPERV_PROVIDER_SERVER_IMAGE)$(PLATFORM_SUFFIX)

build-cli-download-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(CLI_DOWNLOAD_IMAGE)$(PLATFORM_SUFFIX) -f build/forklift-cli-download/Containerfile .

push-cli-download-image: build-cli-download-image
	$(CONTAINER_CMD) push $(CLI_DOWNLOAD_IMAGE)$(PLATFORM_SUFFIX)

build-ova-proxy-image: check_container_runtime
	$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(OVA_PROXY_IMAGE)$(PLATFORM_SUFFIX) -f build/ova-proxy/Containerfile .

push-ova-proxy-image: build-ova-proxy-image
	$(CONTAINER_CMD) push $(OVA_PROXY_IMAGE)$(PLATFORM_SUFFIX)

build-deep-inspection-image: check_container_runtime ## Build forklift-deep-inspection (virt-inspector + VDDK) container image
	# libguestfs/virt tools stack is AMD64-only
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: deep-inspection image build is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping deep-inspection image build."; \
	else \
		$(CONTAINER_CMD) build $(PLATFORM_FLAG) $(BUILD_LABEL_ARGS) -t $(DEEP_INSPECTION_IMAGE)$(PLATFORM_SUFFIX) -f build/deep-inspection/Containerfile .; \
	fi

push-deep-inspection-image: build-deep-inspection-image ## Push forklift-deep-inspection image
	@if [ "$(PLATFORM_ARCH)" != "amd64" ]; then \
		echo "Notice: deep-inspection image push is only supported on amd64 platform."; \
		echo "Current platform: $(PLATFORM) - skipping deep-inspection image push."; \
	else \
		$(CONTAINER_CMD) push $(DEEP_INSPECTION_IMAGE)$(PLATFORM_SUFFIX); \
	fi

build-all-images: ## Build all container images
# NOTE: build-deep-inspection-image is excluded until build/deep-inspection/Containerfile-upstream exists
build-all-images: build-api-image \
                  build-controller-image \
                  build-validation-image \
                  build-operator-image \
                  build-virt-v2v-image \
                  build-virt-v2v-rhel9kernel-image \
                  build-populator-controller-image \
                  build-ovirt-populator-image \
                  build-openstack-populator-image\
                  build-nutanix-http-populator-image\
                  build-vsphere-copy-offload-populator-image\
                  build-copy-appliance-template-builder-image \
                  build-nbd-container-image \
                  build-ova-provider-server-image \
                  build-hyperv-provider-server-image \
                  build-cli-download-image \
                  build-ova-proxy-image \
                  build-operator-bundle-image \
                  build-operator-index-image

push-all-images: ## Push all container images
# NOTE: push-deep-inspection-image is excluded until build/deep-inspection/Containerfile-upstream exists
push-all-images:  push-api-image \
                  push-controller-image \
                  push-validation-image \
                  push-operator-image \
                  push-virt-v2v-image \
                  push-virt-v2v-rhel9kernel-image \
                  push-populator-controller-image \
                  push-ovirt-populator-image \
                  push-openstack-populator-image\
                  push-nutanix-http-populator-image\
                  push-vsphere-copy-offload-populator-image\
                  push-copy-appliance-template-builder-image \
                  push-nbd-container-image \
                  push-ova-provider-server-image \
                  push-hyperv-provider-server-image \
                  push-cli-download-image \
                  push-ova-proxy-image \
                  push-operator-bundle-image \
                  push-operator-index-image

##@ Multi-Architecture Manifests

push-controller-image-manifest:
	$(CONTAINER_CMD) manifest rm $(CONTROLLER_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(CONTROLLER_IMAGE) \
		$(CONTROLLER_IMAGE)-amd64 \
		$(CONTROLLER_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(CONTROLLER_IMAGE)

push-api-image-manifest:
	$(CONTAINER_CMD) manifest rm $(API_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(API_IMAGE) \
		$(API_IMAGE)-amd64 \
		$(API_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(API_IMAGE)

push-validation-image-manifest:
	$(CONTAINER_CMD) manifest rm $(VALIDATION_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(VALIDATION_IMAGE) \
		$(VALIDATION_IMAGE)-amd64 \
		$(VALIDATION_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(VALIDATION_IMAGE)

push-operator-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OPERATOR_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OPERATOR_IMAGE) \
		$(OPERATOR_IMAGE)-amd64 \
		$(OPERATOR_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OPERATOR_IMAGE)

push-virt-v2v-image-manifest:
	$(CONTAINER_CMD) manifest rm $(VIRT_V2V_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(VIRT_V2V_IMAGE) \
		$(VIRT_V2V_IMAGE)-amd64
	$(CONTAINER_CMD) manifest push $(VIRT_V2V_IMAGE)

push-virt-v2v-rhel9kernel-image-manifest:
	$(CONTAINER_CMD) manifest rm $(VIRT_V2V_RHEL9KERNEL_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(VIRT_V2V_RHEL9KERNEL_IMAGE) \
		$(VIRT_V2V_RHEL9KERNEL_IMAGE)-amd64
	$(CONTAINER_CMD) manifest push $(VIRT_V2V_RHEL9KERNEL_IMAGE)

push-populator-controller-image-manifest:
	$(CONTAINER_CMD) manifest rm $(POPULATOR_CONTROLLER_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(POPULATOR_CONTROLLER_IMAGE) \
		$(POPULATOR_CONTROLLER_IMAGE)-amd64 \
		$(POPULATOR_CONTROLLER_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(POPULATOR_CONTROLLER_IMAGE)

push-ovirt-populator-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OVIRT_POPULATOR_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OVIRT_POPULATOR_IMAGE) \
		$(OVIRT_POPULATOR_IMAGE)-amd64
	$(CONTAINER_CMD) manifest push $(OVIRT_POPULATOR_IMAGE)

push-openstack-populator-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OPENSTACK_POPULATOR_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OPENSTACK_POPULATOR_IMAGE) \
		$(OPENSTACK_POPULATOR_IMAGE)-amd64 \
		$(OPENSTACK_POPULATOR_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OPENSTACK_POPULATOR_IMAGE)

push-vsphere-copy-offload-populator-image-manifest:
	$(CONTAINER_CMD) manifest rm $(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE) \
		$(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)-amd64 \
		$(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(VSPHERE_COPY_OFFLOAD_POPULATOR_IMAGE)

push-nutanix-http-populator-image-manifest:
	$(CONTAINER_CMD) manifest rm $(NUTANIX_HTTP_POPULATOR_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(NUTANIX_HTTP_POPULATOR_IMAGE) \
		$(NUTANIX_HTTP_POPULATOR_IMAGE)-amd64 \
		$(NUTANIX_HTTP_POPULATOR_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(NUTANIX_HTTP_POPULATOR_IMAGE)

push-ova-provider-server-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OVA_PROVIDER_SERVER_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OVA_PROVIDER_SERVER_IMAGE) \
		$(OVA_PROVIDER_SERVER_IMAGE)-amd64 \
		$(OVA_PROVIDER_SERVER_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OVA_PROVIDER_SERVER_IMAGE)

push-hyperv-provider-server-image-manifest:
	$(CONTAINER_CMD) manifest rm $(HYPERV_PROVIDER_SERVER_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(HYPERV_PROVIDER_SERVER_IMAGE) \
		$(HYPERV_PROVIDER_SERVER_IMAGE)-amd64 \
		$(HYPERV_PROVIDER_SERVER_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(HYPERV_PROVIDER_SERVER_IMAGE)

push-cli-download-image-manifest:
	$(CONTAINER_CMD) manifest rm $(CLI_DOWNLOAD_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(CLI_DOWNLOAD_IMAGE) \
		$(CLI_DOWNLOAD_IMAGE)-amd64 \
		$(CLI_DOWNLOAD_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(CLI_DOWNLOAD_IMAGE)

push-ova-proxy-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OVA_PROXY_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OVA_PROXY_IMAGE) \
		$(OVA_PROXY_IMAGE)-amd64 \
		$(OVA_PROXY_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OVA_PROXY_IMAGE)

push-operator-bundle-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OPERATOR_BUNDLE_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OPERATOR_BUNDLE_IMAGE) \
		$(OPERATOR_BUNDLE_IMAGE)-amd64 \
		$(OPERATOR_BUNDLE_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OPERATOR_BUNDLE_IMAGE)

push-operator-index-image-manifest:
	$(CONTAINER_CMD) manifest rm $(OPERATOR_INDEX_IMAGE) || true
	$(CONTAINER_CMD) manifest create $(OPERATOR_INDEX_IMAGE) \
		$(OPERATOR_INDEX_IMAGE)-amd64 \
		$(OPERATOR_INDEX_IMAGE)-arm64
	$(CONTAINER_CMD) manifest push $(OPERATOR_INDEX_IMAGE)

push-all-images-manifest: ## Push all multi-arch manifests
push-all-images-manifest: push-controller-image-manifest \
                          push-api-image-manifest \
                          push-validation-image-manifest \
                          push-operator-image-manifest \
                          push-virt-v2v-image-manifest \
                          push-virt-v2v-rhel9kernel-image-manifest \
                          push-populator-controller-image-manifest \
                          push-ovirt-populator-image-manifest \
                          push-openstack-populator-image-manifest \
                          push-vsphere-copy-offload-populator-image-manifest \
                          push-nutanix-http-populator-image-manifest \
                          push-ova-provider-server-image-manifest \
                          push-hyperv-provider-server-image-manifest \
                          push-cli-download-image-manifest \
                          push-ova-proxy-image-manifest \
                          push-operator-bundle-image-manifest \
                          push-operator-index-image-manifest

.PHONY: check_container_runtime
check_container_runtime:
	@if [ ! -x "$(CONTAINER_CMD)" ]; then \
			echo "Container runtime was not automatically detected"; \
			echo "Please install podman or docker and make sure it's available in PATH"; \
			exit 1; \
	fi

##@ Deployment

.PHONY: deploy-operator-index
deploy-operator-index: kubectl ## Deploy operator catalog source
	export OPERATOR_INDEX_IMAGE=${OPERATOR_INDEX_IMAGE}$(PLATFORM_SUFFIX); envsubst < operator/forklift-operator-catalog.yaml | $(KUBECTL) apply -f -

.PHONY: deploy-operator-index-multiarch
deploy-operator-index-multiarch: kubectl ## Deploy operator catalog source (multiarch)
	export OPERATOR_INDEX_IMAGE=${OPERATOR_INDEX_IMAGE}; envsubst < operator/forklift-operator-catalog.yaml | $(KUBECTL) apply -f -

.PHONY: deploy-ocp
deploy-ocp: kubectl ## Deploy Forklift operator on OpenShift (run after deploy-operator-index). Usage: make deploy-ocp
	$(KUBECTL) apply -f operator/forklift-ocp-dev.yaml

.PHONY: setup-k8s-prerequisites
setup-k8s-prerequisites: ## Install prerequisites for Forklift on k8s (cert-manager, CDI, CNA, KubeVirt, OLM). Usage: make setup-k8s-prerequisites
	./hack/setup-k8s-prerequisites.sh

.PHONY: deploy-k8s
deploy-k8s: kubectl ## Deploy Forklift on k8s with forklift-k8s-dev.yaml using local images. Usage: make deploy-k8s [REGISTRY=quay.io] [REGISTRY_ORG=kubev2v] [REGISTRY_TAG=devel] [PLATFORM=linux/amd64]
	export OPERATOR_INDEX_IMAGE=$(REGISTRY)/$(REGISTRY_ORG)/forklift-operator-index:$(REGISTRY_TAG)$(PLATFORM_SUFFIX); envsubst < operator/forklift-k8s-dev.yaml | $(KUBECTL) apply -f -

.PHONY: deploy-k8s-multiarch
deploy-k8s-multiarch: kubectl ## Deploy Forklift on k8s with forklift-k8s-dev.yaml using local images (multiarch). Usage: make deploy-k8s-multiarch [REGISTRY=quay.io] [REGISTRY_ORG=kubev2v] [REGISTRY_TAG=devel]
	export OPERATOR_INDEX_IMAGE=$(REGISTRY)/$(REGISTRY_ORG)/forklift-operator-index:$(REGISTRY_TAG); envsubst < operator/forklift-k8s-dev.yaml | $(KUBECTL) apply -f -

.PHONY: deploy-k8s-controller
deploy-k8s-controller: kubectl ## Deploy ForkliftController CR on k8s. Usage: make deploy-k8s-controller [NAMESPACE=konveyor-forklift]
	@NAMESPACE=${NAMESPACE}; \
	if [ -z "$$NAMESPACE" ]; then \
		NAMESPACE=konveyor-forklift; \
	fi; \
	KUBECTL=$(KUBECTL) ./hack/deploy-k8s-controller.sh $$NAMESPACE

.PHONY: deploy-ocp-controller
deploy-ocp-controller: kubectl ## Deploy ForkliftController CR on OpenShift. Usage: make deploy-ocp-controller [NAMESPACE=konveyor-forklift]
	@NAMESPACE=${NAMESPACE}; \
	if [ -z "$$NAMESPACE" ]; then \
		NAMESPACE=konveyor-forklift; \
	fi; \
	KUBECTL=$(KUBECTL) ./hack/deploy-ocp-controller.sh $$NAMESPACE

.PHONY: deploy-all
deploy-all: deploy-operator-index deploy-ocp deploy-ocp-controller ## Deploy operator index, OLM subscription, and ForkliftController CR in sequence

.PHONY: remove-deployment
remove-deployment: ## Remove all Forklift resources from the cluster. Usage: make remove-deployment [NAMESPACE=konveyor-forklift] [DRY_RUN=true]
	@ARGS=""; \
	if [ "$(DRY_RUN)" = "true" ]; then ARGS="$$ARGS --dry-run"; fi; \
	if [ -n "$(NAMESPACE)" ]; then ARGS="$$ARGS --namespace $(NAMESPACE)"; fi; \
	KUBECTL=$(KUBECTL) bash ./hack/remove-deployment.sh $$ARGS

##@ Tool Installation

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Install controller-gen tool
$(CONTROLLER_GEN): $(LOCALBIN)
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@v0.17.3

.PHONY: kubectl
kubectl: $(KUBECTL) ## Install kubectl
$(DEFAULT_KUBECTL):
	curl -L https://dl.k8s.io/release/v1.25.10/bin/$(GOOS)/$(GOARCH)/kubectl -o $(GOBIN)/kubectl && chmod +x $(GOBIN)/kubectl

.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Install kustomize
$(DEFAULT_KUSTOMIZE):
	go install sigs.k8s.io/kustomize/kustomize/v5@v5.7.0

.PHONY: operator-sdk
operator-sdk: $(OPERATOR_SDK) ## Install operator-sdk tool
$(OPERATOR_SDK): $(LOCALBIN)
	curl -sSLo $(OPERATOR_SDK) https://github.com/operator-framework/operator-sdk/releases/download/$(OPERATOR_SDK_VERSION)/operator-sdk_$(GOOS)_$(shell go env GOARCH)
	chmod +x $(OPERATOR_SDK)
	codesign --force --sign - $(OPERATOR_SDK) 2>/dev/null || true

mockgen-install:
	go install go.uber.org/mock/mockgen@v0.4.0

opa-bin:
ifeq (, $(shell command -v opa))
	GOBIN=$(GOBIN) go install github.com/open-policy-agent/opa@v1.8.0
OPA=$(GOBIN)/opa
else
OPA=$(shell which opa)
endif

ROOTLESS ?= true

define DEPLOYMENT_VARS
OPERATOR_NAMESPACE=$(NAMESPACE)
OPERATOR_NAME=$(OPERATOR_NAME)
SUBSCRIPTION_CHANNEL=$(CHANNELS)
CATALOG_NAMESPACE=$(CATALOG_NAMESPACE)
CATALOG_NAME=$(CATALOG_NAME)
CATALOG_DISPLAY_NAME=$(CATALOG_DISPLAY_NAME)
CATALOG_IMAGE=$(OPERATOR_INDEX_IMAGE)
CATALOG_PUBLISHER=$(CATALOG_PUBLISHER)
REGISTRY_ORG=$(REGISTRY_ORG)
endef
export DEPLOYMENT_VARS

##@ Code Quality

.PHONY: lint-install
lint-install: ## Install golangci-lint
	@echo "Installing golangci-lint $(GOLANGCI_LINT_VERSION)..."
	GOBIN=$(GOBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	@echo "golangci-lint installed successfully."

.PHONY: lint
lint: $(GOLANGCI_LINT_BIN) ## Run golangci-lint
	@echo "Running golangci-lint..."
	$(GOLANGCI_LINT_BIN) run --timeout 10m ./pkg/... ./cmd/...

.PHONY: update-tekton
update-tekton:
	SKIP_UPDATE=false ./update-tekton.sh .tekton/*.yaml

.PHONY: validate-commits validate-commits-range
validate-commits: ## Validate commit messages
	@echo "Validating commit messages..."
	@./scripts/validate-commits.sh --verbose

validate-commits-range:
	@echo "Validating commit messages in range: $(RANGE)"
	@./scripts/validate-commits.sh --range "$(RANGE)" --verbose

$(GOLANGCI_LINT_BIN):
	$(MAKE) lint-install


