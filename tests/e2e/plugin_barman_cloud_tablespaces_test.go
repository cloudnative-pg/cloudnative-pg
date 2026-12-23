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
	"path/filepath"
	"slices"
	"strings"
	"time"

	pgTime "github.com/cloudnative-pg/machinery/pkg/postgres/time"
	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	backupasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/backup"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	objectstoreasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/objectstore"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	storageasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/internal/resources"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objectstore"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Tablespaces backup/restore scenario: a cluster with tablespaces archives
// through plugin-barman-cloud, is backed up through the plugin, and is restored
// into a new cluster whose tablespaces are recreated from the backup. It
// verifies tablespaces survive a plugin backup/restore round-trip.
var _ = Describe("plugin-barman-cloud tablespaces backup and restore",
	Label(tests.LabelPluginBarmanCloud, tests.LabelTablespaces, tests.LabelBackupRestore), func() {
		const (
			tbsFixtures         = fixturesDir + "/tablespaces"
			srcManifest         = tbsFixtures + "/cluster-with-tablespaces-plugin.yaml.template"
			restoreManifest     = tbsFixtures + "/restore-cluster-from-plugin-tablespaces.yaml.template"
			backupManifest      = tbsFixtures + "/backup-cluster-tablespaces-plugin.yaml"
			fullBackupManifest  = tbsFixtures + "/backup-cluster-tablespaces-plugin-full.yaml"
			restoreFullManifest = tbsFixtures + "/restore-cluster-from-plugin-tablespaces-full.yaml.template"
			srcClusterName      = "cluster-tablespaces-plugin"
			restoredClusterName = "cluster-restore-tablespaces-plugin"
			numTablespaces      = 2
			testTablespace      = "atablespace"
			testTableName       = "tbs_restore"
			level               = tests.High
		)

		BeforeEach(func() {
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}
		})

		It("backs up and restores a cluster with tablespaces through the plugin", func() {
			const namespacePrefix = "plugin-tablespaces-backup"
			namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())

			setupPluginObjectStore(namespace, srcClusterName)

			By("creating the source cluster with tablespaces archiving through the plugin", func() {
				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, srcClusterName, srcManifest)
			})

			By("writing data into a tablespace once WAL archiving is working", func() {
				// Waiting for ContinuousArchiving and writing data (which generates
				// WAL) ensures the WAL needed to reach a consistent recovery point
				// is archived, so the standalone restore below can complete.
				backupasserts.AssertArchiveConditionMet(env, namespace, srcClusterName, 120)
				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  srcClusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    testTableName,
					Tablespace:   testTablespace,
				})
			})

			By("backing up the source cluster through the plugin", func() {
				backups.Execute(env.Ctx, env.Client, env.Scheme, namespace, backupManifest, false,
					testTimeouts[timeouts.BackupIsReady])
			})

			assertArchiveWalClosingPluginBackup(namespace, srcClusterName)

			By("verifying the number of tars in the first base backup", func() {
				// data.tar and one tar for each of the tablespaces
				latestBaseBackupContainsExpectedTars(srcClusterName, 1, numTablespaces+1)
			})

			By("restoring into a new cluster with tablespaces through the plugin", func() {
				resources.CreateResourceFromFile(env, namespace, restoreManifest)
				// Restoring a cluster with tablespaces can take noticeably longer.
				clusterasserts.AssertClusterIsReady(env, namespace, restoredClusterName,
					testTimeouts[timeouts.ClusterIsReadySlow])
			})

			By("verifying the restored cluster has the tablespaces", func() {
				restoredCluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, restoredClusterName)
				Expect(err).ToNot(HaveOccurred())
				AssertClusterHasMountPointsAndVolumesForTablespaces(restoredCluster, numTablespaces,
					testTimeouts[timeouts.Short])
				AssertClusterHasPvcsAndDataDirsForTablespaces(restoredCluster, testTimeouts[timeouts.Short])
				AssertDatabaseContainsTablespaces(restoredCluster, testTimeouts[timeouts.Short])

				// Confirm the data stored in the tablespace was actually restored
				// from the backup, not just that the tablespace exists.
				pgasserts.AssertDataExpectedCount(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  restoredClusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    testTableName,
					Tablespace:   testTablespace,
				}, 2)
			})

			By("adding a new tablespace to the source cluster", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, srcClusterName)
				Expect(err).ToNot(HaveOccurred())
				storageClassName := config.Current().Storage.StorageClass
				addTablespaces(cluster, []apiv1.TablespaceConfiguration{
					{
						Name:  "thirdtablespace",
						Owner: apiv1.DatabaseRoleRef{Name: "dante"},
						Storage: apiv1.StorageConfiguration{
							Size:         "1Gi",
							StorageClass: &storageClassName,
						},
					},
				})

				clusterasserts.AssertClusterIsReady(env, namespace, srcClusterName,
					testTimeouts[timeouts.ClusterIsReady])
				cluster, err = clusterutils.Get(env.Ctx, env.Client, namespace, srcClusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.Spec.Tablespaces).To(HaveLen(numTablespaces + 1))
				AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, numTablespaces+1,
					testTimeouts[timeouts.PodRollout])
				AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				assertTablespaceOwner(cluster, testTablespace, "app")
				assertTablespaceOwner(cluster, "anothertablespace", "alpha")
				assertTablespaceOwner(cluster, "thirdtablespace", "dante")
				// 2 pods x 3 tablespaces on the source cluster, plus the
				// 2 pods x 2 tablespaces of the cluster restored above.
				eventuallyHasExpectedNumberOfPVCs(2*(numTablespaces+1)+2*numTablespaces, namespace)
			})

			By("backing up the cluster again through the plugin", func() {
				backups.Execute(env.Ctx, env.Client, env.Scheme, namespace, fullBackupManifest, false,
					testTimeouts[timeouts.BackupIsReady])
				assertArchiveWalClosingPluginBackup(namespace, srcClusterName)
				backupasserts.AssertBackupConditionInClusterStatus(env, namespace, srcClusterName)
			})

			By("verifying the number of completed backups", func() {
				eventuallyHasCompletedBackups(namespace, 2)
			})

			By("verifying the number of tars in the latest base backup", func() {
				// 4 tars in the latest base backup: data.tar and one for each of
				// the 3 tablespaces
				latestBaseBackupContainsExpectedTars(srcClusterName, 2, numTablespaces+2)
			})

			By("restoring the backup taken after the third tablespace", func() {
				restoredFullName, err := yaml.GetResourceNameFromYAML(env.Scheme, restoreFullManifest)
				Expect(err).ToNot(HaveOccurred())
				resources.CreateResourceFromFile(env, namespace, restoreFullManifest)
				// A delay of 5 min when restoring with tablespaces is normal, let's give extra time
				clusterasserts.AssertClusterIsReady(env, namespace, restoredFullName,
					testTimeouts[timeouts.ClusterIsReadySlow])

				restored, err := clusterutils.Get(env.Ctx, env.Client, namespace, restoredFullName)
				Expect(err).ToNot(HaveOccurred())
				Expect(restored.Spec.Tablespaces).To(HaveLen(numTablespaces + 1))
				AssertClusterHasMountPointsAndVolumesForTablespaces(restored, numTablespaces+1,
					testTimeouts[timeouts.Short])
				AssertClusterHasPvcsAndDataDirsForTablespaces(restored, testTimeouts[timeouts.Short])
				AssertDatabaseContainsTablespaces(restored, testTimeouts[timeouts.Short])
				assertTablespaceOwner(restored, testTablespace, "app")
				assertTablespaceOwner(restored, "anothertablespace", "alpha")
				assertTablespaceOwner(restored, "thirdtablespace", "dante")
			})
		})
	})

