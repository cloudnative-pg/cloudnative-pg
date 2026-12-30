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

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	backupasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/backup"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	objectstoreasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/objectstore"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/internal/resources"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objectstore"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/secrets"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Object-store backup scenarios that go beyond a plain backup/restore
// round-trip: scheduled backups (immediate, suspend and resume), choosing the
// backup target, point-in-time recovery, and restoring after a switchover. They
// share one cluster archiving through plugin-barman-cloud.
var _ = Describe("plugin-barman-cloud scheduled backups, standby target and PITR",
	Label(tests.LabelPluginBarmanCloud, tests.LabelBackupRestore), func() {
		const (
			clusterManifest            = fixturesDir + "/plugin_barman_cloud/cluster-plugin-backup-features.yaml.template"
			scheduledManifest          = fixturesDir + "/plugin_barman_cloud/scheduled-backup-immediate-plugin.yaml"
			standbyBackupManifest      = fixturesDir + "/plugin_barman_cloud/backup-plugin-standby.yaml"
			suspendManifest            = fixturesDir + "/plugin_barman_cloud/scheduled-backup-suspend-plugin.yaml"
			archiveOnlyReplicaManifest = fixturesDir +
				"/plugin_barman_cloud/cluster-archive-only-replica-plugin.yaml.template"
			restoreAfterSwitchoverManifest = fixturesDir +
				"/plugin_barman_cloud/cluster-restore-after-switchover-plugin.yaml.template"
			suspendBackupName = "scheduled-backup-plugin-suspend"
			// Matches metadata.name of the cluster fixture and the barmanObjectName
			// parameter it references.
			clusterName         = "cluster-plugin-backup"
			scheduledBackupName = "scheduled-backup-plugin-immediate"
			pluginName          = "barman-cloud.cloudnative-pg.io"
			pitrTable           = "for_restore"
			pitrRestoredCluster = "cluster-plugin-backup-pitr"
			level               = tests.High
		)

		Context("on a cluster archiving through the plugin", Ordered, func() {
			var namespace string

			BeforeAll(func() {
				// Skip before building anything below the required depth
				if testLevelEnv.Depth < int(level) {
					Skip("Test depth is lower than the amount requested for this test")
				}

				const namespacePrefix = "plugin-backup-features"
				var err error
				namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())

				setupPluginObjectStore(namespace, clusterName)

				By("creating a cluster that archives through the plugin", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
					backupasserts.AssertArchiveConditionMet(env, namespace, clusterName, 120)
				})
			})

			It("runs a scheduled backup through the plugin", func() {
				backupasserts.AssertScheduledBackupsImmediate(env, namespace, scheduledManifest, scheduledBackupName)
				backupasserts.AssertBackupConditionInClusterStatus(env, namespace, clusterName)
				By("verifying the base backup is on the object store", func() {
					latestTar := objectstore.GetFilePath(clusterName, "data.tar")
					Eventually(func() (int, error) {
						return objectstore.CountFiles(objectStoreEnv, latestTar)
					}, 60).Should(BeEquivalentTo(1))
				})
			})

			It("backs up from a standby through the plugin", func() {
				By("taking a backup with a prefer-standby target", func() {
					// onlyTargetStandbys makes Execute assert the backup ran on
					// an instance other than the primary.
					backups.Execute(env.Ctx, env.Client, env.Scheme, namespace, standbyBackupManifest, true,
						testTimeouts[timeouts.BackupIsReady])
				})

				By("verifying the base backup is on the object store", func() {
					latestTar := objectstore.GetFilePath(clusterName, "data.tar")
					Eventually(func() (int, error) {
						return objectstore.CountFiles(objectStoreEnv, latestTar)
					}, 60).Should(BeEquivalentTo(2))
				})
			})

			It("restores to a point in time from a plugin backup", func() {
				// The base backups of the previous specs predate this table, so the
				// restore below replays its creation and the first two rows from the
				// archived WAL, then stops at the recovery target before the third.
				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    pitrTable,
				})

				var targetTime string
				By("getting the recovery target timestamp", func() {
					ts, err := postgres.GetCurrentTimestamp(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						namespace, clusterName,
					)
					Expect(err).ToNot(HaveOccurred())
					targetTime = ts
				})

				By("writing a row beyond the recovery target", func() {
					forward, conn, err := postgres.ForwardPSQLConnection(
						env.Ctx,
						env.Client,
						env.Interface,
						env.RestClientConfig,
						namespace,
						clusterName,
						postgres.AppDBName,
						apiv1.ApplicationUserSecretSuffix,
					)
					defer func() {
						_ = conn.Close()
						forward.Close()
					}()
					Expect(err).ToNot(HaveOccurred())
					pgasserts.InsertRecordIntoTable(pitrTable, 3, conn)
				})

				By("archiving the WAL holding the recovery target", func() {
					objectstoreasserts.AssertArchiveWalOnObjectStore(
						env, testTimeouts, objectStoreEnv, namespace, clusterName, clusterName)
				})

				By("restoring into a new cluster up to the recovery target", func() {
					_, err := backups.CreateClusterFromExternalClusterBackupWithPITRUsingPlugin(
						env.Ctx, env.Client,
						namespace, pitrRestoredCluster, clusterName, pluginName, targetTime)
					Expect(err).ToNot(HaveOccurred())
					clusterasserts.AssertClusterIsReady(env, namespace, pitrRestoredCluster,
						testTimeouts[timeouts.ClusterIsReady])
				})

				backupasserts.AssertClusterWasRestoredWithPITRAndApplicationDB(env, testTimeouts,
					namespace, pitrRestoredCluster, pitrTable, "00000002")
			})

			It("feeds a replica cluster only from the object store", func() {
				const replTable = "for_restore_repl"
				tableLocator := pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    replTable,
				}
				pgasserts.AssertCreateTestData(env, tableLocator)
				objectstoreasserts.AssertArchiveWalOnObjectStore(env, testTimeouts, objectStoreEnv,
					namespace, clusterName, clusterName)

				replicaName, err := yaml.GetResourceNameFromYAML(env.Scheme, archiveOnlyReplicaManifest)
				Expect(err).ToNot(HaveOccurred())
				By("creating a replica cluster with no connection to the source", func() {
					resources.CreateResourceFromFile(env, namespace, archiveOnlyReplicaManifest)
					// We give more time than the usual, since the recovery is slower
					clusterasserts.AssertClusterIsReady(env, namespace, replicaName,
						testTimeouts[timeouts.ClusterIsReadySlow])
				})

				By("verifying the replica has the data written before it was created", func() {
					// A replica cluster doesn't create its own credentials: use the source's
					appUser, appUserPass, err := secrets.GetCredentials(env.Ctx, env.Client,
						clusterName, namespace, apiv1.ApplicationUserSecretSuffix)
					Expect(err).ToNot(HaveOccurred())
					forward, conn, err := postgres.ForwardPSQLConnectionWithCreds(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						namespace, replicaName, postgres.AppDBName, appUser, appUserPass,
					)
					Expect(err).ToNot(HaveOccurred())
					defer func() {
						_ = conn.Close()
						forward.Close()
					}()
					var count int
					Expect(conn.QueryRow("SELECT count(*) FROM " + replTable).Scan(&count)).To(Succeed())
					Expect(count).To(Equal(2))
				})

				By("writing on the source and archiving the WAL", func() {
					forward, conn, err := postgres.ForwardPSQLConnection(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						namespace, clusterName, postgres.AppDBName, apiv1.ApplicationUserSecretSuffix,
					)
					Expect(err).ToNot(HaveOccurred())
					defer func() {
						_ = conn.Close()
						forward.Close()
					}()
					pgasserts.InsertRecordIntoTable(replTable, 3, conn)
					objectstoreasserts.AssertArchiveWalOnObjectStore(env, testTimeouts, objectStoreEnv,
						namespace, clusterName, clusterName)
				})

				By("verifying the replica fetches the new row from the object store", func() {
					appUser, appUserPass, err := secrets.GetCredentials(env.Ctx, env.Client,
						clusterName, namespace, apiv1.ApplicationUserSecretSuffix)
					Expect(err).ToNot(HaveOccurred())
					Eventually(func(g Gomega) {
						forward, conn, err := postgres.ForwardPSQLConnectionWithCreds(
							env.Ctx, env.Client, env.Interface, env.RestClientConfig,
							namespace, replicaName, postgres.AppDBName, appUser, appUserPass,
						)
						g.Expect(err).ToNot(HaveOccurred())
						defer func() {
							_ = conn.Close()
							forward.Close()
						}()
						var count int
						g.Expect(conn.QueryRow("SELECT count(*) FROM " + replTable).Scan(&count)).To(Succeed())
						g.Expect(count).To(Equal(3))
					}, testTimeouts[timeouts.ClusterIsReady]).Should(Succeed())
				})

				By("verifying the designated primary has its replica attached", func() {
					replica, err := clusterutils.Get(env.Ctx, env.Client, namespace, replicaName)
					Expect(err).ToNot(HaveOccurred())
					primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, replicaName)
					Expect(err).ToNot(HaveOccurred())
					connected, err := postgres.CountReplicas(env.Ctx, env.Client, env.Interface,
						env.RestClientConfig, primary, RetryTimeout)
					Expect(connected, err).To(BeEquivalentTo(replica.Spec.Instances - 1))
				})
			})

			It("restores a cluster whose source switched over, with data written after the switchover", func() {
				const (
					preSwitchoverTable  = "to_restore_pre_switchover"
					postSwitchoverTable = "to_restore_post_switchover"
				)
				historyFiles := objectstore.GetFilePath(clusterName, "*.history.gz")

				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    preSwitchoverTable,
				})

				previous := 0
				By("counting the timeline history files in the object store", func() {
					var err error
					previous, err = objectstore.CountFiles(objectStoreEnv, historyFiles)
					Expect(err).ToNot(HaveOccurred())
				})

				By("performing a switchover", func() {
					clusterasserts.AssertSwitchover(env, testTimeouts, namespace, clusterName)
				})

				By("checking a new timeline history file reaches the object store", func() {
					Eventually(func() (int, error) {
						return objectstore.CountFiles(objectStoreEnv, historyFiles)
					}, 60).Should(BeNumerically(">", previous))
				})

				By("writing data on the new timeline and archiving it", func() {
					pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
						Namespace:    namespace,
						ClusterName:  clusterName,
						DatabaseName: postgres.AppDBName,
						TableName:    postSwitchoverTable,
					})
					objectstoreasserts.AssertArchiveWalOnObjectStore(
						env, testTimeouts, objectStoreEnv, namespace, clusterName, clusterName)
				})

				By("restoring a new cluster and verifying data from both timelines is present", func() {
					resources.CreateResourceFromFile(env, namespace, restoreAfterSwitchoverManifest)
					restoredName, err := yaml.GetResourceNameFromYAML(env.Scheme, restoreAfterSwitchoverManifest)
					Expect(err).ToNot(HaveOccurred())
					clusterasserts.AssertClusterIsReady(env, namespace, restoredName,
						testTimeouts[timeouts.ClusterIsReadySlow])

					for _, table := range []string{preSwitchoverTable, postSwitchoverTable} {
						pgasserts.AssertDataExpectedCount(env, pgasserts.TableLocator{
							Namespace:    namespace,
							ClusterName:  restoredName,
							DatabaseName: postgres.AppDBName,
							TableName:    table,
						}, 2)
					}
				})
			})

			It("suspends and resumes scheduled backups", func() {
				latestTar := objectstore.GetFilePath(clusterName, "data.tar")
				tarsBefore, err := objectstore.CountFiles(objectStoreEnv, latestTar)
				Expect(err).ToNot(HaveOccurred())

				By("scheduling backups", func() {
					backupasserts.AssertScheduledBackupsAreScheduled(env, namespace, suspendManifest, 300)
					// The earlier specs of this cluster already left base backups on
					// the object store: expect the scheduled one to add a new one.
					// The schedule fires on the minute boundary (every 60s), so allow
					// one full period plus the time a backup takes to complete.
					Eventually(func() (int, error) {
						return objectstore.CountFiles(objectStoreEnv, latestTar)
					}, 60+testTimeouts[timeouts.BackupIsReady]).Should(BeNumerically(">", tarsBefore),
						fmt.Sprintf("verify the number of backups %v increases from %v", latestTar, tarsBefore))
				})

				backupasserts.AssertSuspendScheduleBackups(env, namespace, suspendBackupName)
			})
		})
	})
