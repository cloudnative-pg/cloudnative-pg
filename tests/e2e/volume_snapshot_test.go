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
	"encoding/json"
	"strings"
	"time"

	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	backupasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/backup"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	objectstoreasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/objectstore"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/internal/resources"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Test case for validating volume snapshots
// with different storage providers in different k8s environments
var _ = Describe("Verify Volume Snapshot",
	Label(tests.LabelBackupRestore, tests.LabelStorage, tests.LabelSnapshot), func() {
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

		var namespace string

		Context("using the kubectl cnpg plugin", Ordered, func() {
			const (
				sampleFile      = fixturesDir + "/volume_snapshot/cluster-volume-snapshot.yaml.template"
				namespacePrefix = "volume-snapshot"
				level           = tests.High
			)

			var clusterName string
			BeforeAll(func() {
				if testLevelEnv.Depth < int(level) {
					Skip("Test depth is lower than the amount requested for this test")
				}
				var err error
				clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
				Expect(err).ToNot(HaveOccurred())

				// Initializing namespace variable to be used in test case
				namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())

				// Creating a cluster with three nodes
				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)
			})

			It("can create a Volume Snapshot", func() {
				var backupObject apiv1.Backup
				By("creating a volumeSnapshot and waiting until it's completed", func() {
					Eventually(func() error {
						return backups.CreateOnDemandBackupViaKubectlPlugin(
							namespace,
							clusterName,
							"",
							apiv1.BackupTargetStandby,
							apiv1.BackupMethodVolumeSnapshot,
						)
					}).WithTimeout(time.Minute).WithPolling(5 * time.Second).Should(Succeed())

					// trigger a checkpoint as the backup may run on standby
					objectstoreasserts.CheckPointAndSwitchWalOnPrimary(env, namespace, clusterName)
					Eventually(func(g Gomega) {
						backupList, err := backups.List(env.Ctx, env.Client, namespace)
						g.Expect(err).ToNot(HaveOccurred())
						for _, backup := range backupList.Items {
							if !strings.Contains(backup.Name, clusterName) {
								continue
							}
							backupObject = backup
							g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted),
								"Backup should be completed correctly, error message is '%s'",
								backup.Status.Error)
							// 1 snapshot: PGDATA only, the online backup skips the WAL volume.
							g.Expect(backup.Status.BackupSnapshotStatus.Elements).To(HaveLen(1))
						}
					}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
				})

				By("checking that volumeSnapshots are properly labeled", func() {
					Eventually(func(g Gomega) {
						for _, snapshot := range backupObject.Status.BackupSnapshotStatus.Elements {
							volumeSnapshot, err := backups.GetVolumeSnapshot(env.Ctx, env.Client, namespace,
								snapshot.Name)
							g.Expect(err).ToNot(HaveOccurred())
							g.Expect(volumeSnapshot.Name).Should(ContainSubstring(clusterName))
							g.Expect(volumeSnapshot.Labels[utils.BackupNameLabelName]).To(BeEquivalentTo(backupObject.Name))
							g.Expect(volumeSnapshot.Labels[utils.ClusterLabelName]).To(BeEquivalentTo(clusterName))
						}
					}).Should(Succeed())
				})
			})
		})

		Context("Declarative Volume Snapshot", Ordered, Label(tests.LabelPluginBarmanCloud), func() {
			// test env constants
			const (
				namespacePrefix = "declarative-snapshot-backup"
				level           = tests.High
				filesDir        = fixturesDir + "/volume_snapshot"
				snapshotDataEnv = "SNAPSHOT_NAME_PGDATA"
				snapshotWalEnv  = "SNAPSHOT_NAME_PGWAL"
			)
			// file constants
			const (
				clusterToBackupFilePath  = filesDir + "/declarative-backup-cluster.yaml.template"
				clusterToRestoreFilePath = filesDir + "/declarative-backup-cluster-restore.yaml.template"
				clusterToRestoreNoWal    = filesDir + "/declarative-backup-cluster-restore-no-wal.yaml.template"
				backupFileFilePath       = filesDir + "/declarative-backup.yaml.template"
				backupPrimaryFilePath    = filesDir + "/declarative-backup-on-primary.yaml.template"
				backupColdFilePath       = filesDir + "/declarative-backup-cold.yaml.template"
				clusterToRestoreColdPath = filesDir + "/declarative-backup-cluster-cold-restore.yaml.template"
			)

			// database constants
			const (
				tableName = "test"
			)

			var clusterToBackupName string

			getAndVerifySnapshots := func(
				clusterToBackup *apiv1.Cluster,
				backup apiv1.Backup,
			) volumesnapshotv1.VolumeSnapshotList {
				snapshotList := volumesnapshotv1.VolumeSnapshotList{}
				By("fetching the volume snapshots", func() {
					var err error
					snapshotList, err = getSnapshots(backup.Name, clusterToBackup.Name, backup.Namespace)
					Expect(err).ToNot(HaveOccurred())
					Expect(snapshotList.Items).To(HaveLen(len(backup.Status.BackupSnapshotStatus.Elements)))
				})

				By("ensuring that the additional labels and annotations are present", func() {
					clusterObj := &apiv1.Cluster{}
					for _, item := range snapshotList.Items {
						snapshotConfig := backup.GetVolumeSnapshotConfiguration(
							*clusterToBackup.Spec.Backup.VolumeSnapshot)
						Expect(utils.IsMapSubset(item.Annotations, snapshotConfig.Annotations)).To(BeTrue())
						Expect(utils.IsMapSubset(item.Labels, snapshotConfig.Labels)).To(BeTrue())
						Expect(item.Labels[utils.BackupNameLabelName]).To(BeEquivalentTo(backup.Name))
						Expect(item.Annotations[utils.ClusterManifestAnnotationName]).ToNot(BeEmpty())
						Expect(item.Annotations[utils.ClusterManifestAnnotationName]).To(ContainSubstring(clusterToBackupName))
						Expect(item.Annotations[utils.PgControldataAnnotationName]).ToNot(BeEmpty())
						Expect(item.Annotations[utils.PgControldataAnnotationName]).To(ContainSubstring("pg_control version number:"))
						// Ensure the ClusterManifestAnnotationName is a valid Cluster Object
						err := json.Unmarshal([]byte(item.Annotations[utils.ClusterManifestAnnotationName]), clusterObj)
						Expect(err).ToNot(HaveOccurred())
					}
				})
				return snapshotList
			}

			BeforeAll(func() {
				if testLevelEnv.Depth < int(level) {
					Skip("Test depth is lower than the amount requested for this test")
				}

				var err error
				namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(func() {
					config.UnsetTemplateVariable(snapshotDataEnv)
					config.UnsetTemplateVariable(snapshotWalEnv)
				})
				clusterToBackupName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterToBackupFilePath)
				Expect(err).ToNot(HaveOccurred())

				setupPluginObjectStore(namespace, clusterToBackupName)

				By("creating the cluster on which to execute the backup", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterToBackupName, clusterToBackupFilePath)
					clusterasserts.AssertClusterIsReady(env, namespace, clusterToBackupName, testTimeouts[timeouts.ClusterIsReadySlow])
				})
			})

			It("can create a declarative online backup and restoring using it", func() {
				By("inserting test data", func() {
					tableLocator := pgasserts.TableLocator{
						Namespace:    namespace,
						ClusterName:  clusterToBackupName,
						DatabaseName: postgres.AppDBName,
						TableName:    tableName,
					}
					pgasserts.AssertCreateTestData(env, tableLocator)
				})

				backupName, err := yaml.GetResourceNameFromYAML(env.Scheme, backupFileFilePath)
				Expect(err).ToNot(HaveOccurred())

				By("executing the backup", func() {
					err := resources.CreateResourcesFromFileWithError(env, namespace, backupFileFilePath)
					Expect(err).ToNot(HaveOccurred())
				})

				var backup apiv1.Backup
				By("waiting the backup to complete", func() {
					Eventually(func(g Gomega) {
						err := env.Client.Get(env.Ctx, types.NamespacedName{Name: backupName, Namespace: namespace},
							&backup)
						g.Expect(err).ToNot(HaveOccurred())
						g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted),
							"Backup should be completed correctly, error message is '%s'",
							backup.Status.Error)
					}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
					backupasserts.AssertBackupConditionInClusterStatus(env, namespace, clusterToBackupName)
				})

				By("checking that the backup status is correctly populated", func() {
					Expect(backup.Status.BeginWal).ToNot(BeEmpty())
					Expect(backup.Status.EndWal).ToNot(BeEmpty())
					Expect(backup.Status.BeginLSN).ToNot(BeEmpty())
					Expect(backup.Status.EndLSN).ToNot(BeEmpty())
					Expect(backup.Status.StoppedAt).ToNot(BeNil())
					Expect(backup.Status.StartedAt).ToNot(BeNil())
				})

				var clusterToBackup *apiv1.Cluster

				By("fetching the created cluster", func() {
					clusterToBackup, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterToBackupName)
					Expect(err).ToNot(HaveOccurred())
				})

				snapshotList := getAndVerifySnapshots(clusterToBackup, backup)
				templateVars := storage.SnapshotTemplateVariables{
					DataSnapshot: snapshotDataEnv,
					WalSnapshot:  snapshotWalEnv,
				}
				err = storage.SetSnapshotTemplateVariables(&snapshotList, &backup, templateVars)
				Expect(err).ToNot(HaveOccurred())

				clusterToRestoreName, err := yaml.GetResourceNameFromYAML(env.Scheme, clusterToRestoreFilePath)
				Expect(err).ToNot(HaveOccurred())

				By("executing the restore", func() {
					resources.CreateResourceFromFile(env, namespace, clusterToRestoreFilePath)
					clusterasserts.AssertClusterIsReady(env, namespace,
						clusterToRestoreName,
						testTimeouts[timeouts.ClusterIsReady])
				})

				By("checking that the data is present on the restored cluster", func() {
					tableLocator := pgasserts.TableLocator{
						Namespace:   namespace,
						ClusterName: clusterToRestoreName,
						TableName:   tableName,
					}
					pgasserts.AssertDataExpectedCount(env, tableLocator, 2)
				})

				clusterToRestoreNoWalName, err := yaml.GetResourceNameFromYAML(env.Scheme, clusterToRestoreNoWal)
				Expect(err).ToNot(HaveOccurred())

				By("restoring the same backup in a cluster without a separate WAL volume", func() {
					resources.CreateResourceFromFile(env, namespace, clusterToRestoreNoWal)
					clusterasserts.AssertClusterIsReady(env, namespace,
						clusterToRestoreNoWalName,
						testTimeouts[timeouts.ClusterIsReady])
				})

				By("checking that the data is present on the cluster without a separate WAL volume", func() {
					tableLocator := pgasserts.TableLocator{
						Namespace:   namespace,
						ClusterName: clusterToRestoreNoWalName,
						TableName:   tableName,
					}
					pgasserts.AssertDataExpectedCount(env, tableLocator, 2)
				})
			})
			It("can create a declarative cold backup and restore it without a WAL archive", func() {
				const coldTableName = "test_cold"

				By("inserting test data", func() {
					pgasserts.AssertCreateTestData(env, pgasserts.TableLocator{
						Namespace:    namespace,
						ClusterName:  clusterToBackupName,
						DatabaseName: postgres.AppDBName,
						TableName:    coldTableName,
					})
				})

				backupName, err := yaml.GetResourceNameFromYAML(env.Scheme, backupColdFilePath)
				Expect(err).ToNot(HaveOccurred())

				By("executing the cold backup", func() {
					Expect(resources.CreateResourcesFromFileWithError(env, namespace, backupColdFilePath)).To(Succeed())
				})

				var backup apiv1.Backup
				By("waiting the backup to complete", func() {
					Eventually(func(g Gomega) {
						g.Expect(env.Client.Get(env.Ctx, types.NamespacedName{Name: backupName, Namespace: namespace},
							&backup)).To(Succeed())
						g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted),
							"Backup should be completed correctly, error message is '%s'",
							backup.Status.Error)
					}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
				})

				By("checking that the WAL volume was snapshotted", func() {
					// 2 snapshots: PGDATA and the WAL volume, a cold backup does not skip it.
					Expect(backup.Status.BackupSnapshotStatus.Elements).To(HaveLen(2))
					Expect(backup.Status.BackupLabelFile).To(BeEmpty())
				})

				By("restoring from both snapshots, without any recovery source", func() {
					clusterToBackup, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterToBackupName)
					Expect(err).ToNot(HaveOccurred())
					snapshotList := getAndVerifySnapshots(clusterToBackup, backup)
					Expect(storage.SetSnapshotTemplateVariables(&snapshotList, &backup,
						storage.SnapshotTemplateVariables{
							DataSnapshot: snapshotDataEnv,
							WalSnapshot:  snapshotWalEnv,
						})).To(Succeed())

					clusterToRestoreName, err := yaml.GetResourceNameFromYAML(env.Scheme, clusterToRestoreColdPath)
					Expect(err).ToNot(HaveOccurred())
					resources.CreateResourceFromFile(env, namespace, clusterToRestoreColdPath)
					clusterasserts.AssertClusterIsReady(env, namespace, clusterToRestoreName,
						testTimeouts[timeouts.ClusterIsReady])

					pgasserts.AssertDataExpectedCount(env, pgasserts.TableLocator{
						Namespace:   namespace,
						ClusterName: clusterToRestoreName,
						TableName:   coldTableName,
					}, 2)
				})
			})

			It("can take a snapshot targeting the primary", func() {
				backupName, err := yaml.GetResourceNameFromYAML(env.Scheme, backupPrimaryFilePath)
				Expect(err).ToNot(HaveOccurred())

				By("executing the backup", func() {
					err := resources.CreateResourcesFromFileWithError(env, namespace, backupPrimaryFilePath)
					Expect(err).ToNot(HaveOccurred())
				})

				var backup apiv1.Backup
				By("waiting the backup to complete", func() {
					Eventually(func(g Gomega) {
						err := env.Client.Get(env.Ctx, types.NamespacedName{Name: backupName, Namespace: namespace},
							&backup)
						g.Expect(err).ToNot(HaveOccurred())
						g.Expect(backup.Status.Phase).To(
							BeEquivalentTo(apiv1.BackupPhaseCompleted),
							"Backup should be completed correctly, error message is '%s'",
							backup.Status.Error)
					}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
					backupasserts.AssertBackupConditionInClusterStatus(env, namespace, clusterToBackupName)
				})

				By("checking that the backup status is correctly populated", func() {
					Expect(backup.Status.BeginWal).ToNot(BeEmpty())
					Expect(backup.Status.EndWal).ToNot(BeEmpty())
					Expect(backup.Status.BeginLSN).ToNot(BeEmpty())
					Expect(backup.Status.EndLSN).ToNot(BeEmpty())
					Expect(backup.Status.StoppedAt).ToNot(BeNil())
					Expect(backup.Status.StartedAt).ToNot(BeNil())
				})

				var clusterToBackup *apiv1.Cluster

				By("fetching the created cluster", func() {
					clusterToBackup, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterToBackupName)
					Expect(err).ToNot(HaveOccurred())
				})

				_ = getAndVerifySnapshots(clusterToBackup, backup)

				By("ensuring cluster resumes after snapshot", func() {
					clusterasserts.AssertClusterIsReady(
						env, namespace, clusterToBackupName, testTimeouts[timeouts.ClusterIsReadyQuick],
					)
				})
			})

			It("can take a snapshot in a single instance cluster", func() {
				By("scaling down the cluster to a single instance", func() {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterToBackupName)
					Expect(err).ToNot(HaveOccurred())

					updated := cluster.DeepCopy()
					updated.Spec.Instances = 1
					err = objects.Patch(env.Ctx, env.Client, updated, k8client.MergeFrom(cluster))
					Expect(err).ToNot(HaveOccurred())
				})

				By("ensuring there is only one pod", func() {
					Eventually(func(g Gomega) {
						pods, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterToBackupName)
						g.Expect(err).NotTo(HaveOccurred())
						g.Expect(pods.Items).To(HaveLen(1))
					}, testTimeouts[timeouts.ClusterIsReadyQuick]).Should(Succeed())
				})

				backupName := "single-instance-snap"
				By("taking a backup snapshot", func() {
					_, err := backups.Create(
						env.Ctx,
						env.Client,
						apiv1.Backup{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      backupName,
							},
							Spec: apiv1.BackupSpec{
								Target:  apiv1.BackupTargetStandby,
								Method:  apiv1.BackupMethodVolumeSnapshot,
								Cluster: apiv1.LocalObjectReference{Name: clusterToBackupName},
							},
						},
					)
					Expect(err).NotTo(HaveOccurred())
				})

				objectstoreasserts.CheckPointAndSwitchWalOnPrimary(env, namespace, clusterToBackupName)
				var backup apiv1.Backup
				By("waiting the backup to complete", func() {
					Eventually(func(g Gomega) {
						err := env.Client.Get(env.Ctx, types.NamespacedName{Name: backupName, Namespace: namespace},
							&backup)
						g.Expect(err).ToNot(HaveOccurred())
						g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted),
							"Backup should be completed correctly, error message is '%s'",
							backup.Status.Error)
					}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
					backupasserts.AssertBackupConditionInClusterStatus(env, namespace, clusterToBackupName)
				})

				By("checking that the backup status is correctly populated", func() {
					Expect(backup.Status.BeginWal).ToNot(BeEmpty())
					Expect(backup.Status.EndWal).ToNot(BeEmpty())
					Expect(backup.Status.BeginLSN).ToNot(BeEmpty())
					Expect(backup.Status.EndLSN).ToNot(BeEmpty())
					Expect(backup.Status.StoppedAt).ToNot(BeNil())
					Expect(backup.Status.StartedAt).ToNot(BeNil())
				})

				var clusterToBackup *apiv1.Cluster
				By("fetching the created cluster", func() {
					var err error
					clusterToBackup, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterToBackupName)
					Expect(err).ToNot(HaveOccurred())
				})

				_ = getAndVerifySnapshots(clusterToBackup, backup)

				By("ensuring cluster resumes after snapshot", func() {
					clusterasserts.AssertClusterIsReady(
						env, namespace, clusterToBackupName, testTimeouts[timeouts.ClusterIsReadyQuick],
					)
				})
			})
		})
	})
