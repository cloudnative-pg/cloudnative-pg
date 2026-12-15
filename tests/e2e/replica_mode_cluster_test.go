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
	"strings"
	"time"

	"github.com/thoas/go-funk"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/replicaclusterswitch/conditions"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	replicationasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/replication"
	secretsasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/secrets"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/secrets"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Replica Mode", Label(tests.LabelReplication), func() {
	const (
		replicaModeClusterDir = "/replica_mode_cluster/"
		srcClusterName        = "cluster-replica-src"
		srcClusterSample      = fixturesDir + replicaModeClusterDir + srcClusterName + ".yaml.template"
		level                 = tests.Medium
	)

	// those values are present in the cluster manifests
	const (
		// sourceDBName is the name of the database in the source cluster
		sourceDBName = "appSrc"
		// Application database configuration is skipped for replica clusters,
		// so we expect these to not be present
		replicaDBName = "appTgt"
		replicaUser   = "userTgt"
	)

	var err error
	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	Context("can bootstrap a replica cluster using TLS auth", func() {
		It("should work", func() {
			const (
				replicaClusterSampleTLS = fixturesDir + replicaModeClusterDir + "cluster-replica-tls.yaml.template"
				replicaNamespacePrefix  = "replica-mode-tls-auth"
				testTableName           = "replica_mode_tls_auth"
			)

			replicaNamespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, replicaNamespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, replicaNamespace, srcClusterName, srcClusterSample)

			replicationasserts.AssertReplicaModeCluster(env, testTimeouts,
				replicaNamespace,
				srcClusterName,
				sourceDBName,
				replicaClusterSampleTLS,
				testTableName)

			replicaName, err := yaml.GetResourceNameFromYAML(env.Scheme, replicaClusterSampleTLS)
			Expect(err).ToNot(HaveOccurred())

			assertReplicaClusterTopology(replicaNamespace, replicaName)

			clusterasserts.AssertSwitchoverOnReplica(env, testTimeouts, replicaNamespace, replicaName)

			assertReplicaClusterTopology(replicaNamespace, replicaName)

			By("increasing max_connections to 120 on the replica cluster", func() {
				err := retry.OnError(retry.DefaultBackoff, objects.IsRetryableConflictOrTransientError, func() error {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, replicaNamespace, replicaName)
					if err != nil {
						return err
					}
					if cluster.Spec.PostgresConfiguration.Parameters == nil {
						cluster.Spec.PostgresConfiguration.Parameters = map[string]string{}
					}
					cluster.Spec.PostgresConfiguration.Parameters["max_connections"] = "120"
					return env.Client.Update(env.Ctx, cluster)
				})
				Expect(err).ToNot(HaveOccurred())
			})

			By("waiting for the replica cluster to apply the increased max_connections", func() {
				clusterasserts.AssertClusterEventuallyReachesPhase(env, replicaNamespace, replicaName,
					[]string{
						apiv1.PhaseApplyingConfiguration, apiv1.PhaseUpgrade,
						apiv1.PhaseWaitingForInstancesToBeActive,
					}, 30)

				clusterasserts.AssertClusterIsReady(env, replicaNamespace, replicaName,
					testTimeouts[timeouts.ClusterIsReadyQuick])
			})

			By("verifying max_connections is 120 on all pods", func() {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, replicaNamespace, replicaName)
				Expect(err).ToNot(HaveOccurred())
				for idx := range podList.Items {
					pod := &podList.Items[idx]
					Eventually(pgasserts.QueryMatchExpectationPredicate(env,
						pod, postgres.PostgresDBName, "SHOW max_connections", "120"),

						30).Should(Succeed())
				}
			})

			By("decreasing max_connections to 110 on the replica cluster", func() {
				err := retry.OnError(retry.DefaultBackoff, objects.IsRetryableConflictOrTransientError, func() error {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, replicaNamespace, replicaName)
					if err != nil {
						return err
					}
					cluster.Spec.PostgresConfiguration.Parameters["max_connections"] = "110"
					return env.Client.Update(env.Ctx, cluster)
				})
				Expect(err).ToNot(HaveOccurred())
			})

			By("waiting for the replica cluster to apply the decreased max_connections", func() {
				clusterasserts.AssertClusterEventuallyReachesPhase(env, replicaNamespace, replicaName,
					[]string{
						apiv1.PhaseApplyingConfiguration, apiv1.PhaseUpgrade,
						apiv1.PhaseWaitingForInstancesToBeActive,
					}, 30)

				clusterasserts.AssertClusterIsReady(env, replicaNamespace, replicaName,
					testTimeouts[timeouts.ClusterIsReadyQuick])
			})

			By("verifying max_connections is 110 on all pods", func() {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, replicaNamespace, replicaName)
				Expect(err).ToNot(HaveOccurred())
				for idx := range podList.Items {
					pod := &podList.Items[idx]
					Eventually(pgasserts.QueryMatchExpectationPredicate(env,
						pod, postgres.PostgresDBName, "SHOW max_connections", "110"),

						30).Should(Succeed())
				}
			})
		})
	})

	Context("can bootstrap a replica cluster using basic auth", func() {
		var namespace string

		It("can be detached from the source cluster", func() {
			const (
				replicaClusterSampleBasicAuth = fixturesDir + replicaModeClusterDir + "cluster-replica-basicauth.yaml.template"
				replicaNamespacePrefix        = "replica-mode-basic-auth"
				testTableName                 = "replica_mode_basic_auth"
			)

			replicaClusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, replicaClusterSampleBasicAuth)
			Expect(err).ToNot(HaveOccurred())
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, replicaNamespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, srcClusterName, srcClusterSample)

			replicationasserts.AssertReplicaModeCluster(env, testTimeouts,
				namespace,
				srcClusterName,
				sourceDBName,
				replicaClusterSampleBasicAuth,
				testTableName)

			replicationasserts.AssertDetachReplicaModeCluster(
				env, testTimeouts,
				namespace,
				srcClusterName,
				sourceDBName,
				replicaClusterName,
				replicaDBName,
				replicaUser,
				"replica_mode_basic_auth_detach")
		})

		It("should be able to switch to replica cluster and sync data", func(ctx SpecContext) {
			const (
				clusterOneName = "cluster-one"
				clusterTwoName = "cluster-two"
				clusterOneFile = fixturesDir + replicaModeClusterDir +
					"cluster-demotion-one.yaml.template"
				clusterTwoFile = fixturesDir + replicaModeClusterDir +
					"cluster-demotion-two.yaml.template"
				testTableName = "replica_promotion_demotion"
			)
			var clusterOnePrimary, clusterTwoPrimary *corev1.Pod

			getReplicaClusterSwitchCondition := func(conds []metav1.Condition) *metav1.Condition {
				for _, condition := range conds {
					if condition.Type == conditions.ReplicaClusterSwitch {
						return &condition
					}
				}
				return nil
			}

			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "replica-promotion-demotion")
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterOneName, clusterOneFile)

			replicationasserts.AssertReplicaModeCluster(env, testTimeouts,
				namespace,
				clusterOneName,
				sourceDBName,
				clusterTwoFile,
				testTableName)

			// turn the src cluster into a replica
			By("setting replica mode on the src cluster", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterOneName)
				Expect(err).ToNot(HaveOccurred())
				updateTime := time.Now().Truncate(time.Second)
				cluster.Spec.ReplicaCluster.Enabled = ptr.To(true)
				err = objects.Update(ctx, env.Client, cluster)
				Expect(err).ToNot(HaveOccurred())
				Eventually(func(g Gomega) {
					cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterOneName)
					g.Expect(err).ToNot(HaveOccurred())
					condition := getReplicaClusterSwitchCondition(cluster.Status.Conditions)
					g.Expect(condition).ToNot(BeNil())
					g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
					g.Expect(condition.LastTransitionTime.Time).To(BeTemporally(">=", updateTime))
				}).WithTimeout(30 * time.Second).Should(Succeed())
				clusterasserts.AssertClusterIsReady(env, namespace, clusterOneName, testTimeouts[timeouts.ClusterIsReady])
			})

			By("checking that src cluster is now a replica cluster", func() {
				Eventually(func() error {
					clusterOnePrimary, err = clusterutils.GetPrimary(env.Ctx, env.Client, namespace,
						clusterOneName)
					return err
				}, 30, 3).Should(Succeed())
				pgasserts.AssertPgRecoveryMode(env, clusterOnePrimary, true)
			})

			// turn the dst cluster into a primary
			By("disabling the replica mode on the dst cluster", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterTwoName)
				Expect(err).ToNot(HaveOccurred())
				cluster.Spec.ReplicaCluster.Enabled = ptr.To(false)
				err = objects.Update(ctx, env.Client, cluster)
				Expect(err).ToNot(HaveOccurred())
				clusterasserts.AssertClusterIsReady(env, namespace, clusterTwoName, testTimeouts[timeouts.ClusterIsReady])
			})

			By("checking that dst cluster has been promoted", func() {
				Eventually(func() error {
					clusterTwoPrimary, err = clusterutils.GetPrimary(env.Ctx, env.Client, namespace,
						clusterTwoName)
					return err
				}, 30, 3).Should(Succeed())
				pgasserts.AssertPgRecoveryMode(env, clusterTwoPrimary, false)
			})

			By("creating a new data in the new source cluster", func() {
				tableLocator := pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterTwoName,
					DatabaseName: sourceDBName,
					TableName:    "new_test_table",
				}
				Eventually(func() error {
					_, err := postgres.RunExecOverForward(
						ctx,
						env.Client,
						env.Interface,
						env.RestClientConfig,
						namespace, clusterTwoName, sourceDBName,
						apiv1.ApplicationUserSecretSuffix,
						"SELECT 1;",
					)
					return err
				}, testTimeouts[timeouts.Short]).Should(Succeed())
				pgasserts.AssertCreateTestData(env, tableLocator)
			})

			// The dst Cluster gets promoted to primary, hence the new appUser password will
			// be updated to reflect its "-app" secret.
			// We need to copy the password changes over to the src Cluster, which is now a Replica
			// Cluster, in order to connect using the "-app" secret.
			By("updating the appUser secret of the src cluster", func() {
				_, appSecretPassword, err := secrets.GetCredentials(
					env.Ctx, env.Client,
					clusterTwoName, namespace,
					apiv1.ApplicationUserSecretSuffix)
				Expect(err).ToNot(HaveOccurred())
				secretsasserts.AssertUpdateSecret(
					env,
					namespace,
					clusterOneName,
					clusterOneName+apiv1.ApplicationUserSecretSuffix,
					"password",
					appSecretPassword,
					30,
				)
			})

			By("checking that the data is present in the old src cluster", func() {
				tableLocator := pgasserts.TableLocator{
					Namespace:    namespace,
					ClusterName:  clusterOneName,
					DatabaseName: sourceDBName,
					TableName:    "new_test_table",
				}
				pgasserts.AssertDataExpectedCount(env, tableLocator, 2)
			})
		})
	})
})