// Tablespaces and volume snapshot support: an online volume snapshot backup of
// a cluster with tablespaces, whose WALs are archived (and fetched during
// recovery) through plugin-barman-cloud, is restored both as-is and with
// point-in-time recovery.
var _ = Describe("plugin-barman-cloud tablespaces volume snapshot backup and restore",
	Label(tests.LabelPluginBarmanCloud, tests.LabelTablespaces, tests.LabelSnapshot, tests.LabelBackupRestore),
	Ordered, func() {
		const (
			tbsFixtures     = fixturesDir + "/tablespaces"
			clusterManifest = tbsFixtures + "/cluster-volume-snapshot-tablespaces-plugin.yaml.template"
			backupManifest  = tbsFixtures + "/backup-volume-snapshot-tablespaces-plugin.yaml"
			restoreManifest = tbsFixtures + "/cluster-volume-snapshot-tablespaces-restore-plugin.yaml.template"
			pitrManifest    = tbsFixtures + "/cluster-volume-snapshot-tablespaces-pitr-plugin.yaml.template"
			clusterName     = "cluster-tablespaces-volume-snapshot-plugin"
			level           = tests.Medium

			snapshotDataEnv       = "SNAPSHOT_PLUGIN_TBS_PITR_PGDATA"
			snapshotWalEnv        = "SNAPSHOT_PLUGIN_TBS_PITR_PGWAL"
			snapshotTbsEnv        = "SNAPSHOT_PLUGIN_TBS_PITR_PGTABLESPACE"
			recoveryTargetTimeEnv = "SNAPSHOT_PLUGIN_TBS_PITR"

			tablespace1 = "tbs1"
			table1      = "test_tbs1"
			tablespace2 = "tbs2"
			table2      = "test_tbs2"
		)

		var (
			namespace    string
			backupName   string
			backupObject *apiv1.Backup
		)

		BeforeAll(func() {
			// Skip before building anything below the required depth
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}

			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "plugin-tablespaces-snapshot")
			Expect(err).ToNot(HaveOccurred())

			// The template variables are global: don't leak them to other specs.
			DeferCleanup(func() {
				config.UnsetTemplateVariable("BACKUP_NAME")
				config.UnsetTemplateVariable(recoveryTargetTimeEnv)
				config.UnsetTemplateVariable(snapshotDataEnv)
				config.UnsetTemplateVariable(snapshotWalEnv)
				for _, tablespace := range []string{tablespace1, tablespace2} {
					config.UnsetTemplateVariable(snapshotTbsEnv + "_" + tablespace)
				}
			})

			setupPluginObjectStore(namespace, clusterName)

			By("creating the source cluster with tablespaces archiving through the plugin", func() {
				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
			})
		})

		It("has the tablespaces mounted and created on the source cluster", func() {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.Short])
			AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.Short])
			AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.Short])
		})

		It("creates a volume snapshot backup of the cluster with tablespaces", func() {
			By("writing data into both tablespaces", func() {
				backupasserts.AssertArchiveConditionMet(env, namespace, clusterName, 120)
				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    table1,
					Tablespace:   tablespace1,
				})
				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    table2,
					Tablespace:   tablespace2,
				})
				objectstoreasserts.CheckPointAndSwitchWalOnPrimary(env, namespace, clusterName)
			})

			var err error
			backupName, err = yaml.GetResourceNameFromYAML(env.Scheme, backupManifest)
			Expect(err).ToNot(HaveOccurred())

			By(fmt.Sprintf("creating backup %s and waiting for it to complete", backupName), func() {
				backupObject = backups.Execute(env.Ctx, env.Client, env.Scheme,
					namespace, backupManifest, false,
					testTimeouts[timeouts.VolumeSnapshotIsReady])
			})
			backupasserts.AssertBackupConditionInClusterStatus(env, namespace, clusterName)

			By("checking that volumeSnapshots are properly labeled", func() {
				storageasserts.AssertVolumeSnapshotsAreLabeled(env, namespace, clusterName, backupObject)
				// 3 snapshots: PGDATA and the 2 tablespaces, the WAL volume is skipped.
				Expect(backupObject.Status.BackupSnapshotStatus.Elements).To(HaveLen(3))
			})

			assertArchiveWalClosingPluginBackup(namespace, clusterName)
		})

		It("creates a volume snapshot backup from a standby using the kubectl plugin", func() {
			// The backup name is also a label value: keep it within 63 characters.
			standbyBackupName := clusterName + "-sb-" + pgTime.GetCurrentTimestampWithFormat("20060102150405")

			By("creating the backup through the kubectl plugin", func() {
				Eventually(func() error {
					return backups.CreateOnDemandBackupViaKubectlPlugin(
						namespace,
						clusterName,
						standbyBackupName,
						apiv1.BackupTargetStandby,
						apiv1.BackupMethodVolumeSnapshot,
					)
				}).WithTimeout(time.Minute).WithPolling(5 * time.Second).Should(Succeed())

				// Archiving a WAL on a standby backup forces the checkpoint it needs.
				assertArchiveWalClosingPluginBackup(namespace, clusterName)
			})

			var standbyBackup *apiv1.Backup
			By("waiting for the backup to complete", func() {
				Eventually(func(g Gomega) {
					backup := &apiv1.Backup{}
					err := env.Client.Get(env.Ctx,
						types.NamespacedName{Namespace: namespace, Name: standbyBackupName}, backup)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted),
						"backup error: %s", backup.Status.Error)
					// 3 snapshots: PGDATA and the 2 tablespaces, the WAL volume is skipped.
					g.Expect(backup.Status.BackupSnapshotStatus.Elements).To(HaveLen(3))
					standbyBackup = backup
				}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
			})

			storageasserts.AssertVolumeSnapshotsAreLabeled(env, namespace, clusterName, standbyBackup)

			// The restore and the PITR below use the standby backup.
			backupName = standbyBackupName
			backupObject = standbyBackup
		})

		It("restores a cluster from the volume snapshot backup", func() {
			config.SetTemplateVariable("BACKUP_NAME", backupName)
			restoredName, err := yaml.GetResourceNameFromYAML(env.Scheme, restoreManifest)
			Expect(err).ToNot(HaveOccurred())

			By("creating the cluster to be restored through snapshot", func() {
				resources.CreateResourceFromFile(env, namespace, restoreManifest)
				clusterasserts.AssertClusterIsReady(env, namespace, restoredName,
					testTimeouts[timeouts.ClusterIsReadySlow])
			})

			assertTablespacesRestoredCluster(namespace, restoredName, 2, table1, table2)
		})

		It("recovers from the volume snapshot backup with PITR", func() {
			By("inserting more rows and picking the recovery target time", func() {
				forward, conn, err := postgres.ForwardPSQLConnection(env.Ctx, env.Client, env.Interface,
					env.RestClientConfig, namespace, clusterName, postgres.AppDBName,
					apiv1.ApplicationUserSecretSuffix)
				Expect(err).ToNot(HaveOccurred())
				defer func() {
					_ = conn.Close()
					forward.Close()
				}()

				// Rows 3 and 4 must be present after the recovery
				for _, table := range []string{table1, table2} {
					pgasserts.InsertRecordIntoTable(table, 3, conn)
					pgasserts.InsertRecordIntoTable(table, 4, conn)
				}

				// GetCurrentTimestamp rounds down to the second: wait to avoid
				// excluding the rows above from the recovery target.
				time.Sleep(1 * time.Second)
				recoveryTargetTime, err := postgres.GetCurrentTimestamp(env.Ctx, env.Client, env.Interface,
					env.RestClientConfig, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				config.SetTemplateVariable(recoveryTargetTimeEnv, recoveryTargetTime)

				// Rows 5 and 6 must not be present after the recovery
				for _, table := range []string{table1, table2} {
					pgasserts.InsertRecordIntoTable(table, 5, conn)
					pgasserts.InsertRecordIntoTable(table, 6, conn)
				}
			})

			By("archiving the current WAL", func() {
				objectstoreasserts.AssertArchiveWalOnObjectStore(env, testTimeouts, objectStoreEnv,
					namespace, clusterName, clusterName)
			})

			By("exporting the volume snapshot names to the recovery manifest", func() {
				storageasserts.AssertSnapshotTemplateVariables(env, namespace, clusterName, backupObject,
					storage.SnapshotTemplateVariables{
						DataSnapshot:             snapshotDataEnv,
						WalSnapshot:              snapshotWalEnv,
						TablespaceSnapshotPrefix: snapshotTbsEnv,
					})
			})

			pitrClusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, pitrManifest)
			Expect(err).ToNot(HaveOccurred())

			By("creating the cluster recovered with PITR", func() {
				resources.CreateResourceFromFile(env, namespace, pitrManifest)
				clusterasserts.AssertClusterIsReady(env, namespace, pitrClusterName,
					testTimeouts[timeouts.ClusterIsReadySlow])
			})

			assertTablespacesRestoredCluster(namespace, pitrClusterName, 4, table1, table2)
		})
	})

