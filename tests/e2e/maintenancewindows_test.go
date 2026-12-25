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
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Maintenance windows", Label(tests.LabelMaintenance), func() {
	const (
		level           = tests.Medium
		namespacePrefix = "maintenance-windows"
		clusterName     = "maintenance-windows"
	)

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	It("postpones the update of the image to the start of the next window", func() {
		currentImage := config.Current().Postgres.PreRollingUpdateImage
		updatedImage := config.Current().Postgres.Image

		namespace, err := env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())

		By("creating a cluster without maintenance windows", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
				Spec: apiv1.ClusterSpec{
					Instances: 1,
					ImageName: currentImage,
					StorageConfiguration: apiv1.StorageConfiguration{
						Size:         "1Gi",
						StorageClass: &env.DefaultStorageClass,
					},
				},
			}
			_, err := objects.Create(env.Ctx, env.Client, cluster)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
		})

		primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())

		// The window opens at the first minute that is more than twenty
		// seconds away, so that the wait is the shortest the precision of
		// `startAt` allows
		windowStart := time.Now().UTC().Add(20 * time.Second).Truncate(time.Minute).Add(time.Minute)

		By("requesting a new image with a window that is not open yet", func() {
			Eventually(func(g Gomega) error {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())

				cluster.Spec.ImageName = updatedImage
				cluster.Spec.MaintenanceWindows = []apiv1.MaintenanceWindow{{
					DaysOfWeek: []int{0, 1, 2, 3, 4, 5, 6},
					StartAt:    windowStart.Format("15:04"),
					EndAt:      windowStart.Add(apiv1.MaintenanceWindowMinimumLength).Format("15:04"),
				}}
				return env.Client.Update(env.Ctx, cluster)
			}, RetryTimeout, PollingTime).Should(Succeed())
		})

		By("reporting the window the update waits for", func() {
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				condition := meta.FindStatusCondition(
					cluster.Status.Conditions, string(apiv1.ConditionUpdatePostponed))
				g.Expect(condition).ToNot(BeNil())
				g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(condition.Message).To(ContainSubstring(windowStart.Format(time.RFC3339)))
			}, time.Until(windowStart), PollingTime).Should(Succeed())
		})

		By("leaving the instance alone until the window opens", func() {
			Consistently(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(cluster.Status.Image).To(Equal(currentImage))
				g.Expect(cluster.Status.LastUpdateTimestamp).To(BeNil())

				pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pod.UID).To(Equal(primary.UID))
			}, time.Until(windowStart.Add(-5*time.Second)), PollingTime).Should(Succeed())
		})

		By("updating the instance when the window opens", func() {
			Eventually(func(g Gomega) {
				pod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pod.UID).ToNot(Equal(primary.UID))
				g.Expect(utils.IsPodReady(*pod)).To(BeTrue())
				for _, container := range pod.Spec.Containers {
					if container.Name == specs.PostgresContainerName {
						g.Expect(container.Image).To(Equal(updatedImage))
					}
				}
			}, testTimeouts[timeouts.ClusterIsReady], PollingTime).Should(Succeed())
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])

			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			Expect(meta.FindStatusCondition(
				cluster.Status.Conditions, string(apiv1.ConditionUpdatePostponed))).To(BeNil())
			Expect(cluster.Status.LastUpdateTimestamp).ToNot(BeNil())
			Expect(cluster.Status.LastUpdateTimestamp.Time).To(BeTemporally(">=", windowStart))
		})
	})
})
