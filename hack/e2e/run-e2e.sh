#!/usr/bin/env bash

##
## Copyright © contributors to CloudNativePG, established as
## CloudNativePG a Series of LF Projects, LLC.
##
## Licensed under the Apache License, Version 2.0 (the "License");
## you may not use this file except in compliance with the License.
## You may obtain a copy of the License at
##
##     http://www.apache.org/licenses/LICENSE-2.0
##
## Unless required by applicable law or agreed to in writing, software
## distributed under the License is distributed on an "AS IS" BASIS,
## WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
## See the License for the specific language governing permissions and
## limitations under the License.
##
## SPDX-License-Identifier: Apache-2.0
##

# standard bash error handling
set -eEuo pipefail

if [ "${DEBUG-}" = true ]; then
    set -x
fi

ROOT_DIR=$(realpath "$(dirname "$0")/../../")
source "${ROOT_DIR}/hack/e2e/generate-e2e-config.sh"
CONTROLLER_IMG=${CONTROLLER_IMG:-$("${ROOT_DIR}/hack/setup-cluster.sh" print-image)}
CONTROLLER_IMG_DIGEST=${CONTROLLER_IMG_DIGEST:-""}
CONTROLLER_IMG_PRIME_DIGEST=${CONTROLLER_IMG_PRIME_DIGEST:-""}
TEST_UPGRADE_TO_V1=${TEST_UPGRADE_TO_V1:-true}
export POSTGRES_IMG=${POSTGRES_IMG:-$(grep 'DefaultImageName.*=' "${ROOT_DIR}/pkg/versions/versions.go" | cut -f 2 -d \")}
export PGBOUNCER_IMG=${PGBOUNCER_IMG:-$(grep 'DefaultPgbouncerImage.*=' "${ROOT_DIR}/pkg/versions/versions.go" | cut -f 2 -d \")}
OPERATOR="${OPERATOR:-local}"
CNPG_DEPLOYMENT_METHOD="${CNPG_DEPLOYMENT_METHOD:-manifest}"
# plugin-barman-cloud version to install for the plugin-based backup tests:
# "release" (default), "main", or a pinned version such as "v0.12.0".
export BARMAN_PLUGIN_VERSION="${BARMAN_PLUGIN_VERSION:-release}"
export OPERATOR_MANIFEST_PATH="${OPERATOR_MANIFEST_PATH:-${ROOT_DIR}/dist/operator-manifest.yaml}"

# Override pgbouncer image repository if PGBOUNCER_IMG_REPOSITORY is set
if [ -n "${PGBOUNCER_IMG_REPOSITORY:-}" ]; then
  PGBOUNCER_VERSION=$(echo "${PGBOUNCER_IMG}" | cut -d: -f2)
  PGBOUNCER_IMG="${PGBOUNCER_IMG_REPOSITORY}:${PGBOUNCER_VERSION}"
fi

# exported so that run-e2e-suite.sh sees them when it generates the e2e
# configuration file
export DOCKER_SERVER=${DOCKER_SERVER:-${REGISTRY:-}}
export DOCKER_USERNAME=${DOCKER_USERNAME:-${REGISTRY_USER:-}}
export DOCKER_PASSWORD=${DOCKER_PASSWORD:-${REGISTRY_PASSWORD:-}}

notinpath () {
    case "$PATH" in
        *:$1:* | *:$1 | $1:*)
            return 1
            ;;
        *)
            return 0
            ;;
    esac
}

ensure_image_pull_secret() {
  if [ -n "${DOCKER_SERVER-}" ] && [ -n "${DOCKER_USERNAME-}" ] && [ -n "${DOCKER_PASSWORD-}" ]; then
    if ! kubectl get secret cnpg-pull-secret -n cnpg-system >/dev/null 2>&1; then
      kubectl create secret docker-registry \
        -n cnpg-system \
        cnpg-pull-secret \
        --docker-server="${DOCKER_SERVER}" \
        --docker-username="${DOCKER_USERNAME}" \
        --docker-password="${DOCKER_PASSWORD}"
    fi
  fi
}

# Process the e2e templates
export E2E_PRE_ROLLING_UPDATE_IMG=${E2E_PRE_ROLLING_UPDATE_IMG:-${POSTGRES_IMG%.*}}
export AZURE_STORAGE_ACCOUNT=${AZURE_STORAGE_ACCOUNT:-''}

go_bin="$(go env GOPATH)/bin"
if notinpath "${go_bin}"; then
  export PATH="${go_bin}:${PATH}"
fi

# renovate: datasource=github-releases depName=onsi/ginkgo
go install github.com/onsi/ginkgo/v2/ginkgo@v2.38.0

# Build kubectl-cnpg and export its path
make build-plugin
export PATH=${ROOT_DIR}/bin/:${PATH}

RC=0
RC_GINKGO1=0
if [[ "${CNPG_DEPLOYMENT_METHOD}" == "helm" ]]; then
  echo "Skipping upgrade-test fixture generation: the helm deploy path does not produce a current-manifest.yaml yet."
fi
if [[ "${TEST_UPGRADE_TO_V1}" != "false" ]] && [[ "${TEST_CLOUD_VENDOR}" != "ocp" ]] && [[ "${CNPG_DEPLOYMENT_METHOD}" != "helm" ]]; then
  # Generate a manifest for the operator so we can upgrade to it in the upgrade tests.
  # This manifest uses the default image and tag for the current operator build, and assumes
  # the image has been either:
  #   - built and pushed to nodes or the local registry (by setup-cluster.sh)
  #   - built by the `buildx` step in continuous delivery and pushed to the test registry
  CONTROLLER_IMG="${CONTROLLER_IMG}" \
    CONTROLLER_IMG_DIGEST="${CONTROLLER_IMG_DIGEST}" \
    POSTGRES_IMG="${POSTGRES_IMG}" \
    PGBOUNCER_IMG="${PGBOUNCER_IMG}" \
    OPERATOR_MANIFEST_PATH="${ROOT_DIR}/tests/e2e/fixtures/upgrade/current-manifest.yaml" \
    "${ROOT_DIR}/hack/setup-cluster.sh" generate-manifest
  # In order to test the case of upgrading from the current operator
  # to a future one, we build and push an image with a different VERSION
  # to force a different hash for the manager binary.
  # (Otherwise the ONLINE upgrade won't trigger)
  #
  # We build and push the new image in the setup-cluster.sh `load` function, or
  # in the `buildx` phase if we're running in the cloud CI/CD workflow.
  #
  # Here we build a manifest for the new controller, with the `-prime` suffix
  # added to the tag by convention, which assumes the image is in place.
  # This manifest is used to upgrade into in the upgrade_test E2E.
  CONTROLLER_IMG="${CONTROLLER_IMG}-prime" \
    CONTROLLER_IMG_DIGEST="${CONTROLLER_IMG_PRIME_DIGEST}" \
    POSTGRES_IMG="${POSTGRES_IMG}" \
    PGBOUNCER_IMG="${PGBOUNCER_IMG}" \
    OPERATOR_MANIFEST_PATH="${ROOT_DIR}/tests/e2e/fixtures/upgrade/current-manifest-prime.yaml" \
    "${ROOT_DIR}/hack/setup-cluster.sh" generate-manifest

  # Run the upgrade tests
  mkdir -p "${ROOT_DIR}/tests/e2e/out"
  # Unset DEBUG to prevent k8s from spamming messages
  unset DEBUG
  generate_e2e_config false
  cd "${ROOT_DIR}/tests"
  ginkgo --nodes=1 --timeout 2h --poll-progress-after=1200s --poll-progress-interval=150s \
   --github-output --force-newlines \
   --focus-file "${ROOT_DIR}/tests/e2e/upgrade_test.go" \
   --focus-file "${ROOT_DIR}/tests/e2e/upgrade_plugin_barman_cloud_test.go" \
   --output-dir "${ROOT_DIR}/tests/e2e/out" \
   --json-report  "upgrade_report.json" -v ./e2e/... || RC_GINKGO1=$?

  # Report if there are any tests that failed
  jq -e -c -f "${ROOT_DIR}/hack/e2e/test-report.jq" "${ROOT_DIR}/tests/e2e/out/upgrade_report.json" || RC=$?
fi

# Helpers shared by every vendor. OpenShift is driven with oc, as in run-e2e-ocp.sh.
K8S_CLI=kubectl
if [[ "${TEST_CLOUD_VENDOR}" == "ocp" ]]; then
  K8S_CLI=oc
fi
bright=${bright:-}
reset=${reset:-}
source "${ROOT_DIR}/hack/testing-tools/common/20-utils-k8s.sh"

# On OpenShift the operator is installed through OLM by run-e2e-ocp.sh
if [[ "${TEST_CLOUD_VENDOR}" != "ocp" ]]; then
  # Getting the operator images needs a pull secret
  reset_operator_namespace
  kubectl create namespace cnpg-system
  ensure_image_pull_secret

  if [[ "${OPERATOR}" == "local" ]] && [[ "${CNPG_DEPLOYMENT_METHOD}" == "manifest" ]]; then
    "${ROOT_DIR}/hack/setup-cluster.sh" generate-manifest
  fi
  if [[ "${CNPG_DEPLOYMENT_METHOD}" == "helm" ]]; then
    deploy_operator_with_helm
  else
    deploy_operator_from_source
  fi

  # Install plugin-barman-cloud for the plugin-based backup tests.
  install_barman_cloud_plugin
fi

# Install the official ClusterImageCatalogs used by the e2e tests, on every
# vendor. The operator, which provides the CRD, is installed at this point.
install_official_image_catalogs

# Run the main (non-upgrade) test suite via run-e2e-suite.sh,
# which handles ginkgo install and test execution.
RC_MAIN=0
"${ROOT_DIR}/hack/e2e/run-e2e-suite.sh" || RC_MAIN=$?

set +x
if [[ $RC == 0 && $RC_MAIN == 0 ]]; then
  if [[ $RC_GINKGO1 != 0 ]]; then
    printf "\033[0;32m%s\n" "SUCCESS."
    echo
  fi
fi

if [[ $RC -ne 0 ]]; then
  exit $RC
fi
exit $RC_MAIN
