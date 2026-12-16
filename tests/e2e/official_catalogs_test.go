/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package e2e

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/versions"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/environment"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// imageVolumesSupported checks that the test cluster can run image volume
// extensions. The ImageVolume feature gate is on by default from Kubernetes
// 1.35. It is explicitly enabled from 1.33 on kind and k3d (see
// hack/testing-tools/k8s-engines), and OpenShift supports it from 4.20,
// which is Kubernetes 1.33. Any other vendor needs 1.35.
func imageVolumesSupported() bool {
	versionInfo, err := env.Interface.Discovery().ServerVersion()
	Expect(err).NotTo(HaveOccurred())
	current, err := semver.NewVersion(strings.TrimPrefix(versionInfo.String(), "v"))
	Expect(err).NotTo(HaveOccurred())

	minimum := semver.MustParse("1.35.0")
	if IsKind() || IsK3D() || IsOpenshift() {
		minimum = semver.MustParse("1.33.0")
	}
	return !current.LessThan(minimum)
}

// catalogExtensionsSupported checks that the operator under test, built from
// the same sources as the tests, takes extension images from the image
// catalog, which it does from CloudNativePG 1.29. The minimum includes the
// 1.29 pre-releases.
func catalogExtensionsSupported() bool {
	return !semver.MustParse(versions.Version).LessThan(semver.MustParse("1.29.0-0"))
}

// selectOfficialCatalog picks the official catalog to create a cluster from,
// for a test that needs the given extension, for the PostgreSQL major under
// test. When the minimal catalog ships the extension for that major, the
// operator supports catalog extensions, and the Kubernetes cluster supports
// image volumes, it returns the minimal catalog
// and useExtensionImage is true: the cluster must then list the extension by
// name, and its image comes from the catalog. Otherwise it returns the
// standard catalog, which bundles the extension. The spec is skipped when the
// catalogs have no entry for the major.
func selectOfficialCatalog(extension string) (catalogName string, useExtensionImage bool) {
	major := int(env.PostgresVersion) //nolint:gosec // a PostgreSQL major version is a small number

	minimalCatalog, err := env.OfficialCatalog(environment.CatalogTypeMinimal)
	Expect(err).ToNot(HaveOccurred())
	minimalExtensions, _ := minimalCatalog.Spec.FindExtensionsForMajor(major)
	if slices.ContainsFunc(minimalExtensions, func(ext apiv1.ExtensionConfiguration) bool {
		return ext.Name == extension
	}) && catalogExtensionsSupported() && imageVolumesSupported() {
		return minimalCatalog.Name, true
	}

	standardCatalog, err := env.OfficialCatalog(environment.CatalogTypeStandard)
	Expect(err).ToNot(HaveOccurred())
	if _, found := standardCatalog.Spec.FindImageForMajor(major); !found {
		Skip(fmt.Sprintf("No official catalog entry for PostgreSQL %d", major))
	}
	return standardCatalog.Name, false
}
