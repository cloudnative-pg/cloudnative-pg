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

var _ = Describe("Maintenance windows", Label(tests.LabelPostgresConfiguration), func() {
	const (
		clusterName = "pg-maintenance-windows"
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

	// windowAround returns a window, repeated every day of the week, that
	// starts at the passed offset from now and lasts the passed time. The
	// operator reserves its last three hours, unless told otherwise, so a
	// window is open for the first `length - 3h` of its time.
	windowAround := func(startOffset, length time.Duration) apiv1.MaintenanceWindow {
		start := time.Now().UTC().Add(startOffset)
		return apiv1.MaintenanceWindow{
			DaysOfWeek: []int{0, 1, 2, 3, 4, 5, 6},
			StartAt:    start.Format("15:04"),
			EndAt:      start.Add(length).Format("15:04"),
		}
	}

	// A window that starts in two hours: far enough from now not to open
	// while the test runs
	futureWindow := func() apiv1.MaintenanceWindow { return windowAround(2*time.Hour, 8*time.Hour) }

	// A window that started one hour ago and has five hours left before its
	// reserved time
	openWindow := func() apiv1.MaintenanceWindow { return windowAround(-1*time.Hour, 9*time.Hour) }

	// A window that is in its reserved time: it started seven hours ago, so
	// its usable part, the first six hours, ended an hour ago
	reservedWindow := func() apiv1.MaintenanceWindow { return windowAround(-7*time.Hour, 9*time.Hour) }

	updateCluster := func(mutate func(cluster *apiv1.Cluster)) error {
		return retry.OnError(retry.DefaultBackoff, objects.IsRetryableConflictOrTransientError, func() error {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			mutate(cluster)
			return env.Client.Update(env.Ctx, cluster)
		})
	}

	mustUpdateCluster := func(mutate func(cluster *apiv1.Cluster)) {
		GinkgoHelper()
		Expect(updateCluster(mutate)).To(Succeed())
	}

	setWindows := func(windows ...apiv1.MaintenanceWindow) {
		mustUpdateCluster(func(cluster *apiv1.Cluster) {
			cluster.Spec.MaintenanceWindows = windows
		})
	}

	setRestartParameter := func(value string) {
		mustUpdateCluster(func(cluster *apiv1.Cluster) {
			cluster.Spec.PostgresConfiguration.Parameters[restartParameter] = value
		})
	}

	getCluster := func() *apiv1.Cluster {
		GinkgoHelper()
		cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		return cluster
	}

	getPendingRestart := func() *metav1.Condition {
		GinkgoHelper()
		return meta.FindStatusCondition(getCluster().Status.Conditions, string(apiv1.ConditionPendingRestart))
	}

	// waitForPendingRestart waits for the PendingRestart condition to be True,
	// and returns it
	waitForPendingRestart := func() *metav1.Condition {
		var condition *metav1.Condition
		Eventually(func(g Gomega) {
			condition = getPendingRestart()
			g.Expect(condition).ToNot(BeNil())
			g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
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

	queryInPod := func(pod *corev1.Pod, query string) (string, error) {
		stdout, _, err := exec.QueryInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{Namespace: pod.Namespace, PodName: pod.Name},
			postgres.PostgresDBName,
			query,
		)
		return strings.Trim(stdout, "\n"), err
	}

	takeSnapshot := func() map[string]instanceSnapshot {
		podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		snapshot := make(map[string]instanceSnapshot, len(podList.Items))
		for i := range podList.Items {
			pod := &podList.Items[i]
			startedAt, err := queryInPod(pod,
				"SELECT extract(epoch FROM pg_postmaster_start_time())::text")
			Expect(err).ToNot(HaveOccurred())
			snapshot[pod.Name] = instanceSnapshot{podUID: pod.UID, startedAt: startedAt}
		}
		return snapshot
	}

	// expectNothingRestarts checks that no Pod is recreated and that PostgreSQL
	// is not restarted in any of the instances for a while
	expectNothingRestarts := func(before map[string]instanceSnapshot) {
		By("verifying that no instance is restarted", func() {
			Consistently(takeSnapshot, quietPeriod, 5*time.Second).Should(Equal(before))
		})
	}

	// expectNotApproved checks that nobody approved the pending restart: not
	// the user, and not the operator for the transition of the condition
	expectNotApproved := func() {
		GinkgoHelper()
		cluster := getCluster()
		Expect(cluster.IsRestartAuthorized()).To(BeFalse())
		Expect(cluster.Annotations).ToNot(HaveKey(utils.RestartAuthorizedAtAnnotationName))
	}

	// expectRestartParameter checks the value of the parameter requiring a
	// restart in every instance
	expectRestartParameter := func(value string) {
		podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		for i := range podList.Items {
			Eventually(pgasserts.QueryMatchExpectationPredicate(env, &podList.Items[i],
				postgres.PostgresDBName, "SHOW "+restartParameter, value),
				RetryTimeout).Should(Succeed())
		}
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

	Context("a cluster that requires the approval of the rollouts", Ordered, func() {
		BeforeAll(func() {
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, "maintenance-windows")
			Expect(err).ToNot(HaveOccurred())

			storageClass := env.DefaultStorageClass
			Expect(storageClass).ToNot(BeEmpty())

			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
				Spec: apiv1.ClusterSpec{
					Instances:           2,
					ImageName:           env.MinimalImageName(targetTag),
					PrimaryUpdateMethod: apiv1.PrimaryUpdateMethodRestart,
					RolloutStrategy: &apiv1.RolloutStrategy{
						Approval: apiv1.RolloutApprovalBeforeRollout,
					},
					MaintenanceWindows: []apiv1.MaintenanceWindow{futureWindow()},
					StorageConfiguration: apiv1.StorageConfiguration{
						StorageClass: &storageClass,
						Size:         "1Gi",
					},
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{restartParameter: "off"},
					},
				},
			}
			clusterutils.AddTopologySpreadConstraint(cluster)
			_, err = objects.Create(env.Ctx, env.Client, cluster)
			Expect(err).ToNot(HaveOccurred())
			expectClusterReady()
		})

		It("1. keeps a restart waiting while no window is open", func() {
			before := takeSnapshot()

			By("changing a parameter requiring a restart", func() {
				setRestartParameter("on")
			})

			By("verifying that the restart is reported as pending", func() {
				waitForPendingRestart()
			})

			expectNothingRestarts(before)

			By("verifying that nobody approved it", func() {
				expectNotApproved()
				Expect(getCluster().Status.RestartAuthorizedAt).To(BeNil())
			})

			By("verifying that the parameter is not applied", func() {
				expectRestartParameter("off")
			})
		})

		It("2. approves the pending restart when a window opens", func() {
			var pendingSince time.Time

			By("remembering when the restart became pending", func() {
				pendingSince = waitForPendingRestart().LastTransitionTime.Time
			})

			By("letting a window open", func() {
				setWindows(futureWindow(), openWindow())
			})

			By("verifying that the operator approves the restart that is pending", func() {
				Eventually(func(g Gomega) {
					authorizedAt := getCluster().Status.RestartAuthorizedAt
					g.Expect(authorizedAt).ToNot(BeNil())
					g.Expect(authorizedAt.Time).To(BeTemporally("==", pendingSince))
				}, 180).Should(Succeed())
			})

			expectClusterReady()
			waitForNoPendingRestart()

			By("verifying that the parameter is applied in every instance", func() {
				expectRestartParameter("on")
			})

			By("verifying that the annotation of the user was never touched", func() {
				Expect(getCluster().Annotations).ToNot(HaveKey(utils.RestartAuthorizedAtAnnotationName))
			})
		})

		It("3. does not approve a restart in the reserved hours of a window", func() {
			before := takeSnapshot()

			By("leaving only a window in its reserved hours", func() {
				setWindows(reservedWindow())
			})

			By("changing a parameter requiring a restart again", func() {
				setRestartParameter("off")
			})

			By("verifying that the restart is reported as pending", func() {
				waitForPendingRestart()
			})

			expectNothingRestarts(before)

			By("verifying that the approval of the previous restart doesn't cover this one", func() {
				expectNotApproved()
			})

			By("verifying that the parameter is not applied", func() {
				expectRestartParameter("on")
			})
		})

		It("4. lets the user approve the restart outside the windows", func() {
			By("approving the pending restart with its transition time", func() {
				approvedAt := waitForPendingRestart().LastTransitionTime.UTC().Format(time.RFC3339)
				mustUpdateCluster(func(cluster *apiv1.Cluster) {
					if cluster.Annotations == nil {
						cluster.Annotations = make(map[string]string)
					}
					cluster.Annotations[utils.RestartAuthorizedAtAnnotationName] = approvedAt
				})
			})

			expectClusterReady()
			waitForNoPendingRestart()

			By("verifying that the parameter is applied in every instance", func() {
				expectRestartParameter("off")
			})
		})

		It("5. rejects maintenance windows when the approval is not required", func() {
			err := updateCluster(func(cluster *apiv1.Cluster) {
				cluster.Spec.RolloutStrategy.Approval = apiv1.RolloutApprovalNotRequired
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("maintenance windows require"))
		})
	})
})
