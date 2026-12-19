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

# This file is meant to be sourced, with ROOT_DIR set (see 00-paths.sh), by
# 10-config.sh and by the hack/e2e scripts. It exports the PostgreSQL images
# the e2e tests run on, unless they are already set:
#   - POSTGRES_IMG: the image under test. Defaults to the minimal counterpart
#     of the operator's default image, which is a system one (e.g.
#     19.0-system-trixie becomes 19.0-minimal-trixie).
#   - E2E_PRE_ROLLING_UPDATE_IMG: the image the rolling update test starts
#     from. Defaults to the same major and flavor as POSTGRES_IMG, without
#     the minor version (e.g. 19-minimal-trixie).

# pre_rolling_update_image prints the image with the same major and flavor as
# the given one, without the minor version, build timestamp and digest (e.g.
# postgresql:19.0-202611300810-minimal-trixie becomes
# postgresql:19-minimal-trixie, and postgresql:18.7 becomes postgresql:18).
pre_rolling_update_image() {
  local image=${1%@*}
  local tag=${image##*:}
  local flavor=""
  if [[ ${tag} == *-* ]]; then
    flavor=${tag#*-}
    if [[ ${flavor} =~ ^[0-9]{12}-(.+)$ ]]; then
      flavor=${BASH_REMATCH[1]}
    fi
    flavor="-${flavor}"
  fi
  printf '%s:%s%s\n' "${image%:*}" "${tag%%[.-]*}" "${flavor}"
}

if [ -z "${POSTGRES_IMG:-}" ]; then
  POSTGRES_IMG=$(grep 'DefaultImageName.*=' "${ROOT_DIR}/pkg/versions/versions.go" |
    awk -F '"' '{print $2}' | tr -d '[:space:]' | sed 's/-system-/-minimal-/')
fi
export POSTGRES_IMG
export E2E_PRE_ROLLING_UPDATE_IMG=${E2E_PRE_ROLLING_UPDATE_IMG:-$(pre_rolling_update_image "${POSTGRES_IMG}")}
