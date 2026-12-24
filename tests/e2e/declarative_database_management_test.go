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
	"time"

	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/internal/resources"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/namespaces"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// - spinning up a cluster, apply a declarative database on it

// Set of tests in which we use the declarative database CRD to add new databases on an existing cluster
var _ = Describe("Declarative database management", Label(tests.LabelSmoke, tests.LabelBasic,
	tests.LabelDeclarativeDatabases), func() {
	const (
		clusterManifest = fixturesDir + "/declarative_databases/cluster.yaml.template"
		level           = tests.Medium
	)

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	Context("in a plain vanilla cluster", Ordered, func() {
		const (
			namespacePrefix = "declarative-db"
			dbname          = "declarative"
		)
		var (
			clusterName, namespace string
			err                    error
		)

		BeforeAll(func() {
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())

			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
			Expect(err).ToNot(HaveOccurred())

			By("setting up cluster and declarative database CRD", func() {
				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
			})
		})

		assertDatabaseHasExpectedFields := func(namespace, primaryPod string, db apiv1.Database) {
			query := fmt.Sprintf("select count(*) from pg_catalog.pg_database where datname = '%s' "+
				"and encoding = pg_char_to_encoding('%s') and datctype = '%s' and datcollate = '%s'",
				db.Spec.Name, db.Spec.Encoding, db.Spec.LcCtype, db.Spec.LcCollate)
			Eventually(func(g Gomega) {
				stdout, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{
						Namespace: namespace,
						PodName:   primaryPod,
					},
					"postgres",
					query)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(stdout).Should(ContainSubstring("1"), "expected database not found")
			}, 30).Should(Succeed())
		}

		// assertDatabasePermissions checks, for every entry of the permissions of
		// the database, that the role holds the privilege if it is granted and
		// that it doesn't if it is revoked
		assertDatabasePermissions := func(database apiv1.Database) {
			primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			permissions := database.Spec.Permissions
			for privilege, entries := range map[string][]apiv1.UsageSpec{
				"CONNECT":   slices.Concat(permissions.Connect, permissions.All),
				"CREATE":    slices.Concat(permissions.Create, permissions.All),
				"TEMPORARY": slices.Concat(permissions.Temporary, permissions.All),
			} {
				for _, entry := range entries {
					granted := entry.Type != apiv1.RevokeUsageSpecType
					Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
						pgasserts.DatabasePrivilegeHeldQuery(database.Spec.Name, entry.Name, privilege),
						pgasserts.BoolPGOutput(granted)),
						30).Should(Succeed())
				}
			}
		}

		// assertDatabaseSetting checks the value that a parameter takes in a new
		// session of the database
		assertDatabaseSetting := func(databaseName, parameter, expectedValue string) {
			primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(databaseName),
				fmt.Sprintf("SELECT pg_catalog.current_setting('%s')", parameter),
				expectedValue),
				30).Should(Succeed())
		}

		// assertStoredDatabaseSetting checks the entry that PostgreSQL keeps in its
		// catalog for a parameter, which is how the default of the database is
		// stored, whatever the default of the instance is
		assertStoredDatabaseSetting := func(databaseName, parameter, expectedEntry string) {
			primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			query := fmt.Sprintf(
				`SELECT entry FROM pg_catalog.pg_db_role_setting s
				JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase,
				pg_catalog.unnest(s.setconfig) AS entry
				WHERE d.datname = '%s' AND s.setrole = 0 AND entry LIKE '%s=%%'`,
				databaseName, parameter)
			Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
				query, expectedEntry),
				30).Should(Succeed())
		}

		// assertDefaultConnectPrivileges checks that the operator revoked CONNECT
		// from PUBLIC on the database, and granted it to the metrics exporter
		assertDefaultConnectPrivileges := func(databaseName string) {
			primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
				pgasserts.DatabasePrivilegeHeldQuery(databaseName, "public", "CONNECT"),
				pgasserts.BoolPGOutput(false)),
				30).Should(Succeed())
			Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
				pgasserts.DatabasePrivilegeHeldQuery(databaseName, apiv1.MetricsExporterUserName, "CONNECT"),
				pgasserts.BoolPGOutput(true)),
				30).Should(Succeed())
		}

		assertTestDeclarativeDatabase := func(
			databaseManifest string,
			retainOnDeletion bool,
		) {
			var (
				database           apiv1.Database
				databaseObjectName string
			)
			By("applying Database CRD manifest", func() {
				resources.CreateResourceFromFile(env, namespace, databaseManifest)
				databaseObjectName, err = yaml.GetResourceNameFromYAML(env.Scheme, databaseManifest)
				Expect(err).NotTo(HaveOccurred())
			})
			By("ensuring the Database CRD succeeded reconciliation", func() {
				// get database object
				database = apiv1.Database{}
				databaseNamespacedName := types.NamespacedName{
					Namespace: namespace,
					Name:      databaseObjectName,
				}

				Eventually(func(g Gomega) {
					err := env.Client.Get(env.Ctx, databaseNamespacedName, &database)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
					g.Expect(database.Status.Message).Should(BeEmpty())
				}, 300).WithPolling(10 * time.Second).Should(Succeed())
			})

			By("verifying new database has been created with the expected fields", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
					pgasserts.DatabaseExistsQuery(dbname), "t"),
					30).Should(Succeed())

				assertDatabaseHasExpectedFields(namespace, primaryPodInfo.Name, database)
			})

			By("verifying the default CONNECT privileges of the new database", func() {
				// the manifest of the retained database sets them explicitly
				if retainOnDeletion {
					return
				}
				Expect(database.Spec.Permissions).To(BeNil())

				assertDefaultConnectPrivileges(database.Spec.Name)
			})

			By("verifying the extension presence in the target database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				for _, extSpec := range database.Spec.Extensions {
					Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
						pgasserts.ExtensionExistsQuery(extSpec.Name), pgasserts.BoolPGOutput(true)),
						30).Should(Succeed())
				}
			})

			By("verifying the schema presence in the target database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				for _, schemaSpec := range database.Spec.Schemas {
					Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
						pgasserts.SchemaExistsQuery(schemaSpec.Name), pgasserts.BoolPGOutput(true)),
						30).Should(Succeed())
				}
			})

			By("verifying the schema privileges have been granted in the target database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				for _, schemaSpec := range database.Spec.Schemas {
					if schemaSpec.Permissions == nil {
						continue
					}
					for _, usage := range schemaSpec.Permissions.Usage {
						granted := usage.Type != apiv1.RevokeUsageSpecType
						Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
							pgasserts.SchemaPrivilegeQuery(usage.Name, schemaSpec.Name, "USAGE"), pgasserts.BoolPGOutput(granted)),
							30).Should(Succeed())
					}
					for _, create := range schemaSpec.Permissions.Create {
						granted := create.Type != apiv1.RevokeUsageSpecType
						Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
							pgasserts.SchemaPrivilegeQuery(create.Name, schemaSpec.Name, "CREATE"), pgasserts.BoolPGOutput(granted)),
							30).Should(Succeed())
					}
				}
			})

			By("verifying the database permissions have been applied", func() {
				// only the manifest of the retained database has permissions
				if !retainOnDeletion {
					return
				}
				Expect(database.Spec.Permissions).ToNot(BeNil())

				assertDatabasePermissions(database)

				permissions := database.Spec.Permissions
				Expect(database.Status.Permissions).To(HaveLen(
					len(permissions.Connect) + len(permissions.Create) + len(permissions.Temporary) +
						3*len(permissions.All)))
				for _, status := range database.Status.Permissions {
					Expect(status.Applied).To(BeTrue(), status.Message)
				}
			})

			By("revoking what was granted through all", func() {
				if !retainOnDeletion {
					return
				}
				Expect(database.Spec.Permissions.All).ToNot(BeEmpty())

				databaseNamespacedName := types.NamespacedName{
					Namespace: namespace,
					Name:      databaseObjectName,
				}
				Eventually(func(g Gomega) {
					g.Expect(env.Client.Get(env.Ctx, databaseNamespacedName, &database)).To(Succeed())
					for i := range database.Spec.Permissions.All {
						database.Spec.Permissions.All[i].Type = apiv1.RevokeUsageSpecType
					}
					g.Expect(env.Client.Update(env.Ctx, &database)).To(Succeed())
				}, 30).Should(Succeed())

				Eventually(func(g Gomega) {
					g.Expect(env.Client.Get(env.Ctx, databaseNamespacedName, &database)).To(Succeed())
					g.Expect(database.Status.ObservedGeneration).To(Equal(database.Generation))
					g.Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
				}, 300).WithPolling(10 * time.Second).Should(Succeed())

				assertDatabasePermissions(database)
			})

			By("verifying the database settings have been applied", func() {
				// only the manifest of the retained database has settings
				if !retainOnDeletion {
					return
				}
				Expect(database.Spec.Settings).ToNot(BeEmpty())

				Expect(database.Status.Settings).To(HaveLen(len(database.Spec.Settings)))
				for _, status := range database.Status.Settings {
					Expect(status.Applied).To(BeTrue(), status.Message)
				}

				// a new session in the database gets the settings as its defaults
				assertDatabaseSetting(database.Spec.Name, "search_path", `test_schema, "$user", public`)
				assertDatabaseSetting(database.Spec.Name, "statement_timeout", "30s")
			})

			By("changing and resetting the database settings", func() {
				if !retainOnDeletion {
					return
				}

				databaseNamespacedName := types.NamespacedName{
					Namespace: namespace,
					Name:      databaseObjectName,
				}
				Eventually(func(g Gomega) {
					g.Expect(env.Client.Get(env.Ctx, databaseNamespacedName, &database)).To(Succeed())
					database.Spec.Settings = []apiv1.SettingSpec{
						{Name: "search_path", Value: "public"},
						{Name: "statement_timeout", Ensure: apiv1.EnsureAbsent},
						{Name: "session_preload_libraries", Value: ""},
					}
					g.Expect(env.Client.Update(env.Ctx, &database)).To(Succeed())
				}, 30).Should(Succeed())

				Eventually(func(g Gomega) {
					g.Expect(env.Client.Get(env.Ctx, databaseNamespacedName, &database)).To(Succeed())
					g.Expect(database.Status.ObservedGeneration).To(Equal(database.Generation))
					g.Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
				}, 300).WithPolling(10 * time.Second).Should(Succeed())

				assertDatabaseSetting(database.Spec.Name, "search_path", "public")
				// the value of the instance, as the one of the database is gone
				assertDatabaseSetting(database.Spec.Name, "statement_timeout", "0")

				// the empty list is stored as such, not as a list of one empty
				// element that would make every connection fail: the previous
				// assertions are connections to the database
				assertStoredDatabaseSetting(database.Spec.Name, "session_preload_libraries",
					"session_preload_libraries=")
			})

			By("verifying the fdw presence in the target database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				for _, fdwSpec := range database.Spec.FDWs {
					Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
						pgasserts.FDWExistsQuery(fdwSpec.Name), pgasserts.BoolPGOutput(true)),
						30).Should(Succeed())
				}
			})

			By("verifying the foreign server presence in the target database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				for _, serverSpec := range database.Spec.Servers {
					Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, exec.DatabaseName(database.Spec.Name),
						pgasserts.ForeignServerExistsQuery(serverSpec.Name), pgasserts.BoolPGOutput(true)),
						30).Should(Succeed())
				}
			})

			By("removing the Database object", func() {
				Expect(objects.Delete(env.Ctx, env.Client, &database)).To(Succeed())
			})

			By("verifying the retention policy in the postgres database", func() {
				primaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())

				Eventually(pgasserts.QueryMatchExpectationPredicate(env, primaryPodInfo, postgres.PostgresDBName,
					pgasserts.DatabaseExistsQuery(dbname), pgasserts.BoolPGOutput(retainOnDeletion)),
					30).Should(Succeed())
			})
		}

		It("revokes CONNECT from PUBLIC on the databases of a new cluster", func() {
			for _, databaseName := range []string{postgres.PostgresDBName, "template1", postgres.AppDBName} {
				By(fmt.Sprintf("checking the database %q", databaseName), func() {
					assertDefaultConnectPrivileges(databaseName)
				})
			}
		})

		When("Database CRD reclaim policy is set to delete", func() {
			It("can manage a declarative database and delete it in Postgres", func() {
				databaseManifest := fixturesDir +
					"/declarative_databases/database-with-delete-reclaim-policy.yaml.template"
				assertTestDeclarativeDatabase(databaseManifest,
					false)
			})
		})

		When("Database CRD reclaim policy is set to retain", func() {
			It("can manage a declarative database and release it", func() {
				databaseManifest := fixturesDir + "/declarative_databases/database.yaml.template"
				assertTestDeclarativeDatabase(databaseManifest, true)
			})
		})
	})

	Context("in a Namespace to be deleted manually", func() {
		const (
			namespace = "declarative-db-finalizers"
		)
		var (
			err                error
			clusterName        string
			databaseObjectName string
		)
		It("will not prevent the deletion of the namespace with lagging finalizers", func() {
			By("setting up the new namespace and cluster", func() {
				err = namespaces.CreateNamespace(env.Ctx, env.Client, namespace)
				Expect(err).ToNot(HaveOccurred())

				clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
				Expect(err).ToNot(HaveOccurred())

				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
			})
			By("creating the database", func() {
				databaseManifest := fixturesDir +
					"/declarative_databases/database-with-delete-reclaim-policy.yaml.template"
				databaseObjectName, err = yaml.GetResourceNameFromYAML(env.Scheme, databaseManifest)
				Expect(err).NotTo(HaveOccurred())
				resources.CreateResourceFromFile(env, namespace, databaseManifest)
			})
			By("ensuring the database is reconciled successfully", func() {
				// get database object
				dbObj := &apiv1.Database{}
				databaseNamespacedName := types.NamespacedName{
					Namespace: namespace,
					Name:      databaseObjectName,
				}
				Eventually(func(g Gomega) {
					err := env.Client.Get(env.Ctx, databaseNamespacedName, dbObj)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(dbObj.Status.Applied).Should(HaveValue(BeTrue()))
				}, 300).WithPolling(10 * time.Second).Should(Succeed())
			})
			By("deleting the namespace and making sure it succeeds before timeout", func() {
				err := namespaces.DeleteNamespaceAndWait(env.Ctx, env.Client, namespace, 120)
				Expect(err).ToNot(HaveOccurred())
				// we need to cleanup testing logs adhoc since we are not using a testingNamespace for this test
				err = namespaces.CleanupClusterLogs(namespace, CurrentSpecReport().Failed())
				Expect(err).ToNot(HaveOccurred())
			})
		})
	})
})
