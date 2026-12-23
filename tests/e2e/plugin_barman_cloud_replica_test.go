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
	"path"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	objectstoreasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/objectstore"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	replicationasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/replication"
	storageasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/environment"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objectstore"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Bootstrapping a replica cluster from a backup and from a volume snapshot: a
// source cluster archives through plugin-barman-cloud, then a replica cluster is
// bootstrapped from either a plugin backup (via externalClusters[].plugin) or a
// volume snapshot (fetching the WAL files through the plugin), and streams from
// the source.
var _ = Describe("plugin-barman-cloud replica cluster from a backup or a volume snapshot",
	Label(tests.LabelPluginBarmanCloud, tests.LabelReplication, tests.LabelBackupRestore), Ordered, func() {
		const (
			srcManifest             = fixturesDir + "/replica_mode_cluster/cluster-replica-src-with-plugin.yaml.template"
			replicaManifest         = fixturesDir + "/replica_mode_cluster/cluster-replica-from-plugin-backup.yaml.template"
			replicaSnapshotManifest = fixturesDir +
				"/replica_mode_cluster/cluster-replica-from-plugin-snapshot.yaml.template"
			backupManifest = fixturesDir + "/replica_mode_cluster/backup-cluster-replica-src-plugin.yaml"
			srcClusterName = "cluster-replica-src-plugin"
			srcDBName      = "appSrc"
			level          = tests.High
		)

		var namespace string

		BeforeAll(func() {
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}

			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "replica-cluster-from-plugin-backup")
			Expect(err).ToNot(HaveOccurred())

			setupPluginObjectStore(namespace, srcClusterName)

			By("creating the source cluster that archives through the plugin", func() {
				clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, srcClusterName, srcManifest)
			})
		})

		It("bootstraps a replica cluster from a plugin backup", func() {
			By("taking a backup of the source through the plugin", func() {
				backups.Execute(env.Ctx, env.Client, env.Scheme, namespace, backupManifest, false,
					testTimeouts[timeouts.BackupIsReady])
			})

			By("bootstrapping a replica cluster from the plugin backup", func() {
				replicationasserts.AssertReplicaModeCluster(env, testTimeouts, namespace,
					srcClusterName, srcDBName, replicaManifest, "replica_mode_backup")
			})
		})

		It("bootstraps a replica cluster from a volume snapshot", func() {
			const (
				snapshotDataEnv = "REPLICA_CLUSTER_PLUGIN_SNAPSHOT_NAME_PGDATA"
				testTableName   = "replica_mode_snapshot"
			)

			DeferCleanup(func() {
				config.UnsetTemplateVariable(snapshotDataEnv)
			})

			var backup *apiv1.Backup
			By("creating a snapshot and waiting until it's completed", func() {
				snapshotName := fmt.Sprintf("%v-snapshot", srcClusterName)
				var err error
				backup, err = backups.Create(
					env.Ctx,
					env.Client,
					apiv1.Backup{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      snapshotName,
						},
						Spec: apiv1.BackupSpec{
							Target:  apiv1.BackupTargetStandby,
							Method:  apiv1.BackupMethodVolumeSnapshot,
							Cluster: apiv1.LocalObjectReference{Name: srcClusterName},
						},
					},
				)
				Expect(err).ToNot(HaveOccurred())

				// A backup from a standby waits for the WAL that closes it to be
				// archived: force it before waiting for the backup to complete.
				assertArchiveWalClosingPluginBackup(namespace, srcClusterName)

				Eventually(func(g Gomega) {
					err = env.Client.Get(env.Ctx, types.NamespacedName{
						Namespace: namespace,
						Name:      snapshotName,
					}, backup)
					g.Expect(err).ToNot(HaveOccurred())
					// An online backup doesn't snapshot the WAL volume
					g.Expect(backup.Status.BackupSnapshotStatus.Elements).To(HaveLen(1))
					g.Expect(backup.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted))
				}, testTimeouts[timeouts.VolumeSnapshotIsReady]).Should(Succeed())
			})

			By("fetching the volume snapshots", func() {
				storageasserts.AssertSnapshotTemplateVariables(env, namespace, srcClusterName, backup,
					storage.SnapshotTemplateVariables{DataSnapshot: snapshotDataEnv})
			})

			By("creating a replica cluster from the snapshot", func() {
				// Note: the replica also streams from the source (connectionParameters),
				// so this spec can pass even if the WAL fetch through the plugin is broken,
				// as long as the source still holds the WAL the snapshot needs. It checks
				// that the replica bootstraps from the snapshot and replicates, not that
				// the plugin restore path was used: that is covered by the specs that
				// restore from a plugin backup.
				replicationasserts.AssertReplicaModeCluster(env, testTimeouts, namespace,
					srcClusterName, srcDBName, replicaSnapshotManifest, testTableName)
			})
		})
	})