// assertTablespacesRestoredCluster verifies that a cluster restored from a
// backup has the tablespaces mounted, their PVCs and data directories in place,
// and that each of the given tables contains the expected number of rows.
func assertTablespacesRestoredCluster(namespace, clusterName string, expectedRows int, tables ...string) {
	GinkgoHelper()
	By("verifying that tablespaces and PVCs were created", func() {
		restored, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		AssertClusterHasMountPointsAndVolumesForTablespaces(restored, 2, testTimeouts[timeouts.Short])
		AssertClusterHasPvcsAndDataDirsForTablespaces(restored, testTimeouts[timeouts.Short])
		AssertDatabaseContainsTablespaces(restored, testTimeouts[timeouts.Short])
	})
	By("verifying the correct data exists in the restored cluster", func() {
		for _, table := range tables {
			pgasserts.AssertDataExpectedCount(env, pgasserts.TableLocator{
				Namespace:    namespace,
				ClusterName:  clusterName,
				DatabaseName: postgres.AppDBName,
				TableName:    table,
			}, expectedRows)
		}
	})
}

// assertTablespaceOwner verifies that the tablespace exists on the primary of
// the cluster and is owned by the given role.
func assertTablespaceOwner(cluster *apiv1.Cluster, tablespace, owner string) {
	GinkgoHelper()
	primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, cluster.Namespace, cluster.Name)
	Expect(err).ToNot(HaveOccurred())
	Eventually(func(g Gomega) {
		out, stdErr, err := exec.QueryInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{Namespace: cluster.Namespace, PodName: primary.Name},
			postgres.AppDBName,
			fmt.Sprintf("SELECT pg_catalog.pg_get_userbyid(spcowner) FROM pg_catalog.pg_tablespace "+
				"WHERE spcname = '%s'", tablespace),
		)
		g.Expect(err).ToNot(HaveOccurred(), "stderr: "+stdErr)
		g.Expect(strings.TrimSpace(out)).To(Equal(owner), "owner of tablespace %s", tablespace)
	}, testTimeouts[timeouts.Short]).Should(Succeed())
}

