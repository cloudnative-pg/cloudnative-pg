#
# Copyright © contributors to CloudNativePG, established as
# CloudNativePG a Series of LF Projects, LLC.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0
#

# Image URL to use all building/pushing image targets
IMAGE_NAME ?= ghcr.io/cloudnative-pg/cloudnative-pg-testing

# Prevent e2e tests to proceed with empty tag which
# will be considered as "latest".
ifeq (,$(CONTROLLER_IMG))
IMAGE_TAG = $(shell (git symbolic-ref -q --short HEAD || git describe --tags --exact-match) | tr / -)
ifneq (,${IMAGE_TAG})
CONTROLLER_IMG = ${IMAGE_NAME}:${IMAGE_TAG}
endif
endif
CATALOG_IMG ?= ${CONTROLLER_IMG}-catalog
BUNDLE_IMG ?= ${CONTROLLER_IMG}-bundle
INDEX_IMG ?= ${CONTROLLER_IMG}-index

# Define CONTROLLER_IMG_WITH_DIGEST by appending CONTROLLER_IMG_SHA to CONTROLLER_IMG with '@' if CONTROLLER_IMG_SHA is set
ifneq ($(CONTROLLER_IMG_DIGEST),)
CONTROLLER_IMG_WITH_DIGEST := $(CONTROLLER_IMG)@$(CONTROLLER_IMG_DIGEST)
else
CONTROLLER_IMG_WITH_DIGEST := $(CONTROLLER_IMG)
endif

COMMIT := $(shell git rev-parse --short HEAD || echo unknown)
DATE := $(shell git log -1 --pretty=format:'%ad' --date short)
VERSION := $(shell git describe --tags --match 'v*' | sed -e 's/^v//; s/-g[0-9a-f]\+$$//; s/-\([0-9]\+\)$$/-dev\1/')
LDFLAGS= "-X github.com/cloudnative-pg/cloudnative-pg/pkg/versions.buildVersion=${VERSION} $\
-X github.com/cloudnative-pg/cloudnative-pg/pkg/versions.buildCommit=${COMMIT} $\
-X github.com/cloudnative-pg/cloudnative-pg/pkg/versions.buildDate=${DATE}"
DIST_PATH := $(shell pwd)/dist
OPERATOR_MANIFEST_PATH ?= ${DIST_PATH}/operator-manifest.yaml
LOCALBIN ?= $(shell pwd)/bin