// assertReplicaClusterTopology asserts that the replica cluster topology is correct
// it verifies that the designated primary is streaming from the source
// and that the replicas are only streaming from the designated primary
func assertReplicaClusterTopology(namespace, clusterName string) {
	var (
		timeout        = 120
		commandTimeout = time.Second * 10

		sourceHost, primary string
		standbys            []string
	)

	cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
	Expect(err).ToNot(HaveOccurred())
	Expect(cluster.Status.ReadyInstances).To(BeEquivalentTo(cluster.Spec.Instances))

	Expect(cluster.Spec.ExternalClusters).Should(HaveLen(1))
	sourceHost = cluster.Spec.ExternalClusters[0].ConnectionParameters["host"]
	Expect(sourceHost).ToNot(BeEmpty())

	primary = cluster.Status.CurrentPrimary
	standbys = funk.FilterString(cluster.Status.InstanceNames, func(name string) bool { return name != primary })

	getStreamingInfo := func(podName string) ([]string, error) {
		stdout, _, err := exec.CommandInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{
				Namespace: namespace,
				PodName:   podName,
			},
			&commandTimeout,
			"psql", "-U", "postgres", "-tAc",
			"select string_agg(application_name, ',') from pg_catalog.pg_stat_replication;",
		)
		if err != nil {
			return nil, err
		}
		stdout = strings.TrimSpace(stdout)
		if stdout == "" {
			return []string{}, nil
		}
		return strings.Split(stdout, ","), err
	}

	By("verifying that the standby is not streaming to any other instance", func() {
		Eventually(func(g Gomega) {
			for _, standby := range standbys {
				streamingInstances, err := getStreamingInfo(standby)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(streamingInstances).To(
					BeEmpty(),
					fmt.Sprintf("the standby %s should not stream to any other instance", standby),
				)
			}
		}, timeout).ShouldNot(HaveOccurred())
	})

	By("verifying that the new primary is streaming to all standbys", func() {
		Eventually(func(g Gomega) {
			streamingInstances, err := getStreamingInfo(primary)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(streamingInstances).To(
				ContainElements(standbys),
				"not all standbys are streaming from the new primary "+primary,
			)
		}, timeout).ShouldNot(HaveOccurred())
	})

	By("verifying that the new primary is streaming from the source cluster", func() {
		Eventually(func(g Gomega) {
			stdout, _, err := exec.CommandInInstancePod(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{
					Namespace: namespace,
					PodName:   primary,
				},
				&commandTimeout,
				"psql", "-U", "postgres", "-tAc",
				"select sender_host from pg_catalog.pg_stat_wal_receiver limit 1",
			)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(strings.TrimSpace(stdout)).To(BeEquivalentTo(sourceHost))
		}, timeout).ShouldNot(HaveOccurred())
	})
}