// Archive mode set to 'always' on the designated primary: a replica cluster that
// has plugin-barman-cloud as WAL archiver runs its designated primary with
// archive_mode=always, so the WALs it receives from the source cluster are
// archived to the object store.
var _ = Describe("plugin-barman-cloud replica cluster archiving from the designated primary",
	Label(tests.LabelPluginBarmanCloud, tests.LabelReplication, tests.LabelBackupRestore), func() {
		const (
			srcManifest          = fixturesDir + "/replica_mode_cluster/cluster-replica-src.yaml.template"
			replicaManifest      = fixturesDir + "/replica_mode_cluster/cluster-replica-archive-mode-always-plugin.yaml.template"
			srcClusterName       = "cluster-replica-src"
			replicaClusterName   = "cluster-archive-mode-always-plugin"
			srcDBName            = "appSrc"
			testTableName        = "replica_mode_archive"
			namespacePrefix      = "replica-mode-archive-plugin"
			level                = tests.Medium
			archiveModeAlways    = "always"
			archiveModeQueryWait = 30
		)

		BeforeEach(func() {
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}
		})

		It("verifies the replica cluster archives WALs from the designated primary through the plugin", func() {
			namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())

			setupPluginObjectStore(namespace, replicaClusterName)

			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, srcClusterName, srcManifest)

			replicationasserts.AssertReplicaModeCluster(env, testTimeouts, namespace,
				srcClusterName, srcDBName, replicaManifest, testTableName)

			primaryReplicaCluster, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, replicaClusterName)
			Expect(err).ToNot(HaveOccurred())

			By("verifying archive_mode is 'always' on the designated primary", func() {
				Eventually(func() (string, error) {
					stdOut, _, err := exec.QueryInInstancePod(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						exec.PodLocator{
							Namespace: primaryReplicaCluster.Namespace,
							PodName:   primaryReplicaCluster.Name,
						},
						srcDBName,
						"show archive_mode;")
					return strings.Trim(stdOut, "\n"), err
				}, archiveModeQueryWait).Should(BeEquivalentTo(archiveModeAlways))
			})

			By("verifying the WALs are archived from the designated primary", func() {
				// Only the replica cluster archives to the object store, so the
				// files are stored under the replica cluster's name.
				objectstoreasserts.AssertArchiveWalOnObjectStore(
					env, testTimeouts, objectStoreEnv, namespace, srcClusterName, replicaClusterName)
			})
		})
	})

// switchoverLoadInterval is the pause between two inserts of the load.
// Without it, the load fills the small volumes with WAL and WAL restore
// fails with "No space left on device".
const switchoverLoadInterval = 500 * time.Millisecond

