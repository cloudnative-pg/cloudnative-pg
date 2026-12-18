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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/logpipe"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/logs"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	postgresutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PGAudit", Label(tests.LabelPostgresConfiguration), func() {
	const (
		clusterName     = "cluster-pgaudit"
		namespacePrefix = "cluster-pgaudit"
		level           = tests.Medium
	)

	It("audits statements with pgaudit", func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}

		catalogName, useExtensionImage := selectOfficialCatalog("pgaudit")
		namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())

		var extensions []apiv1.ExtensionConfiguration
		if useExtensionImage {
			// The image comes from the catalog entry
			extensions = []apiv1.ExtensionConfiguration{{Name: "pgaudit"}}
		}

		storageClass := env.DefaultStorageClass
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				ImageCatalogRef: &apiv1.ImageCatalogRef{
					TypedLocalObjectReference: corev1.TypedLocalObjectReference{
						APIGroup: &apiv1.SchemeGroupVersion.Group,
						Name:     catalogName,
						Kind:     "ClusterImageCatalog",
					},
					Major: int(env.PostgresVersion),
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: extensions,
					// Setting a pgaudit parameter makes the operator preload
					// the library and create the extension
					Parameters: map[string]string{"pgaudit.log": "ddl"},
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

		primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())

		By("verifying the operator created the pgaudit extension", func() {
			Eventually(pgasserts.QueryMatchExpectationPredicate(env, primary, postgresutils.PostgresDBName,
				"SELECT extname FROM pg_extension WHERE extname = 'pgaudit'", "pgaudit"),
				RetryTimeout).Should(Succeed())
		})

		By("running a DDL statement", func() {
			_, err := postgresutils.RunExecOverForward(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				namespace, clusterName, postgresutils.AppDBName,
				apiv1.ApplicationUserSecretSuffix,
				"CREATE TABLE pgaudit_check (id int)",
			)
			Expect(err).ToNot(HaveOccurred())
		})

		By("verifying the statement shows up as a pgaudit log record", func() {
			Eventually(func(g Gomega) bool {
				entries, err := logs.ParseJSONLogs(env.Ctx, env.Interface, namespace, primary.Name)
				g.Expect(err).ToNot(HaveOccurred())
				for _, entry := range entries {
					if entry["logger"] != logpipe.PgAuditRecordName {
						continue
					}
					// Indexing a nil map is safe, so a missing field just doesn't match
					record, _ := entry["record"].(map[string]interface{})
					audit, _ := record["audit"].(map[string]interface{})
					if statement, _ := audit["statement"].(string); strings.Contains(statement, "pgaudit_check") {
						return true
					}
				}
				return false
			}, RetryTimeout).WithPolling(2 * time.Second).Should(BeTrue())
		})
	})
})
