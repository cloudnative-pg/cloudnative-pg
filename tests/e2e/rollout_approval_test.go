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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// instanceSnapshot identifies a running instance: it changes when its Pod is
// recreated, and when PostgreSQL is restarted inside the same Pod
type instanceSnapshot struct {
	podUID    types.UID
	startedAt string
}

var _ = Describe("Rollout approval", Label(tests.LabelPostgresConfiguration), func() {
	const (
		clusterName = "pg-rollout-approval"
		level       = tests.High

		// A parameter that requires a restart and that is not hot standby sensitive
		restartParameter = "track_commit_timestamp"

		// How long we wait to be confident that nothing is going to happen
		quietPeriod = 30 * time.Second
	)

	var (
		namespace string
		targetTag string
	)

	// The parameters of the cluster, as the tests change them step by step
	params := map[string]string{
		"max_connections":      "110",
		"work_mem":             "4MB",
		restartParameter:       "off",
		"log_checkpoints":      "on",
		"log_lock_waits":       "on",
		"log_temp_files":       "1024",
		"log_statement":        "ddl",
		"wal_receiver_timeout": "2s",
	}

	updateCluster := func(mutate func(cluster *apiv1.Cluster)) {
		err := retry.OnError(retry.DefaultBackoff, objects.IsRetryableConflictOrTransientError, func() error {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			mutate(cluster)
			return env.Client.Update(env.Ctx, cluster)
		})
		Expect(err).ToNot(HaveOccurred())
	}

	applyParams := func() {
		updateCluster(func(cluster *apiv1.Cluster) {
			cluster.Spec.PostgresConfiguration.Parameters = params
		})
	}

	// setAnnotation sets an annotation of the cluster, or removes it when
	// the value is empty. It is what `kubectl annotate` does
	setAnnotation := func(key, value string) {
		updateCluster(func(cluster *apiv1.Cluster) {
			if value == "" {
				delete(cluster.Annotations, key)
				return
			}
			if cluster.Annotations == nil {
				cluster.Annotations = make(map[string]string)
			}
			cluster.Annotations[key] = value
		})
	}

	// approve sets the approval annotation, as `kubectl cnpg restart` does
	approve := func(at time.Time) {
		setAnnotation(utils.RestartAuthorizedAtAnnotationName, at.UTC().Format(time.RFC3339))
	}

	getPendingRestart := func() *metav1.Condition {
		cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		return meta.FindStatusCondition(cluster.Status.Conditions, string(apiv1.ConditionPendingRestart))
	}

	// waitForPendingRestart waits for the PendingRestart condition to be True
	// with a message containing the passed text, and returns it
	waitForPendingRestart := func(messagePart string) *metav1.Condition {
		var condition *metav1.Condition
		Eventually(func(g Gomega) {
			condition = getPendingRestart()
			g.Expect(condition).ToNot(BeNil())
			g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			g.Expect(condition.Message).To(ContainSubstring(messagePart))
		}, 180).Should(Succeed())
		return condition
	}

	waitForNoPendingRestart := func() {
		Eventually(func(g Gomega) {
			condition := getPendingRestart()
			g.Expect(condition).ToNot(BeNil())
			g.Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		}, 180).Should(Succeed())
	}

	// postmasterStartTime tells when PostgreSQL was started in the Pod
	postmasterStartTime := func(pod *corev1.Pod) (string, error) {
		stdout, _, err := exec.QueryInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{Namespace: pod.Namespace, PodName: pod.Name},
			postgres.PostgresDBName,
			"SELECT extract(epoch FROM pg_postmaster_start_time())::text",
		)
		return strings.Trim(stdout, "\n"), err
	}

	takeSnapshot := func() map[string]instanceSnapshot {
		podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		snapshot := make(map[string]instanceSnapshot, len(podList.Items))
		for i := range podList.Items {
			pod := &podList.Items[i]
			startedAt, err := postmasterStartTime(pod)
			Expect(err).ToNot(HaveOccurred())
			snapshot[pod.Name] = instanceSnapshot{podUID: pod.UID, startedAt: startedAt}
		}
		return snapshot
	}

	// expectNothingRestarts checks that no Pod is recreated and that PostgreSQL
	// is not restarted in any of the instances for a while
	expectNothingRestarts := func(before map[string]instanceSnapshot) {
		By("verifying that no instance is restarted", func() {
			Consistently(func(g Gomega) {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(podList.Items).To(HaveLen(len(before)))
				for i := range podList.Items {
					pod := &podList.Items[i]
					g.Expect(pod.UID).To(Equal(before[pod.Name].podUID), "pod %s was recreated", pod.Name)
					startedAt, err := postmasterStartTime(pod)
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(startedAt).To(Equal(before[pod.Name].startedAt),
						"PostgreSQL was restarted in pod %s", pod.Name)
				}
			}, quietPeriod, 5*time.Second).Should(Succeed())
		})
	}

	expectSettingInAllPods := func(setting, value string) {
		podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		for i := range podList.Items {
			Eventually(pgasserts.QueryMatchExpectationPredicate(env, &podList.Items[i],
				postgres.PostgresDBName, "SHOW "+setting, value),
				RetryTimeout).Should(Succeed())
		}
	}

	expectCurrentPrimary := func(expected string) {
		cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.CurrentPrimary).To(Equal(expected), "a switchover happened")
	}

	// expectInPlaceRestartOfPrimary checks that the primary Pod is the same
	// one as before, while the replicas have been recreated or restarted
	expectPrimaryNotRecreated := func(before map[string]instanceSnapshot, primary string) {
		pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		Expect(pod.Name).To(Equal(primary))
		Expect(pod.UID).To(Equal(before[primary].podUID), "the primary Pod was recreated")
	}

	expectClusterReady := func() {
		clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
	}

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}

		targetTag = strings.Split(env.PostgresImageTag, "-")[0]
	})

	Context("approval is BeforeRollout", Ordered, func() {
		var primary string

		BeforeAll(func() {
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "rollout-approval")
			Expect(err).ToNot(HaveOccurred())

			storageClass := env.DefaultStorageClass
			Expect(storageClass).ToNot(BeEmpty())

			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
				Spec: apiv1.ClusterSpec{
					Instances:           3,
					ImageName:           env.MinimalImageName(targetTag),
					PrimaryUpdateMethod: apiv1.PrimaryUpdateMethodRestart,
					RolloutStrategy: &apiv1.RolloutStrategy{
						Approval: apiv1.RolloutApprovalBeforeRollout,
					},
					StorageConfiguration: apiv1.StorageConfiguration{
						StorageClass: &storageClass,
						Size:         "1Gi",
					},
					PostgresConfiguration: apiv1.PostgresConfiguration{Parameters: params},
				},
			}
			clusterutils.AddTopologySpreadConstraint(cluster)
			_, err = objects.Create(env.Ctx, env.Client, cluster)
			Expect(err).ToNot(HaveOccurred())
			expectClusterReady()

			current, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			primary = current.Status.CurrentPrimary
		})

		It("1. waits for the approval when a parameter requiring a restart is modified", func() {
			before := takeSnapshot()

			By("changing a parameter requiring a restart and one that can be reloaded", func() {
				params[restartParameter] = "on"
				params["work_mem"] = "8MB"
				applyParams()
			})

			By("verifying that the restart is reported as pending", func() {
				condition := waitForPendingRestart("")
				Expect(condition.Reason).To(Equal(string(apiv1.ConditionReasonPostgresRestartRequired)))
			})

			By("verifying that the parameter that can be reloaded is applied", func() {
				expectSettingInAllPods("work_mem", "8MB")
			})

			expectNothingRestarts(before)

			By("verifying that the parameter requiring a restart is not applied", func() {
				expectSettingInAllPods(restartParameter, "off")
			})
		})

		It("2. restarts the instances once the restart is approved", func() {
			before := takeSnapshot()

			By("approving the pending restart with its transition time", func() {
				condition := getPendingRestart()
				Expect(condition).ToNot(BeNil())
				approve(condition.LastTransitionTime.Time)
			})

			expectClusterReady()
			waitForNoPendingRestart()

			By("verifying that the parameter is applied in every instance", func() {
				expectSettingInAllPods(restartParameter, "on")
			})

			By("verifying that the replicas are restarted before the primary, without a switchover", func() {
				expectCurrentPrimary(primary)
				expectPrimaryNotRecreated(before, primary)
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				for i := range podList.Items {
					pod := &podList.Items[i]
					if pod.Name == primary {
						continue
					}
					Expect(pod.UID).ToNot(Equal(before[pod.Name].podUID),
						"replica %s was not restarted", pod.Name)
				}
			})
		})

		It("3. needs a new approval for a change that comes after a previous approval", func() {
			// The annotation still holds the time of the previous approval
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			previousApproval, err := time.Parse(time.RFC3339,
				cluster.Annotations[utils.RestartAuthorizedAtAnnotationName])
			Expect(err).ToNot(HaveOccurred())

			before := takeSnapshot()

			By("changing the parameter requiring a restart again", func() {
				params[restartParameter] = "off"
				applyParams()
			})

			By("verifying that a new restart is pending, which became necessary after the approval", func() {
				condition := waitForPendingRestart("")
				Expect(condition.LastTransitionTime.Time).To(BeTemporally(">", previousApproval))
			})

			expectNothingRestarts(before)
		})

		It("4. ignores an approval that is not the time the restart became pending", func() {
			condition := getPendingRestart()
			Expect(condition).ToNot(BeNil())
			pendingSince := condition.LastTransitionTime.Time

			before := takeSnapshot()

			By("approving with a time before the restart became pending", func() {
				approve(pendingSince.Add(-time.Hour))
			})
			expectNothingRestarts(before)

			By("approving with a time after the restart became pending", func() {
				approve(pendingSince.Add(time.Hour))
			})
			expectNothingRestarts(before)

			By("verifying that the restart is still pending", func() {
				Expect(getPendingRestart().Status).To(Equal(metav1.ConditionTrue))
			})

			By("approving with the exact time", func() {
				approve(pendingSince)
			})
			expectClusterReady()
			waitForNoPendingRestart()
			expectSettingInAllPods(restartParameter, "off")
		})

		It("5. waits for the approval to restart the primary after a decrease of a hot standby sensitive parameter",
			func() {
				before := takeSnapshot()

				By("decreasing max_connections", func() {
					params["max_connections"] = "105"
					applyParams()
				})

				By("verifying that the restart of the primary is reported as pending", func() {
					waitForPendingRestart("decrease of the hot standby sensitive parameters")
				})

				expectNothingRestarts(before)

				By("verifying that max_connections still has the old value", func() {
					expectSettingInAllPods("max_connections", "110")
				})

				By("approving the pending restart with its transition time", func() {
					condition := getPendingRestart()
					Expect(condition).ToNot(BeNil())
					approve(condition.LastTransitionTime.Time)
				})

				expectClusterReady()
				waitForNoPendingRestart()

				By("verifying that max_connections is decreased in every instance", func() {
					expectSettingInAllPods("max_connections", "105")
				})

				By("verifying that the primary was restarted in place, without a switchover", func() {
					expectCurrentPrimary(primary)
					expectPrimaryNotRecreated(before, primary)
					pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
					Expect(err).ToNot(HaveOccurred())
					startedAt, err := postmasterStartTime(pod)
					Expect(err).ToNot(HaveOccurred())
					Expect(startedAt).ToNot(Equal(before[primary].startedAt),
						"PostgreSQL was not restarted in the primary")
				})
			})
	})

	Context("approval is BeforePrimary", Ordered, func() {
		var (
			primary  string
			newValue string
		)

		// replicaPods returns the Pods of the instances that are not the primary
		replicaPods := func() []corev1.Pod {
			podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			replicas := make([]corev1.Pod, 0, len(podList.Items))
			for i := range podList.Items {
				if podList.Items[i].Name != primary {
					replicas = append(replicas, podList.Items[i])
				}
			}
			return replicas
		}

		BeforeAll(func() {
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "rollout-approval-primary")
			Expect(err).ToNot(HaveOccurred())

			storageClass := env.DefaultStorageClass
			Expect(storageClass).ToNot(BeEmpty())

			// The other contexts leave the parameter in a state we don't track:
			// we create the cluster with the current one and flip it later
			newValue = "on"
			if params[restartParameter] == "on" {
				newValue = "off"
			}

			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
				Spec: apiv1.ClusterSpec{
					Instances:           3,
					ImageName:           env.MinimalImageName(targetTag),
					PrimaryUpdateMethod: apiv1.PrimaryUpdateMethodRestart,
					RolloutStrategy: &apiv1.RolloutStrategy{
						Approval: apiv1.RolloutApprovalBeforePrimary,
					},
					StorageConfiguration: apiv1.StorageConfiguration{
						StorageClass: &storageClass,
						Size:         "1Gi",
					},
					PostgresConfiguration: apiv1.PostgresConfiguration{Parameters: params},
				},
			}
			clusterutils.AddTopologySpreadConstraint(cluster)
			_, err = objects.Create(env.Ctx, env.Client, cluster)
			Expect(err).ToNot(HaveOccurred())
			expectClusterReady()

			current, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			primary = current.Status.CurrentPrimary
		})

		It("1. restarts the replicas by itself and waits for the approval of the primary", func() {
			before := takeSnapshot()

			By("changing a parameter requiring a restart", func() {
				params[restartParameter] = newValue
				applyParams()
			})

			By("verifying that the replicas are restarted without any approval", func() {
				Eventually(func(g Gomega) {
					replicas := replicaPods()
					g.Expect(replicas).To(HaveLen(2))
					for i := range replicas {
						g.Expect(replicas[i].UID).ToNot(Equal(before[replicas[i].Name].podUID),
							"replica %s was not restarted", replicas[i].Name)
						pgasserts.QueryMatchExpectationPredicate(env, &replicas[i],
							postgres.PostgresDBName, "SHOW "+restartParameter, newValue)(g)
					}
				}, testTimeouts[timeouts.ClusterIsReady]).Should(Succeed())
			})

			By("verifying that the primary waits for the approval", func() {
				condition := waitForPendingRestart("")
				Expect(condition.Reason).To(Equal(string(apiv1.ConditionReasonPostgresRestartRequired)))
				expectPrimaryNotRecreated(before, primary)
				pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				startedAt, err := postmasterStartTime(pod)
				Expect(err).ToNot(HaveOccurred())
				Expect(startedAt).To(Equal(before[primary].startedAt), "PostgreSQL was restarted in the primary")
			})
		})

		It("2. restarts the primary in place once the restart is approved", func() {
			before := takeSnapshot()

			By("approving the pending restart with its transition time", func() {
				condition := getPendingRestart()
				Expect(condition).ToNot(BeNil())
				approve(condition.LastTransitionTime.Time)
			})

			expectClusterReady()
			waitForNoPendingRestart()

			By("verifying that the parameter is applied in every instance", func() {
				expectSettingInAllPods(restartParameter, newValue)
			})

			By("verifying that the primary was restarted in place, without a switchover", func() {
				expectCurrentPrimary(primary)
				expectPrimaryNotRecreated(before, primary)
				pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				startedAt, err := postmasterStartTime(pod)
				Expect(err).ToNot(HaveOccurred())
				Expect(startedAt).ToNot(Equal(before[primary].startedAt),
					"PostgreSQL was not restarted in the primary")
			})
		})
	})
})