// eventuallyHasCompletedBackups verifies that the namespace holds exactly
// numBackups backups and that all of them are completed.
func eventuallyHasCompletedBackups(namespace string, numBackups int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		backupList, err := backups.List(env.Ctx, env.Client, namespace)
		g.Expect(err).ShouldNot(HaveOccurred())
		g.Expect(backupList.Items).To(HaveLen(numBackups))

		completedBackups := 0
		for _, backup := range backupList.Items {
			if backup.Status.Phase == apiv1.BackupPhaseCompleted {
				completedBackups++
			}
		}
		g.Expect(completedBackups).To(Equal(numBackups))
	}, 120).Should(Succeed())
}

// latestBaseBackupContainsExpectedTars verifies that the object store holds
// numBackups base backups of the cluster, and that the latest one has
// expectedTars tar files.
func latestBaseBackupContainsExpectedTars(clusterName string, numBackups, expectedTars int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		// we list the backup.info files to get the listing of base backups
		// directories in the object store
		backupInfoFiles := filepath.Join("*", clusterName, "base", "*", "*.info")
		ls, err := objectstore.ListFiles(objectStoreEnv, backupInfoFiles)
		g.Expect(err).ShouldNot(HaveOccurred())
		frags := strings.Split(ls, "\n")
		slices.Sort(frags)
		report := fmt.Sprintf("directories:\n%s\n", strings.Join(frags, "\n"))
		g.Expect(frags).To(HaveLen(numBackups), report)
		latestBaseBackup := filepath.Dir(frags[numBackups-1])
		tarsInLastBackup := filepath.Join(latestBaseBackup, "*.tar")
		listing, err := objectstore.ListFiles(objectStoreEnv, tarsInLastBackup)
		g.Expect(err).ShouldNot(HaveOccurred())
		report += fmt.Sprintf("tar listing:\n%s\n", listing)
		numTars, err := objectstore.CountFiles(objectStoreEnv, tarsInLastBackup)
		g.Expect(err).ShouldNot(HaveOccurred())
		g.Expect(numTars).To(Equal(expectedTars), report)
	}, 120).Should(Succeed())
}
