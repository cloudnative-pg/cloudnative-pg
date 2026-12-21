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
	"strconv"
	"strings"
	"time"

	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	backupasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/backup"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	objectstoreasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/objectstore"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Volume-snapshot scenarios: the data base backup is taken with the
// volumeSnapshot method, while WAL archiving (and the WAL source used during
// recovery) goes through plugin-barman-cloud. The in-core variants are
// left in place.
var _ = Describe("plugin-barman-cloud volume snapshots",
	Label(tests.LabelPluginBarmanCloud, tests.LabelSnapshot, tests.LabelBackupRestore), func() {
		const level = tests.High

		BeforeEach(func() {
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}
		})

		// getSnapshots lists the VolumeSnapshots produced by a given backup of a
		// cluster, so their names can be fed to the recovery manifests.
		getSnapshots := func(
			backupName string,
			clusterName string,
			namespace string,
		) (volumesnapshotv1.VolumeSnapshotList, error) {
			var snapshotList volumesnapshotv1.VolumeSnapshotList
			err := env.Client.List(env.Ctx, &snapshotList, k8client.InNamespace(namespace),
				k8client.MatchingLabels{
					utils.ClusterLabelName:    clusterName,
					utils.BackupNameLabelName: backupName,
				})
			if err != nil {
				return snapshotList, err
			}

			return snapshotList, nil
		}

		// takeVolumeSnapshotBackup creates a volumeSnapshot-method backup of the
		// cluster on the given target and waits for it to complete with the given
		// number of snapshot elements (PGDATA and, unless skipped, WAL). WAL archiving
		// is provided by plugin-barman-cloud. A cold snapshot needs a checkpoint to
		// reach a consistent stop point; an online (hot) one is expected to produce a
		// backup label file.
		takeVolumeSnapshotBackup := func(
			namespace, clusterName, backupName string,
			target apiv1.BackupTarget,
			triggerCheckpoint, requireBackupLabelFile bool,
			expectedElements int,
		) *apiv1.Backup {
			GinkgoHelper()
			backup, err := backups.Create(env.Ctx, env.Client, apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: backupName},
				Spec: apiv1.BackupSpec{
					Target:  target,
					Method:  apiv1.BackupMethodVolumeSnapshot,
					Cluster: apiv1.LocalObjectReference{Name: clusterName},
				},
			})
			Expect(err).ToNot(HaveOccurred())

			if triggerCheckpoint {
				objectstoreasserts.CheckPointAndSwitchWalOnPrimary(env, namespace, clusterName)
			}

			Eventually(func(g Gomega) {
				g.Expect(env.Client.Get(env.Ctx, types.NamespacedName{
					Namespace: namespace,
					Name:      backupName,
				}, backup)).To(Succeed())
				g.Expect(backup.Status.Phase).To(
					BeEquivalentTo(apiv1.BackupPhaseCompleted),
					"Backup should be completed correctly, error message is '%s'",
					backup.Status.Error)
				g.Expect(backup.Status.BackupSnapshotStatus.Elements).To(HaveLen(expectedElements))
				if requireBackupLabelFile {
					g.Expect(backup.Status.BackupLabelFile).ToNot(BeEmpty())
				}
			}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())

			return backup
		}

		// captureSnapshotNames lists the snapshots a backup produced and exports
		// their names as the given env vars, so the recovery manifests can reference
		// them through template substitution.
		captureSnapshotNames := func(backup *apiv1.Backup, clusterName, namespace, dataEnv, walEnv string) {
			GinkgoHelper()
			snapshotList, err := getSnapshots(backup.Name, clusterName, namespace)
			Expect(err).ToNot(HaveOccurred())
			Expect(snapshotList.Items).To(HaveLen(len(backup.Status.BackupSnapshotStatus.Elements)))

			Expect(storage.SetSnapshotTemplateVariables(&snapshotList, backup, storage.SnapshotTemplateVariables{
				DataSnapshot: dataEnv,
				WalSnapshot:  walEnv,
			})).To(Succeed())
		}

		// insertDataAndArchiveWAL writes rows into tableName (optionally creating it
		// with rows 1,2 first) and forces the closing WAL to be archived through the
		// plugin, so a later recovery can reach a consistent point.
		insertDataAndArchiveWAL := func(namespace, clusterName, tableName string, createTable bool, extraRows ...int) {
			GinkgoHelper()
			if createTable {
				pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterName,
					DatabaseName: postgres.AppDBName,
					TableName:    tableName,
				})
			}

			if len(extraRows) > 0 {
				forward, conn, err := postgres.ForwardPSQLConnection(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					namespace, clusterName, postgres.AppDBName, apiv1.ApplicationUserSecretSuffix,
				)
				defer func() {
					_ = conn.Close()
					forward.Close()
				}()
				Expect(err).ToNot(HaveOccurred())
				for _, row := range extraRows {
					pgasserts.InsertRecordIntoTable(tableName, row, conn)
				}
			}

			objectstoreasserts.AssertArchiveWalOnObjectStore(
				env, testTimeouts, objectStoreEnv, namespace, clusterName, clusterName)
		}

		Context("PITR from a cold volume snapshot", Ordered, func() {
			const (
				namespacePrefix = "plugin-snapshot-recovery"
				filesDir        = fixturesDir + "/volume_snapshot"

				clusterManifest = filesDir + "/cluster-pvc-snapshot-plugin.yaml.template"
				restoreManifest = filesDir + "/cluster-pvc-snapshot-restore-plugin.yaml.template"
				// same recovery, with the recovery target time in RFC3339 format
				restoreRFC3339Manifest = filesDir + "/cluster-pvc-snapshot-restore-rfc3339-pitr-plugin.yaml.template"

				snapshotDataEnv              = "SNAPSHOT_PLUGIN_PITR_PGDATA"
				snapshotWalEnv               = "SNAPSHOT_PLUGIN_PITR_PGWAL"
				recoveryTargetTimeEnv        = "SNAPSHOT_PLUGIN_PITR"
				recoveryTargetTimeRFC3339Env = "SNAPSHOT_PLUGIN_PITR_RFC3339"

				tableName = "test"
			)

			var namespace, clusterName string

			BeforeAll(func() {
				var err error
				namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())

				clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
				Expect(err).ToNot(HaveOccurred())

				setupPluginObjectStore(namespace, clusterName)
			})

			It("correctly executes PITR with a cold snapshot", func() {
				DeferCleanup(func() {
					for _, templateVar := range []string{
						snapshotDataEnv,
						snapshotWalEnv,
						recoveryTargetTimeEnv,
						recoveryTargetTimeRFC3339Env,
					} {
						config.UnsetTemplateVariable(templateVar)
					}
				})

				By("creating the cluster to snapshot, archiving through the plugin", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
				})

				By("verifying WAL archiving through the plugin is working", func() {
					// The cold snapshot relies on the archived WALs to reach the
					// recovery target, so fail early if the plugin cannot archive.
					backupasserts.AssertArchiveConditionMet(env, namespace, clusterName, 120)
				})

				var backup *apiv1.Backup
				By("creating a snapshot and waiting until it's completed", func() {
					// 1 snapshot: PGDATA only, the online backup skips the WAL volume.
					backup = takeVolumeSnapshotBackup(namespace, clusterName,
						fmt.Sprintf("%s-example", clusterName), apiv1.BackupTargetStandby, true, false, 1)
				})

				By("fetching the volume snapshots", func() {
					captureSnapshotNames(backup, clusterName, namespace, snapshotDataEnv, snapshotWalEnv)
				})

				By("inserting test data and creating WALs on the cluster to be snapshotted", func() {
					// Create a "test" table with values 1,2
					tableLocator := pgasserts.TableLocator{
						Namespace:    namespace,
						ClusterName:  clusterName,
						DatabaseName: postgres.AppDBName,
						TableName:    tableName,
					}
					pgasserts.AssertCreateTestData(env, tableLocator)

					// Because GetCurrentTimestamp() rounds down to the second and is executed
					// right after the creation of the test data, we wait for 1s to avoid not
					// including the newly created data within the recovery_target_time
					time.Sleep(1 * time.Second)
					// Get the recovery_target_time and pass it to the template engine
					recoveryTargetTime, err := postgres.GetCurrentTimestamp(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						namespace, clusterName,
					)
					Expect(err).ToNot(HaveOccurred())
					config.SetTemplateVariable(recoveryTargetTimeEnv, recoveryTargetTime)
					config.SetTemplateVariable(recoveryTargetTimeRFC3339Env, time.Now().Format(time.RFC3339))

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
					// Insert 2 more rows which we expect not to be present at the end of the recovery
					pgasserts.InsertRecordIntoTable(tableName, 3, conn)
					pgasserts.InsertRecordIntoTable(tableName, 4, conn)

					// Close and archive the current WAL file
					objectstoreasserts.AssertArchiveWalOnObjectStore(
						env,
						testTimeouts,
						objectStoreEnv,
						namespace,
						clusterName,
						clusterName,
					)
				})

				assertRecoveryIsAtExpectedPointInTime := func(restoreFile string) {
					clusterToRestoreName, err := yaml.GetResourceNameFromYAML(env.Scheme, restoreFile)
					Expect(err).ToNot(HaveOccurred())

					By("creating the cluster to be restored through snapshot and PITR", func() {
						clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterToRestoreName, restoreFile)
						clusterasserts.AssertClusterIsReady(
							env,
							namespace,
							clusterToRestoreName,
							testTimeouts[timeouts.ClusterIsReadySlow],
						)
					})

					By("verifying the correct data exists in the restored cluster", func() {
						tableLocator := pgasserts.TableLocator{
							Namespace:    namespace,
							ClusterName:  clusterToRestoreName,
							DatabaseName: postgres.AppDBName,
							TableName:    tableName,
						}
						pgasserts.AssertDataExpectedCount(env, tableLocator, 2)
					})
				}

				By("with recovery time as Postgres timestamp")
				assertRecoveryIsAtExpectedPointInTime(restoreManifest)

				By("with recovery time in RFC3339 format")
				assertRecoveryIsAtExpectedPointInTime(restoreRFC3339Manifest)
			})
		})

		Context("online hot volume snapshot and scale-up", Ordered, func() {
			const (
				namespacePrefix = "plugin-snapshot-hot"
				filesDir        = fixturesDir + "/volume_snapshot"

				clusterManifest = filesDir + "/cluster-pvc-hot-snapshot-plugin.yaml.template"
				restoreManifest = filesDir + "/cluster-pvc-hot-restore-plugin.yaml.template"

				snapshotDataEnv = "SNAPSHOT_PLUGIN_HOT_PGDATA"
				snapshotWalEnv  = "SNAPSHOT_PLUGIN_HOT_PGWAL"

				tableName = "online_test"
			)

			var namespace, clusterName string
			var backupTaken *apiv1.Backup

			// expectEmptyWalPVCs checks that the WAL PVCs of the given instances
			// were created empty, while their PGDATA PVCs come from a snapshot
			expectEmptyWalPVCs := func(clusterName string, role string, expectedInstances int) {
				GinkgoHelper()
				pvcList, err := storage.GetPVCList(env.Ctx, env.Client, namespace)
				Expect(err).ToNot(HaveOccurred())
				var pgData, pgWal int
				for _, pvc := range pvcList.Items {
					if pvc.Labels[utils.ClusterLabelName] != clusterName ||
						pvc.Labels[utils.ClusterInstanceRoleLabelName] != role {
						continue
					}
					switch utils.PVCRole(pvc.Labels[utils.PvcRoleLabelName]) {
					case utils.PVCRolePgData:
						Expect(pvc.Spec.DataSource).ToNot(BeNil(), "PVC %s", pvc.Name)
						Expect(pvc.Spec.DataSource.Kind).To(Equal(apiv1.VolumeSnapshotKind))
						Expect(pvc.Spec.DataSourceRef).ToNot(BeNil(), "PVC %s", pvc.Name)
						Expect(pvc.Spec.DataSourceRef.Kind).To(Equal(apiv1.VolumeSnapshotKind))
						pgData++
					case utils.PVCRolePgWal:
						Expect(pvc.Spec.DataSource).To(BeNil(), "PVC %s", pvc.Name)
						pgWal++
					}
				}
				Expect(pgData).To(Equal(expectedInstances))
				Expect(pgWal).To(Equal(expectedInstances))
			}

			BeforeAll(func() {
				var err error
				namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())

				clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
				Expect(err).ToNot(HaveOccurred())

				setupPluginObjectStore(namespace, clusterName)

				By("creating the cluster to snapshot, archiving through the plugin", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
				})

				By("verifying WAL archiving through the plugin is working", func() {
					// This source cluster is single-instance and idle here: no replica
					// bootstrap or workload forces a WAL switch, so archive_command would
					// only fire once archive_timeout (5m) elapses, making a wait on the
					// ContinuousArchiving condition flaky. Force a switch and verify the
					// WAL reaches the object store, so we fail fast and deterministically
					// if the plugin cannot archive before the online backup (which waits
					// for the WAL archiver) runs.
					objectstoreasserts.AssertArchiveWalOnObjectStore(
						env, testTimeouts, objectStoreEnv, namespace, clusterName, clusterName)
				})
			})

			It("should execute a backup with online set to true", func() {
				DeferCleanup(func() {
					config.UnsetTemplateVariable(snapshotDataEnv)
					config.UnsetTemplateVariable(snapshotWalEnv)
				})

				By("inserting test data and creating WALs on the cluster to be snapshotted", func() {
					// Create the table with rows 1,2 then add 3,4; the hot backup is
					// expected to capture them all.
					insertDataAndArchiveWAL(namespace, clusterName, tableName, true, 3, 4)
				})

				By("creating a snapshot of the PGDATA storage only", func() {
					backupTaken = takeVolumeSnapshotBackup(namespace, clusterName,
						fmt.Sprintf("%s-online", clusterName), apiv1.BackupTargetPrimary, false, true, 1)
					Expect(backupTaken.Status.BackupSnapshotStatus.Elements[0].Type).
						To(BeEquivalentTo(utils.PVCRolePgData))
					Expect(backupTaken.Status.BackupSnapshotStatus.Elements).To(HaveLen(1))
				})

				By("fetching the volume snapshots", func() {
					captureSnapshotNames(backupTaken, clusterName, namespace, snapshotDataEnv, snapshotWalEnv)
					snapshotList, err := getSnapshots(backupTaken.Name, clusterName, namespace)
					Expect(err).ToNot(HaveOccurred())
					Expect(snapshotList.Items).To(HaveLen(1))
					Expect(snapshotList.Items[0].Annotations).To(
						HaveKeyWithValue(utils.IsOnlineBackupLabelName, "true"))
				})

				clusterToRestoreName, err := yaml.GetResourceNameFromYAML(env.Scheme, restoreManifest)
				Expect(err).ToNot(HaveOccurred())

				By("creating the cluster to be restored, fetching the WALs from the archive", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterToRestoreName, restoreManifest)
					clusterasserts.AssertClusterIsReady(
						env, namespace, clusterToRestoreName, testTimeouts[timeouts.ClusterIsReadySlow],
					)
				})

				By("checking the restored cluster has an empty WAL PVC", func() {
					expectEmptyWalPVCs(clusterToRestoreName, specs.ClusterRoleLabelPrimary, 1)
				})

				By("verifying the correct data exists in the restored cluster", func() {
					tableLocator := pgasserts.TableLocator{
						Namespace:    namespace,
						ClusterName:  clusterToRestoreName,
						DatabaseName: postgres.AppDBName,
						TableName:    tableName,
					}
					pgasserts.AssertDataExpectedCount(env, tableLocator, 4)
				})
			})

			It("should scale up the cluster with volume snapshot", func() {
				// insert some data after the snapshot is taken, we want to verify the data exists in
				// the new pod when cluster scaled up
				By("inserting more test data and creating WALs on the cluster snapshotted", func() {
					insertDataAndArchiveWAL(namespace, clusterName, tableName, false, 5, 6)
				})

				// reuse the snapshot taken from the clusterToSnapshot cluster
				By("fetching the volume snapshots", func() {
					captureSnapshotNames(backupTaken, clusterName, namespace, snapshotDataEnv, snapshotWalEnv)
				})

				By("scale up the cluster", func() {
					err := clusterutils.ScaleSize(env.Ctx, env.Client, namespace, clusterName, 3)
					Expect(err).ToNot(HaveOccurred())
				})

				By("checking the cluster is working", func() {
					// Setting up a cluster with three pods is slow, usually 200-600s
					clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
				})

				By("checking the new replicas have been created using the snapshot and an empty WAL PVC", func() {
					expectEmptyWalPVCs(clusterName, specs.ClusterRoleLabelReplica, 2)
				})

				// Query each replica pod directly: a cluster-wide service
				// connection always resolves to the primary, and would not
				// confirm that a specific replica has caught up.
				By("verifying the correct data exists in the new pod of the scaled cluster", func() {
					podList, err := clusterutils.GetReplicas(env.Ctx, env.Client, namespace, clusterName)
					Expect(err).ToNot(HaveOccurred())
					Expect(podList.Items).To(HaveLen(2))
					query := fmt.Sprintf("SELECT count(*) FROM %s", tableName)
					for _, pod := range podList.Items {
						Eventually(func() (string, error) {
							stdOut, _, err := exec.QueryInInstancePod(
								env.Ctx, env.Client, env.Interface, env.RestClientConfig,
								exec.PodLocator{Namespace: pod.Namespace, PodName: pod.Name},
								postgres.AppDBName, query)
							return strings.TrimSpace(stdOut), err
						}, RetryTimeout).Should(Equal("6"), "replica pod %s did not catch up", pod.Name)
					}
				})
			})

			// A failed volume snapshot backup must not leave the backup
			// connection to the primary (pg_backup_start) open. Nothing here depends
			// on the WAL archiver: the backup fails before reaching the object store.
			It("should clean up unused backup connections", func() {
				setSnapshotClass := func(className string) {
					GinkgoHelper()
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
					Expect(err).ToNot(HaveOccurred())
					updated := cluster.DeepCopy()
					updated.Spec.Backup.VolumeSnapshot.ClassName = className
					Expect(objects.Patch(env.Ctx, env.Client, updated, k8client.MergeFrom(cluster))).To(Succeed())
				}

				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				originalClassName := cluster.Spec.Backup.VolumeSnapshot.ClassName
				DeferCleanup(func() { setSnapshotClass(originalClassName) })

				By("setting a non-existing snapshotClass", func() {
					setSnapshotClass("wrongSnapshotClass")
				})

				backupName := fmt.Sprintf("%s-failed", clusterName)
				By("starting a new backup that will fail", func() {
					failedBackup, err := backups.Create(
						env.Ctx, env.Client,
						apiv1.Backup{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      backupName,
								Annotations: map[string]string{
									// The backup retries like any other volume snapshot
									// error, so shorten the deadline to keep the test fast
									// instead of waiting out the 10-minute default.
									utils.BackupVolumeSnapshotDeadlineAnnotationName: "1",
								},
							},
							Spec: apiv1.BackupSpec{
								Target:  apiv1.BackupTargetPrimary,
								Method:  apiv1.BackupMethodVolumeSnapshot,
								Cluster: apiv1.LocalObjectReference{Name: clusterName},
							},
						},
					)
					Expect(err).ToNot(HaveOccurred())

					key := types.NamespacedName{Namespace: namespace, Name: backupName}

					// The 1-minute deadline means the backup should still be
					// retrying, not failed, for at least the first half of that window.
					Consistently(func(g Gomega) {
						g.Expect(env.Client.Get(env.Ctx, key, failedBackup)).To(Succeed())
						g.Expect(failedBackup.Status.Phase).ToNot(BeEquivalentTo(apiv1.BackupPhaseFailed))
					}, "30s", "5s").Should(Succeed())

					// Allow extra margin over RetryTimeout for the reconcile polling interval.
					Eventually(func(g Gomega) {
						g.Expect(env.Client.Get(env.Ctx, key, failedBackup)).To(Succeed())
						g.Expect(failedBackup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseFailed))
						g.Expect(failedBackup.Status.Error).To(ContainSubstring("Failed to get snapshot class"))
					}, RetryTimeout+90).Should(Succeed())
				})

				By("verifying that the backup connection is cleaned up", func() {
					primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
					Expect(err).ToNot(HaveOccurred())
					query := "SELECT count(*) FROM pg_stat_activity WHERE query ILIKE '%pg_backup_start%' " +
						"AND application_name = 'cnpg-instance-manager'"

					Eventually(func() (int, error) {
						stdout, _, err := exec.QueryInInstancePod(
							env.Ctx, env.Client, env.Interface, env.RestClientConfig,
							exec.PodLocator{Namespace: primaryPod.Namespace, PodName: primaryPod.Name},
							postgres.PostgresDBName, query)
						if err != nil {
							return -1, err
						}
						return strconv.Atoi(strings.TrimSpace(stdout))
					}, RetryTimeout).Should(BeEquivalentTo(0),
						"Stale backup connection should have been dropped")
				})
			})
		})
	})
