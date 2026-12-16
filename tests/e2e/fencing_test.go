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
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	replicationasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/replication"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/fencing"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Fencing", Label(tests.LabelPlugin), func() {
	const (
		sampleFile = fixturesDir + "/base/cluster-storage-class.yaml.template"
		level      = tests.Medium
	)
	var namespace, clusterName string
	var pod corev1.Pod

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	checkInstanceStatusReadyOrNot := func(instanceName, namespace string, isReady bool) {
		var pod corev1.Pod
		Eventually(func() (bool, error) {
			err := env.Client.Get(env.Ctx,
				ctrlclient.ObjectKey{Namespace: namespace, Name: instanceName},
				&pod)
			if err != nil {
				return false, err
			}
			for _, podInfo := range pod.Status.ContainerStatuses {
				if podInfo.Name == specs.PostgresContainerName {
					if podInfo.Ready == isReady {
						return true, nil
					}
				}
			}
			return false, nil
		}, 120, 5).Should(BeTrue())
	}

	checkInstanceIsStreaming := func(instanceName, namespace string) {
		query := "SELECT count(*) FROM pg_catalog.pg_stat_wal_receiver"
		Eventually(func() (int, error) {
			err := env.Client.Get(env.Ctx,
				ctrlclient.ObjectKey{Namespace: namespace, Name: instanceName},
				&pod)
			if err != nil {
				return 0, err
			}
			out, _, err := exec.QueryInInstancePod(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{
					Namespace: pod.Namespace,
					PodName:   pod.Name,
				},
				postgres.PostgresDBName,
				query)
			if err != nil {
				return 0, err
			}
			value, atoiErr := strconv.Atoi(strings.Trim(out, "\n"))
			return value, atoiErr
		}, 120).Should(BeEquivalentTo(1))
	}

	checkPostgresConnection := func(podName, namespace string) {
		err := objects.Get(env.Ctx, env.Client, ctrlclient.ObjectKey{Namespace: namespace, Name: podName}, &pod)
		Expect(err).ToNot(HaveOccurred())
		timeout := time.Second * 10
		dsn := fmt.Sprintf("host=%v user=%v dbname=%v password=%v sslmode=require",
			postgres.PGLocalSocketDir, "postgres", "postgres", "")
		stdOut, stdErr, err := utils.ExecCommand(env.Ctx, env.Interface, env.RestClientConfig, pod,
			specs.PostgresContainerName, &timeout,
			"psql", dsn, "-tAc", "SELECT 1")
		Expect(err).To(HaveOccurred(), stdErr, stdOut)
	}

	checkFencingAnnotationSet := func(fencingMethod fencing.Method, content []string) {
		if fencingMethod != fencing.UsingAnnotation {
			return
		}
		By("checking the cluster has the expected annotation set", func() {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).NotTo(HaveOccurred())
			if len(content) == 0 {
				Expect(cluster.Annotations).To(Or(Not(HaveKey(utils.FencedInstanceAnnotation)),
					HaveKeyWithValue(utils.FencedInstanceAnnotation, "")))
				return
			}
			fencedInstances := make([]string, 0, len(content))
			Expect(json.Unmarshal([]byte(cluster.Annotations[utils.FencedInstanceAnnotation]), &fencedInstances)).
				NotTo(HaveOccurred())
			Expect(fencedInstances).To(BeEquivalentTo(content))
		})
	}

	assertFencingPrimaryWorks := func(fencingMethod fencing.Method) {
		It("can fence a primary instance", func() {
			var beforeFencingPodName string
			By("fencing the primary instance", func() {
				primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				beforeFencingPodName = primaryPod.GetName()
				Expect(fencing.On(env.Ctx, env.Client, beforeFencingPodName,
					namespace, clusterName, fencingMethod)).Should(Succeed())
			})
			By("check the instance is not ready, but kept as primary instance", func() {
				checkInstanceStatusReadyOrNot(beforeFencingPodName, namespace, false)
				currentPrimaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace,
					clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(beforeFencingPodName).To(Equal(currentPrimaryPodInfo.GetName()))
			})
			checkFencingAnnotationSet(fencingMethod, []string{beforeFencingPodName})

			By("check postgres connection on primary", func() {
				checkPostgresConnection(beforeFencingPodName, namespace)
			})
			By("lift the fencing", func() {
				Expect(fencing.Off(env.Ctx, env.Client, beforeFencingPodName,
					namespace, clusterName, fencingMethod)).ToNot(HaveOccurred())
			})
			By("the old primary becomes ready", func() {
				checkInstanceStatusReadyOrNot(beforeFencingPodName, namespace, true)
			})
			By("the old primary should still be the primary instance", func() {
				currentPrimaryPodInfo, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace,
					clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(beforeFencingPodName).Should(BeEquivalentTo(currentPrimaryPodInfo.GetName()))
			})
			By("all followers should be streaming again from the primary instance", func() {
				replicationasserts.AssertClusterStandbysAreStreaming(env, namespace, clusterName, 140)
			})
			checkFencingAnnotationSet(fencingMethod, nil)
		})
	}
	assertFencingFollowerWorks := func(fencingMethod fencing.Method) {
		It("can fence a follower instance", func() {
			var beforeFencingPodName string
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
			By("fence a follower instance", func() {
				podList, _ := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				Expect(len(podList.Items)).To(BeEquivalentTo(3))
				for _, pod := range podList.Items {
					if specs.IsPodStandby(pod) {
						beforeFencingPodName = pod.Name
						break
					}
				}
				Expect(beforeFencingPodName).ToNot(BeEmpty())
				Expect(fencing.On(env.Ctx, env.Client, beforeFencingPodName,
					namespace, clusterName, fencingMethod)).ToNot(HaveOccurred())
			})
			checkFencingAnnotationSet(fencingMethod, []string{beforeFencingPodName})

			By("check the instance is not ready", func() {
				checkInstanceStatusReadyOrNot(beforeFencingPodName, namespace, false)
			})
			By("check postgres connection follower instance", func() {
				checkPostgresConnection(beforeFencingPodName, namespace)
			})
			By("lift the fencing", func() {
				Expect(fencing.Off(env.Ctx, env.Client, beforeFencingPodName,
					namespace, clusterName, fencingMethod)).ToNot(HaveOccurred())
			})
			By("the instance becomes ready", func() {
				checkInstanceStatusReadyOrNot(beforeFencingPodName, namespace, true)
			})
			By("the instance is streaming again from the primary", func() {
				checkInstanceIsStreaming(beforeFencingPodName, namespace)
			})
			checkFencingAnnotationSet(fencingMethod, nil)
		})
	}
	assertFencingClusterWorks := func(fencingMethod fencing.Method) {
		It("can fence all the instances in a cluster", func() {
			primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			primaryPodName := primaryPod.GetName()
			By("fence the whole cluster using \"(*)\"", func() {
				Expect(fencing.On(env.Ctx, env.Client, "*", namespace, clusterName,
					fencingMethod)).ToNot(HaveOccurred())
			})
			checkFencingAnnotationSet(fencingMethod, []string{"*"})
			By("check all instances are not ready", func() {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).NotTo(HaveOccurred())
				for _, pod := range podList.Items {
					checkInstanceStatusReadyOrNot(pod.GetName(), namespace, false)
				}
			})
			By("check postgres connection on all instances", func() {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).NotTo(HaveOccurred())
				for _, pod := range podList.Items {
					checkPostgresConnection(pod.GetName(), namespace)
				}
			})
			By("lift the fencing", func() {
				Expect(fencing.Off(env.Ctx, env.Client, "*", namespace, clusterName,
					fencingMethod)).ToNot(HaveOccurred())
			})
			By("all instances become ready", func() {
				podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).NotTo(HaveOccurred())
				for _, pod := range podList.Items {
					checkInstanceStatusReadyOrNot(pod.GetName(), namespace, true)
				}
			})
			By("the old primary is still the primary instance", func() {
				podName, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(primaryPodName).Should(BeEquivalentTo(podName.GetName()))
			})
			By("cluster functionality are back", func() {
				clusterasserts.AssertClusterIsReady(env, namespace, clusterName, 30)
			})
			checkFencingAnnotationSet(fencingMethod, nil)
		})
	}

	// setPrimaryStatus writes the current and target primary as the plugin's
	// promote command does, bypassing its checks
	setPrimaryStatus := func(currentPrimary, targetPrimary string) {
		err := retry.OnError(retry.DefaultBackoff, objects.IsRetryableConflictOrTransientError, func() error {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			if err != nil {
				return err
			}
			if currentPrimary != "" {
				cluster.Status.CurrentPrimary = currentPrimary
			}
			cluster.Status.TargetPrimary = targetPrimary
			return env.Client.Status().Update(env.Ctx, cluster)
		})
		Expect(err).ToNot(HaveOccurred())
	}

	expectCurrentPrimary := func(podName string, timeout int) {
		Eventually(func(g Gomega) {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(cluster.Status.CurrentPrimary).To(Equal(podName))
			g.Expect(cluster.Status.TargetPrimary).To(Equal(podName))
		}, timeout, 2).Should(Succeed())
	}

	fenceThePrimaryAndRequestASwitchover := func(fencingMethod fencing.Method) (oldPrimary, targetPrimary string) {
		clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
		primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		oldPrimary = primaryPod.GetName()
		podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		for _, pod := range podList.Items {
			if specs.IsPodStandby(pod) {
				targetPrimary = pod.GetName()
				break
			}
		}
		Expect(targetPrimary).ToNot(BeEmpty())

		By("fencing the primary instance", func() {
			Expect(fencing.On(env.Ctx, env.Client, oldPrimary, namespace, clusterName, fencingMethod)).To(Succeed())
			checkInstanceStatusReadyOrNot(oldPrimary, namespace, false)
		})
		By(fmt.Sprintf("requesting a switchover to %s", targetPrimary), func() {
			setPrimaryStatus("", targetPrimary)
		})
		By("checking the switchover waits while the primary is fenced", func() {
			Consistently(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(cluster.Status.CurrentPrimary).To(Equal(oldPrimary))
			}, 20, 2).Should(Succeed())
		})
		return oldPrimary, targetPrimary
	}

	assertSwitchoverAfterLiftingTheFence := func(fencingMethod fencing.Method) {
		It("completes a switchover requested while the primary was fenced, once the fence is lifted", func() {
			oldPrimary, targetPrimary := fenceThePrimaryAndRequestASwitchover(fencingMethod)

			By("lifting the fencing", func() {
				Expect(fencing.Off(env.Ctx, env.Client, oldPrimary, namespace, clusterName, fencingMethod)).To(Succeed())
			})
			By(fmt.Sprintf("checking %s becomes the primary", targetPrimary), func() {
				expectCurrentPrimary(targetPrimary, testTimeouts[timeouts.NewPrimaryAfterSwitchover])
			})
			By("checking the former primary rejoins as a streaming standby", func() {
				checkInstanceStatusReadyOrNot(oldPrimary, namespace, true)
				checkInstanceIsStreaming(oldPrimary, namespace)
				replicationasserts.AssertClusterStandbysAreStreaming(env, namespace, clusterName, 140)
			})
			By("checking the promotion was never held back", func() {
				// A former primary that starts again as a primary writes WAL that the
				// target does not have, and the promotion gate holds the target back
				var events corev1.EventList
				Expect(env.Client.List(env.Ctx, &events, ctrlclient.InNamespace(namespace),
					ctrlclient.MatchingFields{"reason": "PromotionHeldBack"})).To(Succeed())
				Expect(events.Items).To(BeEmpty())
			})
			checkFencingAnnotationSet(fencingMethod, nil)
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
		})
	}

	assertQuickFenceSwitchoverUnfence := func(fencingMethod fencing.Method) {
		It("completes a switchover requested between a fence and its quick removal", func() {
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
			primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			oldPrimary := primaryPod.GetName()
			podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			var targetPrimary string
			for _, pod := range podList.Items {
				if specs.IsPodStandby(pod) {
					targetPrimary = pod.GetName()
					break
				}
			}
			Expect(targetPrimary).ToNot(BeEmpty())

			By("fencing the primary, requesting a switchover and lifting the fence right away", func() {
				Expect(fencing.On(env.Ctx, env.Client, oldPrimary, namespace, clusterName, fencingMethod)).To(Succeed())
				setPrimaryStatus("", targetPrimary)
				Expect(fencing.Off(env.Ctx, env.Client, oldPrimary, namespace, clusterName, fencingMethod)).To(Succeed())
			})
			By(fmt.Sprintf("checking %s becomes the primary", targetPrimary), func() {
				expectCurrentPrimary(targetPrimary, testTimeouts[timeouts.NewPrimaryAfterSwitchover])
			})
			By("checking the former primary rejoins as a streaming standby", func() {
				checkInstanceStatusReadyOrNot(oldPrimary, namespace, true)
				checkInstanceIsStreaming(oldPrimary, namespace)
			})
			checkFencingAnnotationSet(fencingMethod, nil)
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
		})
	}

	assertCanceledSwitchoverAfterLiftingTheFence := func(fencingMethod fencing.Method) {
		It("keeps the former primary when its switchover is canceled before the fence is lifted", func() {
			oldPrimary, _ := fenceThePrimaryAndRequestASwitchover(fencingMethod)

			// The plugin refuses this while the primary is fenced: write the status directly
			By("canceling the switchover in the status, with the marker that `promote --force` writes", func() {
				setPrimaryStatus("cancel", oldPrimary)
			})
			By("lifting the fencing", func() {
				Expect(fencing.Off(env.Ctx, env.Client, oldPrimary, namespace, clusterName, fencingMethod)).To(Succeed())
			})
			By(fmt.Sprintf("checking %s is the primary again", oldPrimary), func() {
				expectCurrentPrimary(oldPrimary, testTimeouts[timeouts.NewPrimaryAfterSwitchover])
				checkInstanceStatusReadyOrNot(oldPrimary, namespace, true)
				replicationasserts.AssertClusterStandbysAreStreaming(env, namespace, clusterName, 140)
			})
			checkFencingAnnotationSet(fencingMethod, nil)
			clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReadyQuick])
		})
	}

	Context("using kubectl-cnpg plugin", Ordered, func() {
		var err error
		BeforeAll(func() {
			const namespacePrefix = "fencing-using-plugin"
			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
			Expect(err).ToNot(HaveOccurred())
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)
		})

		assertFencingPrimaryWorks(fencing.UsingPlugin)
		assertFencingFollowerWorks(fencing.UsingPlugin)
		assertFencingClusterWorks(fencing.UsingPlugin)
		assertSwitchoverAfterLiftingTheFence(fencing.UsingPlugin)
		assertCanceledSwitchoverAfterLiftingTheFence(fencing.UsingPlugin)
		assertQuickFenceSwitchoverUnfence(fencing.UsingPlugin)
	})

	Context("using annotation", Ordered, func() {
		var err error
		BeforeAll(func() {
			const namespacePrefix = "fencing-using-annotation"
			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
			Expect(err).ToNot(HaveOccurred())
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)
		})

		assertFencingPrimaryWorks(fencing.UsingAnnotation)
		assertFencingFollowerWorks(fencing.UsingAnnotation)
		assertFencingClusterWorks(fencing.UsingAnnotation)
		assertSwitchoverAfterLiftingTheFence(fencing.UsingAnnotation)
		assertCanceledSwitchoverAfterLiftingTheFence(fencing.UsingAnnotation)
		assertQuickFenceSwitchoverUnfence(fencing.UsingAnnotation)
	})
})
