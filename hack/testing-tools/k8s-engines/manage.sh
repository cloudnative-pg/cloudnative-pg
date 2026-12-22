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

# shellcheck disable=SC1090,SC1091

#
# Cluster Management Dispatcher
#
# This script serves as the main entry point for managing Kubernetes test clusters
# across different cloud/local environments. It implements a dispatcher pattern that
# delegates actions to vendor-specific implementations based on the CLUSTER_ENGINE
# environment variable.
#
# Architecture:
#   - Common utilities are in ../common/ and provide shared functionality
#   - Vendor-specific implementations are in ./<vendor>/ subdirectories
#   - Each vendor directory must provide these required scripts:
#       * setup.sh - Create and configure the cluster
#       * teardown.sh - Destroy the cluster and cleanup resources
#       * export-logs.sh - Export cluster logs for debugging
#   - Optional vendor scripts (with fallback to common implementations):
#       * load-helper-images.sh - Load helper images for testing
#
# Usage:
#   manage.sh <action>
#   where <action> can be: create, deploy, load-helper-images,
#   plugin-barman-cloud, image-catalogs, print-image, export-logs, teardown, pyroscope, env
#
# Environment Variables:
#   CLUSTER_ENGINE - Determines the target vendor (default: 'kind')
#

set -eEuo pipefail

# Load common modules needed for dispatch logic and the fallback function
DIR="$(dirname "${BASH_SOURCE[0]}")"
COMMON_DIR="${DIR}/../common"

# Map CLUSTER_ENGINE env var to k8s-engines/<vendor>/ subdirectory (default: kind)
VENDOR="${CLUSTER_ENGINE:-kind}"

if [[ "${CLUSTER_ENGINE}" != "kind" ]] && [[ "${CLUSTER_ENGINE}" != "k3d" ]]
then
    echo "ERROR: Cluster engine ${CLUSTER_ENGINE} not supported!" >&2
    exit 1
fi

export CLUSTER_ENGINE

# Source necessary common files to define paths, constants, and utility functions
source "${COMMON_DIR}/00-paths.sh"
source "${COMMON_DIR}/10-config.sh"
source "${COMMON_DIR}/40-utils-registry.sh"
source "${COMMON_DIR}/50-utils-images-load.sh"

# Get the action from the first argument
ACTION="${1:-}"

if [ -z "$ACTION" ]; then
    echo "Usage: $0 <create|deploy|load-helper-images|plugin-barman-cloud|image-catalogs|print-image|export-logs|teardown|pyroscope|env>"
    exit 1
fi

# --- Action Aliases for Backward Compatibility ---
case "$ACTION" in
    deploy)
        case "${CNPG_DEPLOYMENT_METHOD}" in
            helm)
                if [[ "${OPERATOR}" != "local" ]]; then
                    echo "ERROR: Helm deployment is only supported with OPERATOR=local" >&2
                    exit 1
                fi
                ACTION="deploy-from-helm"
                ;;
            manifest)
                if [[ "${OPERATOR}" != "local" ]]; then
                    ACTION="deploy-from-manifest"
                else
                    ACTION="deploy-from-sources"
                fi
                ;;
            *)
                echo "ERROR: unknown CNPG_DEPLOYMENT_METHOD='${CNPG_DEPLOYMENT_METHOD}'. Expected 'manifest' or 'helm'." >&2
                exit 1
                ;;
        esac
        ;;
esac

# Ensure registry exists for actions that need it
case "$ACTION" in
    create|deploy-from-sources|deploy-from-helm|load-helper-images|pyroscope)
        ensure_registry
        ;;
esac

VENDOR_DIR="${DIR}/${VENDOR}"

