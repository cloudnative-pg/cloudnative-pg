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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/environment"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	postgresutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostGIS", Label(tests.LabelPostgresConfiguration), func() {
	const (
		clusterName     = "cluster-postgis"
		namespacePrefix = "cluster-postgis"
		level           = tests.Medium
	)

	It("runs spatial queries with PostGIS", func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}

		catalogRef, extensions := requireOfficialCatalog("postgis", environment.CatalogFamilyPostGIS)
		namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())

		storageClass := env.DefaultStorageClass
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
			Spec: apiv1.ClusterSpec{
				Instances:       1,
				ImageCatalogRef: catalogRef,
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						PostInitApplicationSQL: []string{"CREATE EXTENSION postgis"},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: extensions,
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size:         "1Gi",
					StorageClass: &storageClass,
				},
			},
		}

		By("creating the cluster", func() {
			_, err := objects.Create(env.Ctx, env.Client, cluster)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
		})

		By("running a spatial query", func() {
			row, err := postgresutils.RunQueryRowOverForward(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				namespace, clusterName, postgresutils.AppDBName,
				apiv1.ApplicationUserSecretSuffix,
				"SELECT ST_AsText(geom), ST_Area(geom)"+
					" FROM (SELECT ST_GeomFromText('POLYGON((0 0, 0 10, 10 10, 10 0, 0 0))', 4326) AS geom) AS g",
			)
			Expect(err).ToNot(HaveOccurred())

			var wkt, area string
			Expect(row.Scan(&wkt, &area)).To(Succeed())
			Expect(wkt).To(Equal("POLYGON((0 0,0 10,10 10,10 0,0 0))"))
			Expect(area).To(Equal("100"))
		})
	})
})
