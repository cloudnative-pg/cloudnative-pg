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
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	corev1 "k8s.io/api/core/v1"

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

// catalogRequirement says whether selectOfficialCatalog needs the official
// catalogs to be installed in the test cluster
type catalogRequirement bool

const (
	// catalogsRequired makes the spec fail when a catalog isn't installed
	catalogsRequired catalogRequirement = true
	// catalogsOptional skips the catalogs that aren't installed
	catalogsOptional catalogRequirement = false
)

// selectOfficialCatalog picks the official catalog to create a cluster from,
// for a test that needs the given extension on each of the given PostgreSQL
// majors (a major upgrade needs both the starting and the target major in
// the same catalog). It tries, in order:
//
//  1. the minimal catalog, when it ships the extension for every major, the
//     operator supports catalog extensions, and the Kubernetes cluster
//     supports image volumes. The extension image comes from the catalog;
//  2. the standard catalog of standardFamily (empty for the PostgreSQL
//     family), whose images bundle the extension, when it has an image for
//     every major.
//
// It returns the reference to the catalog, for the first of the majors, and
// the extensions the cluster must list: the given one when it comes from the
// minimal catalog, none otherwise. The reference is nil when neither catalog
// applies: the caller then skips the spec, or falls back to its own images.
func selectOfficialCatalog(
	extension, standardFamily string, requirement catalogRequirement, majors ...int,
) (*apiv1.ImageCatalogRef, []apiv1.ExtensionConfiguration) {
	lookup := func(family, catalogType string) *apiv1.ClusterImageCatalog {
		catalog, err := env.OfficialCatalog(family, catalogType)
		if errors.Is(err, environment.ErrOfficialCatalogNotInstalled) {
			if requirement == catalogsOptional {
				GinkgoWriter.Printf("Not using the catalog: %v\n", err)
				return nil
			}
			Fail(fmt.Sprintf("%v: is it listed in IMAGE_CATALOGS_URLS?", err))
		}
		Expect(err).ToNot(HaveOccurred())
		return catalog
	}
	forEveryMajor := func(check func(major int) bool) bool {
		for _, major := range majors {
			if !check(major) {
				return false
			}
		}
		return true
	}
	reference := func(catalog *apiv1.ClusterImageCatalog) *apiv1.ImageCatalogRef {
		GinkgoWriter.Printf("Using the %s catalog for %s on PostgreSQL %v\n", catalog.Name, extension, majors)
		return &apiv1.ImageCatalogRef{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{
				APIGroup: &apiv1.SchemeGroupVersion.Group,
				Name:     catalog.Name,
				Kind:     "ClusterImageCatalog",
			},
			Major: majors[0],
		}
	}

	minimalCatalog := lookup("", environment.CatalogTypeMinimal)
	standardCatalog := lookup(standardFamily, environment.CatalogTypeStandard)

	shipsExtension := func(major int) bool {
		extensions, _ := minimalCatalog.Spec.FindExtensionsForMajor(major)
		return slices.ContainsFunc(extensions, func(ext apiv1.ExtensionConfiguration) bool {
			return ext.Name == extension
		})
	}
	if minimalCatalog != nil && forEveryMajor(shipsExtension) &&
		catalogExtensionsSupported() && imageVolumesSupported() {
		return reference(minimalCatalog), []apiv1.ExtensionConfiguration{{Name: extension}}
	}

	hasImage := func(major int) bool {
		_, found := standardCatalog.Spec.FindImageForMajor(major)
		return found
	}
	if standardCatalog != nil && forEveryMajor(hasImage) {
		return reference(standardCatalog), nil
	}

	GinkgoWriter.Printf("No official catalog has %s for PostgreSQL %v\n", extension, majors)
	return nil, nil
}

// requireOfficialCatalog is selectOfficialCatalog for a spec testing the
// official catalogs on the PostgreSQL major under test:
//   - the spec fails when the minimal or the standard catalog isn't installed;
//   - the spec is skipped when both are installed but neither can provide
//     the extension for the major.
//
// It returns the catalog reference for the cluster and the extensions to list
// in its spec: the extension itself for the minimal catalog, none for the
// standard one, whose images already include it.
func requireOfficialCatalog(
	extension, standardFamily string,
) (*apiv1.ImageCatalogRef, []apiv1.ExtensionConfiguration) {
	major := int(env.PostgresVersion) //nolint:gosec // a PostgreSQL major version is a small number
	catalogRef, extensions := selectOfficialCatalog(extension, standardFamily, catalogsRequired, major)
	if catalogRef == nil {
		Skip(fmt.Sprintf("No official catalog has %s for PostgreSQL %d", extension, major))
	}
	return catalogRef, extensions
}