// Replica switchover scenario:
// In this test we create a replica cluster from a backup and then promote it to a primary.
// We expect the original primary to be demoted to a replica and be able to follow the new primary.
var _ = Describe("plugin-barman-cloud replica cluster promotion/demotion",
	Label(tests.LabelPluginBarmanCloud, tests.LabelReplication, tests.LabelBackupRestore), Ordered, func() {
		const (
			localFixturesDir       = fixturesDir + "/replica_mode_cluster/pbc-promotion-demotion/"
			clusterAFileRestart    = localFixturesDir + "cluster-replica-switchover-restart-1.yaml.template"
			clusterBFileRestart    = localFixturesDir + "cluster-replica-switchover-restart-2.yaml.template"
			clusterAFileSwitchover = localFixturesDir + "cluster-replica-switchover-switchover-1.yaml.template"
			clusterBFileSwitchover = localFixturesDir + "cluster-replica-switchover-switchover-2.yaml.template"
			objectStoreName        = "replica-cluster-backups"
			level                  = tests.Medium
		)

		BeforeAll(func() {
			if testLevelEnv.Depth < int(level) {
				Skip("Test depth is lower than the amount requested for this test")
			}
		})

		validateReplication := func(namespace, clusterAName, clusterBName string) {
			const replicationTable = "test_replication"
			marker := fmt.Sprintf("replication-check-%d", time.Now().UnixNano())

			primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterBName)
			Expect(err).ToNot(HaveOccurred())

			_, _, err = exec.EventuallyExecQueryInInstancePod(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{Namespace: namespace, PodName: primary.Name},
				"postgres",
				fmt.Sprintf("CREATE TABLE IF NOT EXISTS %[1]s (marker text); "+
					"INSERT INTO %[1]s SELECT '%[2]s' WHERE NOT EXISTS (SELECT 1 FROM %[1]s WHERE marker = '%[2]s');",
					replicationTable, marker),
				environment.RetryTimeout,
				objects.PollingTime,
			)
			Expect(err).ToNot(HaveOccurred())
			_ = objectstoreasserts.SwitchWalAndGetLatestArchive(env, namespace, primary.Name)

			selectMarker := fmt.Sprintf("SELECT marker FROM %s WHERE marker = '%s';", replicationTable, marker)
			Eventually(func(g Gomega) {
				podListA, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterAName)
				g.Expect(err).ToNot(HaveOccurred())
				podListB, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterBName)
				g.Expect(err).ToNot(HaveOccurred())

				for _, pod := range append(podListA.Items, podListB.Items...) {
					stdOut, _, err := exec.QueryInInstancePod(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						exec.PodLocator{Namespace: namespace, PodName: pod.Name},
						"postgres",
						selectMarker,
					)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(strings.TrimSpace(stdOut)).To(Equal(marker))
				}
			}, testTimeouts[timeouts.ClusterIsReadyQuick]).Should(Succeed())
		}

		waitForExpectedTimeline := func(namespace, clusterName string, expectedTimeline int) {
			Eventually(func(g Gomega) {
				primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				stdout, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{Namespace: namespace, PodName: primary.Name},
					"postgres",
					"SELECT timeline_id FROM pg_catalog.pg_control_checkpoint()",
				)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(strings.TrimSpace(stdout)).To(Equal(fmt.Sprintf("%d", expectedTimeline)))
				// Check the Cluster's status is aligned
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(cluster.Status.TimelineID).To(Equal(expectedTimeline))
			}, testTimeouts[timeouts.ClusterIsReadyQuick]).Should(Succeed())
		}

		DescribeTable(
			"should demote and promote the clusters correctly",
			func(clusterAFile string, clusterBFile string, expectedTimeline int) {
				const namespacePrefix = "replica-cluster-switchover"
				namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
				Expect(err).ToNot(HaveOccurred())

				clusterAName, err := yaml.GetResourceNameFromYAML(env.Scheme, clusterAFile)
				Expect(err).ToNot(HaveOccurred())
				clusterBName, err := yaml.GetResourceNameFromYAML(env.Scheme, clusterBFile)
				Expect(err).ToNot(HaveOccurred())

				DeferCleanup(func() error {
					// The object store isn't wiped between runs, so leftover files from a
					// previous run of this test need cleaning up here
					if _, err := objectstore.CleanFiles(objectStoreEnv, path.Join(objectStoreName, clusterAName)); err != nil {
						return err
					}
					_, err := objectstore.CleanFiles(objectStoreEnv, path.Join(objectStoreName, clusterBName))
					return err
				})

				stopLoad := make(chan struct{})
				var loadWG sync.WaitGroup
				DeferCleanup(func() {
					close(stopLoad)
					loadWG.Wait()
				})

				setupPluginObjectStore(namespace, objectStoreName, func(objectStore *unstructured.Unstructured) {
					Expect(unstructured.SetNestedField(objectStore.Object, true,
						"spec", "configuration", "data", "immediateCheckpoint")).To(Succeed())
					Expect(unstructured.SetNestedField(objectStore.Object, int64(6),
						"spec", "configuration", "wal", "maxParallel")).To(Succeed())
				})

				By("creating the A cluster", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterAName, clusterAFile)
				})

				By("creating some load on the A cluster", func() {
					primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterAName)
					Expect(err).ToNot(HaveOccurred())
					_, _, err = exec.QueryInInstancePod(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						exec.PodLocator{Namespace: namespace, PodName: primary.Name},
						"postgres",
						"CREATE TABLE switchover_load (i int);",
					)
					Expect(err).ToNot(HaveOccurred())

					loadWG.Add(1)
					go func() {
						defer GinkgoRecover()
						defer loadWG.Done()
						for {
							_, _, _ = exec.QueryInInstancePod(
								env.Ctx, env.Client, env.Interface, env.RestClientConfig,
								exec.PodLocator{Namespace: namespace, PodName: primary.Name},
								"postgres",
								"INSERT INTO switchover_load SELECT generate_series(1, 10000)",
							)
							select {
							case <-stopLoad:
								GinkgoWriter.Println("Terminating load")
								return
							case <-time.After(switchoverLoadInterval):
							}
						}
					}()
				})

				By("backing up the A cluster", func() {
					backup, err := backups.Create(
						env.Ctx, env.Client,
						apiv1.Backup{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      clusterAName,
							},
							Spec: apiv1.BackupSpec{
								Target:  apiv1.BackupTargetPrimary,
								Method:  apiv1.BackupMethodPlugin,
								Cluster: apiv1.LocalObjectReference{Name: clusterAName},
								PluginConfiguration: &apiv1.BackupPluginConfiguration{
									Name: "barman-cloud.cloudnative-pg.io",
								},
							},
						},
					)
					Expect(err).ToNot(HaveOccurred())

					// Speed up backup finalization
					primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterAName)
					Expect(err).ToNot(HaveOccurred())
					_ = objectstoreasserts.SwitchWalAndGetLatestArchive(env, namespace, primary.Name)

					Eventually(func() (apiv1.BackupPhase, error) {
						err = env.Client.Get(env.Ctx, types.NamespacedName{
							Namespace: namespace,
							Name:      clusterAName,
						}, backup)
						return backup.Status.Phase, err
					}, testTimeouts[timeouts.BackupIsReady]).WithPolling(10 * time.Second).
						Should(BeEquivalentTo(apiv1.BackupPhaseCompleted))
				})

				By("creating the B cluster from the backup", func() {
					clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterBName, clusterBFile)
				})

				By("demoting A to a replica", func() {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterAName)
					Expect(err).ToNot(HaveOccurred())
					oldCluster := cluster.DeepCopy()
					cluster.Spec.ReplicaCluster.Primary = clusterBName
					Expect(env.Client.Patch(env.Ctx, cluster, k8client.MergeFrom(oldCluster))).To(Succeed())
					podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterAName)
					Expect(err).ToNot(HaveOccurred())
					for _, pod := range podList.Items {
						pgasserts.AssertPgRecoveryMode(env, &pod, true)
					}
				})

				var token, invalidToken string
				By("getting the demotion token", func() {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterAName)
					Expect(err).ToNot(HaveOccurred())
					token = cluster.Status.DemotionToken
				})

				By("forging an invalid token", func() {
					tokenContent, err := utils.ParsePgControldataToken(token)
					Expect(err).ToNot(HaveOccurred())
					// A REDO location behind the replica's actual position is rejected outright
					// (PhaseUnrecoverable); one ahead of it is retried instead, as "not yet caught up".
					tokenContent.LatestCheckpointREDOLocation = "0/0"
					Expect(tokenContent.IsValid()).To(Succeed())
					invalidToken, err = tokenContent.Encode()
					Expect(err).ToNot(HaveOccurred())
				})

				By("promoting B with the invalid token", func() {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterBName)
					Expect(err).ToNot(HaveOccurred())

					oldCluster := cluster.DeepCopy()
					cluster.Spec.ReplicaCluster.PromotionToken = invalidToken
					cluster.Spec.ReplicaCluster.Primary = clusterBName
					Expect(env.Client.Patch(env.Ctx, cluster, k8client.MergeFrom(oldCluster))).To(Succeed())
				})

				By("failing to promote B with the invalid token", func() {
					// The Unrecoverable phase proves the operator has evaluated and
					// rejected the token; only after that it makes sense to check
					// that the designated primary keeps running in recovery.
					Eventually(func(g Gomega) {
						cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterBName)
						g.Expect(err).ToNot(HaveOccurred())
						g.Expect(cluster.Status.Phase).To(BeEquivalentTo(apiv1.PhaseUnrecoverable))
					}, testTimeouts[timeouts.ClusterIsReadyQuick]).Should(Succeed())
					Consistently(func(g Gomega) {
						pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterBName)
						g.Expect(err).ToNot(HaveOccurred())
						stdOut, _, err := exec.QueryInInstancePod(
							env.Ctx, env.Client, env.Interface, env.RestClientConfig,
							exec.PodLocator{
								Namespace: pod.Namespace,
								PodName:   pod.Name,
							},
							postgres.PostgresDBName,
							"select pg_catalog.pg_is_in_recovery()")
						g.Expect(err).ToNot(HaveOccurred())
						g.Expect(strings.Trim(stdOut, "\n")).To(Equal("t"))
					}, 60, 10).Should(Succeed())
				})

				By("promoting B with the right token", func() {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterBName)
					Expect(err).ToNot(HaveOccurred())
					oldCluster := cluster.DeepCopy()
					cluster.Spec.ReplicaCluster.PromotionToken = token
					cluster.Spec.ReplicaCluster.Primary = clusterBName
					Expect(env.Client.Patch(env.Ctx, cluster, k8client.MergeFrom(oldCluster))).To(Succeed())
				})

				By("reaching the target timeline", func() {
					waitForExpectedTimeline(namespace, clusterBName, expectedTimeline)
				})

				By("verifying B contains the primary", func() {
					primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterBName)
					Expect(err).ToNot(HaveOccurred())
					pgasserts.AssertPgRecoveryMode(env, primary, false)
					podList, err := clusterutils.GetReplicas(env.Ctx, env.Client, namespace, clusterBName)
					Expect(err).ToNot(HaveOccurred())
					for _, pod := range podList.Items {
						pgasserts.AssertPgRecoveryMode(env, &pod, true)
					}
				})

				clusterasserts.AssertClusterIsReady(env, namespace, clusterBName, testTimeouts[timeouts.ClusterIsReady])

				By("verifying replication from new primary works everywhere", func() {
					validateReplication(namespace, clusterAName, clusterBName)
				})
			},
			// B's own promotion is one timeline switch, common to both entries. Leaving
			// replica-cluster mode then flips B's archive_mode GUC, forcing a primary restart:
			// "restart" applies it in place (timeline 2); "switchover" instead promotes a
			// different instance to apply it, costing a second switch (timeline 3).
			Entry("when primaryUpdateMethod is set to restart", clusterAFileRestart, clusterBFileRestart, 2),
			Entry("when primaryUpdateMethod is set to switchover", clusterAFileSwitchover, clusterBFileSwitchover, 3),
		)
	})