case "$ACTION" in
    create)
        SETUP_SCRIPT="${VENDOR_DIR}/setup.sh"

        if [ -f "${SETUP_SCRIPT}" ]; then
            "${SETUP_SCRIPT}"
        else
            echo "ERROR: Setup script not found for vendor '$VENDOR' at: ${SETUP_SCRIPT}" >&2
            exit 1
        fi
        ;;

    teardown)
        TEARDOWN_SCRIPT="${VENDOR_DIR}/teardown.sh"

        if [ -f "${TEARDOWN_SCRIPT}" ]; then
            "${TEARDOWN_SCRIPT}"
        else
            echo "ERROR: Teardown script not found for vendor '$VENDOR' at: ${TEARDOWN_SCRIPT}" >&2
            exit 1
        fi
        ;;

    deploy-from-sources)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        reset_operator_namespace
        deploy_operator_from_source
        ;;

    deploy-from-helm)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        CONTROLLER_IMG=${CONTROLLER_IMG:-$(print_image)}
        if [ -z "$CONTROLLER_IMG" ]; then
            echo "ERROR: Failed to determine CONTROLLER_IMG" >&2
            exit 1
        fi
        reset_operator_namespace
        deploy_operator_with_helm
        ;;

    deploy-from-manifest)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        deploy_operator_from_manifest "${OPERATOR}"
        ;;

    load-helper-images)
        LOAD_HELPER_SCRIPT="${VENDOR_DIR}/load-helper-images.sh"

        if [ -f "${LOAD_HELPER_SCRIPT}" ]; then
            source "${LOAD_HELPER_SCRIPT}"
            load_helper_images_vendor_specific "${VENDOR}"
        else
            echo "No implementation of 'load-helper-images' for ${VENDOR}"
        fi
        ;;

    print-image)
        print_image
        ;;

    export-logs)
        EXPORT_SCRIPT="${VENDOR_DIR}/export-logs.sh"

        if [ -f "${EXPORT_SCRIPT}" ]; then
            "${EXPORT_SCRIPT}"
        else
            echo "ERROR: Log export script not found for vendor '$VENDOR' at: ${EXPORT_SCRIPT}" >&2
            exit 1
        fi
        ;;

    plugin-barman-cloud)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        install_barman_cloud_plugin
        ;;

    image-catalogs)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        install_official_image_catalogs
        ;;

    pyroscope)
        source "${COMMON_DIR}/20-utils-k8s.sh"
        deploy_pyroscope
        echo ">>> Done deploying Pyroscope."
        ;;

    env)
        echo ""
        echo "> FRAMEWORK ENVIRONMENT VARIABLES (Current Session Defaults) <"
        echo "--------------------------------------------------------------"

        # --- CORE FRAMEWORK CONTEXT ---
        echo "--- CORE FRAMEWORK CONTEXT ---"
        echo "ROOT_DIR:                   ${ROOT_DIR}"
        echo "HACK_DIR:                   ${HACK_DIR}"
        echo "TESTING_TOOLS_DIR:          ${TESTING_TOOLS_DIR}"
        echo "K8S_CLI:                    ${K8S_CLI}"
        echo "ARCH:                       ${ARCH}"
        echo "DOCKER_DEFAULT_PLATFORM:    ${DOCKER_DEFAULT_PLATFORM}"

        # --- CLUSTER CONFIGURATION ---
        echo ""
        echo "--- CLUSTER CONFIGURATION ---"
        echo "CLUSTER_ENGINE:             ${CLUSTER_ENGINE:-<not explicitly set>}"
        echo "K8S_VERSION:                ${K8S_VERSION}"
        echo "CLUSTER_NAME:               ${CLUSTER_NAME:-<not explicitly set>}"
        echo "NODES:                      ${NODES:-<not explicitly set>}"
        echo "ENABLE_APISERVER_AUDIT:     ${ENABLE_APISERVER_AUDIT:-false}"
        echo "ENABLE_FLUENTD:             ${ENABLE_FLUENTD:-false}"
        echo "CNPG_DEPLOYMENT_METHOD:     ${CNPG_DEPLOYMENT_METHOD}"
        echo "OPERATOR:                   ${OPERATOR}"

        # --- IMAGE & BUILD ARTIFACTS ---
        echo ""
        echo "--- IMAGE & BUILD ARTIFACTS ---"
        echo "CONTROLLER_IMG (default):   $(print_image)"
        echo "POSTGRES_IMG:               ${POSTGRES_IMG}"
        echo "E2E_PRE_ROLLING_UPDATE_IMG: ${E2E_PRE_ROLLING_UPDATE_IMG:-}"
        echo "RUSTFS_IMG:                 ${RUSTFS_IMG}"
        echo "AWSCLI_IMG:                 ${AWSCLI_IMG}"
        echo "HELPER_IMGS count:          ${#HELPER_IMGS[@]}"
        echo "TEST_UPGRADE_TO_V1:         ${TEST_UPGRADE_TO_V1}"

        echo "---------------------------------------------------------------------"
        ;;

    *)
        echo "ERROR: Unknown command: $ACTION" >&2
        exit 1
        ;;
esac