BUILD_IMAGE ?= true
POSTGRES_IMAGE_NAME ?= $(shell grep 'DefaultImageName.*=' "pkg/versions/versions.go" | cut -f 2 -d \")
PGBOUNCER_IMAGE_NAME ?= $(shell grep 'DefaultPgbouncerImage.*=' "pkg/versions/versions.go" | cut -f 2 -d \")
# renovate: datasource=github-releases depName=kubernetes-sigs/kustomize versioning=loose
KUSTOMIZE_VERSION ?= v5.6.0
# renovate: datasource=go depName=sigs.k8s.io/controller-tools
CONTROLLER_TOOLS_VERSION ?= v0.23.0
# renovate: datasource=go depName=github.com/elastic/crd-ref-docs
CRDREFDOCS_VERSION ?= v0.3.0
# renovate: datasource=go depName=github.com/goreleaser/goreleaser
GORELEASER_VERSION ?= v2.20.7
# renovate: datasource=docker depName=jonasbn/github-action-spellcheck versioning=docker
SPELLCHECK_VERSION ?= 1.0.2@sha256:1eafc91c22d874deaa5e9c1fe0646d6f3d530cb03739d74f4bc49e6924feac70
# renovate: datasource=docker depName=getwoke/woke versioning=docker
WOKE_VERSION ?= 0.19.0@sha256:5cdd550a166c9e11f2f53c3f6c23dfafdf879e9bcaffd07c2f8bfef095c1b579
# renovate: datasource=github-releases depName=operator-framework/operator-sdk versioning=loose
OPERATOR_SDK_VERSION ?= v1.42.3
# renovate: datasource=github-tags depName=operator-framework/operator-registry
OPM_VERSION ?= v1.74.0
# renovate: datasource=github-tags depName=redhat-openshift-ecosystem/openshift-preflight
PREFLIGHT_VERSION ?= 1.23.0
# renovate: datasource=docker depName=cuelang/cue versioning=docker
CUE_VERSION ?= 0.18.1@sha256:c4fcfeeac532d63f4c6621a6e0708cf1ab9e8eb0ceda62f49fc9666ac8bf800a
# renovate: datasource=go depName=github.com/gemaraproj/gemara
GEMARA_VERSION ?= v1.6.0
ARCH ?= amd64
FUZZ_TIME ?= 30s

# OPENSHIFT_VERSIONS differs per release branch, unlike the renovate-managed
# versions above that stay identical. The blank lines around it keep it out of
# their diff context, so backport cherry-picks of a version bump don't conflict.
OPENSHIFT_VERSIONS ?= v4.20-v5.0

export CONTROLLER_IMG
export BUILD_IMAGE
export POSTGRES_IMAGE_NAME
export PGBOUNCER_IMAGE_NAME
export OPERATOR_MANIFEST_PATH
# We don't need `trivialVersions=true` anymore, with `crd` it's ok for multi versions
CRD_OPTIONS ?= "crd:omitToolVersion=true"

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# Setting SHELL to bash allows bash commands to be executed by recipes.
# This is a requirement for 'setup-envtest.sh' in the test target.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk commands is responsible for reading the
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

.PHONY: print-version
print-version:
	echo ${VERSION}

ENVTEST_ASSETS_DIR=$$(pwd)/testbin
.PHONY: test
test: generate fmt vet manifests envtest ## Run tests.
	mkdir -p ${ENVTEST_ASSETS_DIR} ;\
	source <(${ENVTEST} use -p env --bin-dir ${ENVTEST_ASSETS_DIR} ${ENVTEST_K8S_VERSION}) ;\
	export KUBEBUILDER_CONTROLPLANE_STOP_TIMEOUT=60s ;\
	export KUBEBUILDER_CONTROLPLANE_START_TIMEOUT=60s ;\
	go test -coverpkg=./... -coverprofile=cover.out ./api/... ./cmd/... ./internal/... ./pkg/...
	cd tests && go test -coverpkg=./... -coverprofile=cover.out ./utils/...

.PHONY: test-race
test-race: generate fmt vet manifests envtest ## Run tests enabling race detection.
	mkdir -p ${ENVTEST_ASSETS_DIR} ;\
	source <(${ENVTEST} use -p env --bin-dir ${ENVTEST_ASSETS_DIR} ${ENVTEST_K8S_VERSION}) ;\
	go run github.com/onsi/ginkgo/v2/ginkgo -r -p \
	  --race --keep-going --fail-on-empty --randomize-all --randomize-suites \
	  ./api/... ./cmd/... ./internal/... ./pkg/...
	cd tests && go run github.com/onsi/ginkgo/v2/ginkgo -r -p --skip-package=e2e \
	  --race --keep-going --fail-on-empty --randomize-all --randomize-suites

.PHONY: fuzz
fuzz: ## Run every native fuzz target discovered in the tree.
	trap 'exit 130' INT ;\
	rc=0 ;\
	pairs=$$(go test -list '^Fuzz' ./... | awk '\
		/^ok[ \t]/ { for (i in p) print $$2, p[i]; delete p; next } \
		/^Fuzz/    { p[NR] = $$0 }') ;\
	if [ -z "$$pairs" ]; then \
		echo "No fuzz targets found." ;\
		exit 0 ;\
	fi ;\
	while read -r pkg name; do \
		echo "==> $$pkg::$$name (FUZZ_TIME=$(FUZZ_TIME))" ;\
		go test -run=^$$ "$$pkg" -fuzz="^$$name$$" -fuzztime=$(FUZZ_TIME) || rc=$$? ;\
	done <<< "$$pairs" ;\
	exit $$rc

.PHONY: e2e-test-kind
e2e-test-kind: ## Run e2e tests locally using kind.
	CLUSTER_ENGINE=kind hack/e2e/run-e2e-local.sh

.PHONY: e2e-test-k3d
e2e-test-k3d: ## Run e2e tests locally using k3d.
	CLUSTER_ENGINE=k3d hack/e2e/run-e2e-local.sh

.PHONY: e2e-test-existing-cluster
e2e-test-existing-cluster: ## Run e2e tests using the default kubernetes context.
	hack/e2e/run-e2e-suite.sh

##@ Build
.PHONY: build
build: generate fmt vet build-manager build-plugin ## Build binaries.

.PHONY: build-manager
build-manager: generate fmt vet ## Build manager binary.
	go build -o bin/manager -ldflags ${LDFLAGS} ./cmd/manager

.PHONY: build-plugin
build-plugin: generate fmt vet ## Build plugin binary.
	go build -o bin/kubectl-cnpg -ldflags ${LDFLAGS} ./cmd/kubectl-cnpg

.PHONY: build-race
build-race: generate fmt vet build-manager-race build-plugin-race ## Build the binaries adding the -race option.

.PHONY: build-manager-race
build-manager-race: generate fmt vet ## Build manager binary with -race option.
	go build -race -o bin/manager -ldflags ${LDFLAGS} ./cmd/manager

.PHONY: build-plugin-race
build-plugin-race: generate fmt vet ## Build plugin binary.
	go build -race -o bin/kubectl-cnpg -ldflags ${LDFLAGS} ./cmd/kubectl-cnpg


.PHONY: run
run: generate fmt vet manifests ## Run against the configured Kubernetes cluster in ~/.kube/config.
	go run ./cmd/manager

.PHONY: docker-build
docker-build: go-releaser ## Build the docker image.
	GOOS=linux GOARCH=${ARCH} GOPATH=$(go env GOPATH) DATE=${DATE} COMMIT=${COMMIT} VERSION=${VERSION} \
	  $(GO_RELEASER) build --skip=validate --clean --single-target $(if $(VERSION),,--snapshot); \
	builder_name_option=""; \
	if [ -n "${BUILDER_NAME}" ]; then \
	  builder_name_option="--builder ${BUILDER_NAME}"; \
	fi; \
	DOCKER_BUILDKIT=1 buildVersion=${VERSION} revision=${COMMIT} \
	  docker buildx bake $${builder_name_option} --set=*.platform="linux/${ARCH}" \
	  --set distroless.tags="$${CONTROLLER_IMG}" \
	  --push distroless

.PHONY: olm-bundle
olm-bundle: manifests kustomize operator-sdk ## Build the bundle for OLM installation
	set -xeEuo pipefail ;\
	CONFIG_TMP_DIR=$$(mktemp -d) ;\
	cp -r config "$${CONFIG_TMP_DIR}" ;\
	( \
		cd "$${CONFIG_TMP_DIR}/config/default" ;\
		$(KUSTOMIZE) edit set image controller="$${CONTROLLER_IMG}" ;\
		cd "$${CONFIG_TMP_DIR}" ;\
	) ;\
	rm -fr bundle bundle.Dockerfile ;\
	sed -i -e "s/ClusterRole/Role/" "$${CONFIG_TMP_DIR}/config/rbac/role.yaml" "$${CONFIG_TMP_DIR}/config/rbac/role_binding.yaml"  ;\
	($(KUSTOMIZE) build "$${CONFIG_TMP_DIR}/config/olm-manifests") | \
	$(OPERATOR_SDK) generate bundle --verbose --overwrite --manifests --metadata --package cloudnative-pg --channels stable-v1 --use-image-digests --default-channel stable-v1 --version "${VERSION}" ; \
	echo -e "\n  # OpenShift annotations." >> bundle/metadata/annotations.yaml ;\
	echo -e "  com.redhat.openshift.versions: $(OPENSHIFT_VERSIONS)" >> bundle/metadata/annotations.yaml ;\
	DOCKER_BUILDKIT=1 docker build --push --no-cache -f bundle.Dockerfile -t ${BUNDLE_IMG} . ;\
	export BUNDLE_IMG="${BUNDLE_IMG}"

.PHONY: olm-catalog
olm-catalog: olm-bundle opm ## Build and push the index image for OLM Catalog
	set -xeEuo pipefail ;\
	rm -fr catalog* cloudnative-pg-operator-template.yaml ;\
	mkdir -p catalog/cloudnative-pg ;\
	$(OPM) generate dockerfile catalog
	echo -e "Schema: olm.semver\n\
	GenerateMajorChannels: true\n\
	GenerateMinorChannels: false\n\
	Stable:\n\
	    Bundles:\n\
	    - Image: ${BUNDLE_IMG}" | envsubst > cloudnative-pg-operator-template.yaml
	$(OPM) alpha render-template semver -o yaml < cloudnative-pg-operator-template.yaml > catalog/catalog.yaml ;\
	$(OPM) validate catalog/ ;\
	$(OPM) index add --mode semver --container-tool docker --bundles "${BUNDLE_IMG}" --tag "${INDEX_IMG}" ;\
	docker push ${INDEX_IMG} ;\
	DOCKER_BUILDKIT=1 docker build --push -f catalog.Dockerfile -t ${CATALOG_IMG} . ;\
	echo -e "apiVersion: operators.coreos.com/v1alpha1\n\
	kind: CatalogSource\n\
	metadata:\n\
	   name: cloudnative-pg-catalog\n\
	   namespace: operators\n\
	spec:\n\
	   sourceType: grpc\n\
	   image: ${CATALOG_IMG}\n\
	   secrets:\n\
       - cnpg-pull-secret" | envsubst > cloudnative-pg-catalog.yaml ;\

##@ Deployment
.PHONY: generate-manifest
generate-manifest: manifests kustomize ## Generate manifest used for deployment.
	set -e ;\
	CONFIG_TMP_DIR=$$(mktemp -d) ;\
	cp -r config/* $$CONFIG_TMP_DIR ;\
	{ \
		cd $$CONFIG_TMP_DIR/default ;\
		$(KUSTOMIZE) edit add patch --path manager_image_pull_secret.yaml ;\
		cd $$CONFIG_TMP_DIR/manager ;\
		$(KUSTOMIZE) edit set image controller="${CONTROLLER_IMG_WITH_DIGEST}" ;\
		$(KUSTOMIZE) edit add patch --path env_override.yaml ;\
		$(KUSTOMIZE) edit add configmap controller-manager-env \
			--from-literal="POSTGRES_IMAGE_NAME=${POSTGRES_IMAGE_NAME}" \
			--from-literal="PGBOUNCER_IMAGE_NAME=${PGBOUNCER_IMAGE_NAME}" ;\
	} ;\
	mkdir -p ${DIST_PATH} ;\
	$(KUSTOMIZE) build $$CONFIG_TMP_DIR/default > ${OPERATOR_MANIFEST_PATH} ;\
	rm -fr $$CONFIG_TMP_DIR

.PHONY: manifests
manifests: controller-gen ## Generate manifests e.g. CRD, RBAC etc.
	$(CONTROLLER_GEN) $(CRD_OPTIONS) rbac:roleName=manager webhook paths="./..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: controller-gen ## Generate code.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

.PHONY: olm-scorecard
olm-scorecard: operator-sdk ## Run the Scorecard test from operator-sdk
	$(OPERATOR_SDK) scorecard ${BUNDLE_IMG} --wait-time 60s --verbose

##@ Formatters and Linters

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...
	cd tests && go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...
	cd tests && go vet ./...

.PHONY: lint
lint: ## Run the linter.
	golangci-lint run
	cd tests && golangci-lint run

.PHONY: lint-fix
lint-fix: ## Run the linter with --fix.
	golangci-lint run --fix
	cd tests && golangci-lint run --fix

.PHONY: shellcheck
shellcheck: ## Shellcheck for the hack directory.
	@{ \
	set -e ;\
	find -name '*.sh' -exec shellcheck -x -a -S style {} + ;\
	}

.PHONY: spellcheck
spellcheck: ## Runs the spellcheck on the project.
	docker run --rm -v $(PWD):/tmp:Z jonasbn/github-action-spellcheck:$(SPELLCHECK_VERSION)

.PHONY: woke
woke: ## Runs the woke checks on project.
	docker run --rm -v $(PWD):/src:Z -w /src getwoke/woke:$(WOKE_VERSION) woke -c .woke.yaml

.PHONY: validate-gemara
validate-gemara: validate-threat-model ## Alias for validate-threat-model.

.PHONY: validate-threat-model
validate-threat-model: ## Validate Gemara threat-model artifacts against the schema.
	docker run --rm -v $(PWD):/src:Z -w /src cuelang/cue:$(CUE_VERSION) \
		vet -c -d '#ThreatCatalog' \
		github.com/gemaraproj/gemara@$(GEMARA_VERSION) .github/threat-catalog.yaml
	docker run --rm -v $(PWD):/src:Z -w /src cuelang/cue:$(CUE_VERSION) \
		vet -c -d '#CapabilityCatalog' \
		github.com/gemaraproj/gemara@$(GEMARA_VERSION) .github/capability-catalog.yaml

.PHONY: validate-security-insights
validate-security-insights: ## Validate SECURITY-INSIGHTS.yml against the OSSF Security Insights schema.
	@version=$$(sed -n 's/^[[:space:]]*schema-version:[[:space:]]*//p' SECURITY-INSIGHTS.yml | head -1); \
	tmp=$$(mktemp -d); \
	curl -sSfL \
		"https://raw.githubusercontent.com/ossf/security-insights/v$${version}/spec/schema.cue" \
		-o "$$tmp/schema.cue"; \
	docker run --rm -v $(PWD):/src:Z -v "$$tmp":/schema:Z -w /src cuelang/cue:$(CUE_VERSION) \
		vet SECURITY-INSIGHTS.yml /schema/schema.cue -d '#SecurityInsights'; \
	rm -rf "$$tmp"

.PHONY: wordlist-ordered
wordlist-ordered: ## Order the wordlist using sort
	LANG=C LC_ALL=C sort .wordlist-en-custom.txt > .wordlist-en-custom.txt.new && \
	mv -f .wordlist-en-custom.txt.new .wordlist-en-custom.txt

.PHONY: go-mod-check
go-mod-check: ## Check if there's any dirty change after `go mod tidy`
	go mod tidy ;\
	go -C tests mod tidy ;\
	git diff --exit-code go.mod go.sum tests/go.mod tests/go.sum

.PHONY: run-govulncheck
run-govulncheck: govulncheck ## Check if there's any known vulnerabilities with the currently installed Go modules
	$(GOVULNCHECK) ./...
	cd tests && $(GOVULNCHECK) ./...

.PHONY: checks
checks: go-mod-check generate manifests apidoc self-assessment-docs fmt spellcheck wordlist-ordered woke vet lint run-govulncheck validate-threat-model validate-security-insights ## Runs all the checks on the project.

##@ Documentation

.PHONY: licenses
licenses: go-licenses ## Generate the licenses folder.
	# The following statement is expected to fail because our license is unrecognised
	$(GO_LICENSES) \
		save ./... \
		--save_path licenses/go-licenses --force || true
	chmod a+rw -R licenses/go-licenses
	find licenses/go-licenses \( -name '*.mod' -or -name '*.go' \) -delete

.PHONY: self-assessment-docs
self-assessment-docs: ## Render the Gemara threat and capability catalogs as the security self-assessment page.
	go run ./hack/gemara-docs \
		--threats .github/threat-catalog.yaml \
		--capabilities .github/capability-catalog.yaml \
		--output docs/src/security_self_assessment.md

.PHONY: apidoc
apidoc: crd-ref-docs ## Update the API Reference section of the documentation.
	$(CRDREFDOCS) --source-path api/v1 \
		--config docs/crd-gen-refs/config.yaml \
		--renderer markdown \
		--max-depth 15 \
		--templates-dir docs/crd-gen-refs/markdown \
		--output-path docs/src/cloudnative-pg.v1.md
	@echo "Escaping Markdown directives in generated API documentation..."
	sed -i 's/:map\[\([^]]*\)\]/\\: \\{ \1 \\}/g' docs/src/cloudnative-pg.v1.md

##@ Cleanup

.PHONY: clean
clean: ## Clean-up the work tree from build/test artifacts
	rm -rf $(LOCALBIN)/kubectl-cnpg $(LOCALBIN)/manager $(DIST_PATH) _*/ tests/e2e/out/ tests/e2e/*_logs/ cover.out tests/cover.out

.PHONY: distclean
distclean: clean ## Clean-up the work tree removing also cached tools binaries
	! [ -d "$(ENVTEST_ASSETS_DIR)" ] || chmod -R u+w $(ENVTEST_ASSETS_DIR)
	rm -rf $(LOCALBIN) $(ENVTEST_ASSETS_DIR)

##@ Tools

## Tool Binaries
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest

.PHONY: controller-gen
controller-gen: ## Download controller-gen locally if necessary.
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION))

KUSTOMIZE = $(LOCALBIN)/kustomize
.PHONY: kustomize
kustomize: ## Download kustomize locally if necessary.
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5@$(KUSTOMIZE_VERSION))

.PHONY: envtest
envtest: ## Download envtest-setup locally if necessary.
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest@latest)

CRDREFDOCS = $(LOCALBIN)/crd-ref-docs
.PHONY: crd-ref-docs
crd-ref-docs: ## Download github.com/elastic/crd-ref-docs locally if necessary.
	$(call go-install-tool,$(CRDREFDOCS),github.com/elastic/crd-ref-docs@$(CRDREFDOCS_VERSION))

GO_LICENSES = $(LOCALBIN)/go-licenses
.PHONY: go-licenses
go-licenses: ## Download go-licenses locally if necessary.
	$(call go-install-tool,$(GO_LICENSES),github.com/google/go-licenses@latest)

GO_RELEASER = $(LOCALBIN)/goreleaser
.PHONY: go-releaser
go-releaser: ## Download go-releaser locally if necessary.
	$(call go-install-tool,$(GO_RELEASER),github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION))

.PHONY: govulncheck
GOVULNCHECK = $(LOCALBIN)/govulncheck
govulncheck: ## Download govulncheck locally if necessary.
	$(call go-install-tool,$(GOVULNCHECK),golang.org/x/vuln/cmd/govulncheck@latest)

PROJECT_DIR := $(shell dirname $(abspath $(lastword $(MAKEFILE_LIST))))
# go-install-tool will 'go install' any package $2 and install it to $1.
define go-install-tool
@[ -f $(1) ] || { \
set -e ;\
echo "Downloading $(2)" ;\
for i in 1 2 3; do \
	GOBIN=$(PROJECT_DIR)/bin go install $(2) && exit 0 ;\
	echo "Retrying download of $(2) ($$i/3)" ;\
	sleep 5 ;\
done ;\
exit 1 ;\
}
endef

.PHONY: operator-sdk
OPERATOR_SDK = $(LOCALBIN)/operator-sdk
operator-sdk: ## Install the operator-sdk app
ifneq ($(shell $(OPERATOR_SDK) version 2>/dev/null | awk -F '"' '{print $$2}'), $(OPERATOR_SDK_VERSION))
	@{ \
	set -e ;\
	mkdir -p $(LOCALBIN) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSL "https://github.com/operator-framework/operator-sdk/releases/download/${OPERATOR_SDK_VERSION}/operator-sdk_$${OS}_$${ARCH}" -o "$(OPERATOR_SDK)" ;\
	chmod +x "$(LOCALBIN)/operator-sdk" ;\
	}
endif

.PHONY: opm
OPM = $(LOCALBIN)/opm
opm: ## Download opm locally if necessary.
ifneq ($(shell $(OPM) version 2>/dev/null | awk -F '"' '{print $$2}'), $(OPM_VERSION))
	@{ \
	set -e ;\
	mkdir -p $(LOCALBIN) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSL https://github.com/operator-framework/operator-registry/releases/download/${OPM_VERSION}/$${OS}-$${ARCH}-opm -o "$(OPM)";\
	chmod +x $(LOCALBIN)/opm ;\
	}
endif

.PHONY: preflight
PREFLIGHT = $(LOCALBIN)/preflight
preflight: ## Download preflight locally if necessary.
ifneq ($(shell $(PREFLIGHT) --version 2>/dev/null | awk '{print $$3}'), $(PREFLIGHT_VERSION))
	@{ \
	set -e ;\
	mkdir -p $(LOCALBIN) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSL "https://github.com/redhat-openshift-ecosystem/openshift-preflight/releases/download/${PREFLIGHT_VERSION}/preflight-$${OS}-$${ARCH}" -o "$(PREFLIGHT)" ;\
	chmod +x $(LOCALBIN)/preflight ;\
	}
endif
