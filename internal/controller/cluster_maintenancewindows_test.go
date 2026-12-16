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

package controller

import (
	"context"
	"encoding/json"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	pluginClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	rolloutManager "github.com/cloudnative-pg/cloudnative-pg/internal/controller/rollout"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/resources/status"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// maintenanceWindowFrom returns a maintenance window that starts every day at
// the time of the passed moment
func maintenanceWindowFrom(start time.Time, length time.Duration) []apiv1.MaintenanceWindow {
	start = start.UTC()
	return []apiv1.MaintenanceWindow{{
		DaysOfWeek: []int{0, 1, 2, 3, 4, 5, 6},
		StartAt:    start.Format("15:04"),
		EndAt:      start.Add(length).Format("15:04"),
	}}
}

// openMaintenanceWindow is open, and allows an update to start
func openMaintenanceWindow() []apiv1.MaintenanceWindow {
	return maintenanceWindowFrom(time.Now().Add(-time.Hour), 7*time.Hour)
}

// closedMaintenanceWindow starts in twelve hours
func closedMaintenanceWindow() []apiv1.MaintenanceWindow {
	return maintenanceWindowFrom(time.Now().Add(12*time.Hour), 6*time.Hour)
}

// endingMaintenanceWindow has started five hours ago and is in its last
// hour, so in the time reserved to the updates in progress
func endingMaintenanceWindow() []apiv1.MaintenanceWindow {
	return maintenanceWindowFrom(time.Now().Add(-5*time.Hour), 6*time.Hour)
}

var _ = Describe("rollout of the instances with maintenance windows", func() {
	const (
		namespace   = "maintenance-windows"
		clusterName = "test-cluster"
		primaryName = clusterName + "-1"
		replicaName = clusterName + "-2"
	)

	var (
		reconciler *ClusterReconciler
		rm         *rolloutManager.Manager
		k8sClient  k8client.Client
	)

	BeforeEach(func() {
		scheme := schemeBuilder.BuildWithAllKnownScheme()
		k8sClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&apiv1.Cluster{}).
			Build()
		rm = rolloutManager.New(time.Hour, 0)
		reconciler = &ClusterReconciler{
			Client:         k8sClient,
			Scheme:         scheme,
			Recorder:       record.NewFakeRecorder(120),
			rolloutManager: rm,
		}
		configuration.Current = configuration.NewConfiguration()
	})

	createCluster := func(
		ctx context.Context,
		instances int,
		windows []apiv1.MaintenanceWindow,
		updateInProgress bool,
	) *apiv1.Cluster {
		GinkgoHelper()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
			Spec: apiv1.ClusterSpec{
				Instances:            instances,
				ImageName:            "postgres:16.1",
				StorageConfiguration: apiv1.StorageConfiguration{Size: "1Gi"},
				MaintenanceWindows:   windows,
			},
		}
		cluster.SetDefaults()
		cluster.Status.CurrentPrimary = primaryName
		cluster.Status.TargetPrimary = primaryName
		cluster.Status.Image = "postgres:16.1"
		cluster.Status.Instances = instances
		cluster.Status.Phase = apiv1.PhaseHealthy
		status.SetUpdateInProgressCondition(updateInProgress)(cluster)
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
		Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())
		return cluster
	}

	// instanceStatus creates the Pod of an instance and returns its status.
	// The Pod runs the passed image, while the cluster wants postgres:16.1.
	instanceStatus := func(ctx context.Context, name, image string) postgres.PostgresqlStatus {
		GinkgoHelper()
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Namespace:   namespace,
				Annotations: map[string]string{utils.ClusterSerialAnnotationName: name[len(name)-1:]},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "postgres", Image: image}},
			},
		}
		Expect(k8sClient.Create(ctx, pod)).To(Succeed())
		return postgres.PostgresqlStatus{Pod: pod, IsPodReady: true, ExecutableHash: "test_hash"}
	}

	outdatedPrimary := func(ctx context.Context) *postgres.PostgresqlStatusList {
		GinkgoHelper()
		return &postgres.PostgresqlStatusList{
			Items: []postgres.PostgresqlStatus{instanceStatus(ctx, primaryName, "postgres:16.0")},
		}
	}

	podExists := func(ctx context.Context, name string) bool {
		GinkgoHelper()
		err := k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: name}, &corev1.Pod{})
		if apierrs.IsNotFound(err) {
			return false
		}
		Expect(err).ToNot(HaveOccurred())
		return true
	}

	storedCluster := func(ctx context.Context) *apiv1.Cluster {
		GinkgoHelper()
		var cluster apiv1.Cluster
		Expect(k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: clusterName}, &cluster)).
			To(Succeed())
		return &cluster
	}

	slotIsFree := func() bool {
		return rm.CoordinateRollout(k8client.ObjectKey{Namespace: namespace, Name: "other"}, "other-1").RolloutAllowed
	}

	Context("rolloutRequiredInstances", func() {
		It("leaves the primary alone outside of the windows, without taking a rollout slot", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).To(MatchError(errRolloutPostponed))
			Expect(restarted).To(BeFalse())
			Expect(podExists(ctx, primaryName)).To(BeTrue())
			Expect(storedCluster(ctx).Status.LastUpdateTimestamp).To(BeNil())
			Expect(storedCluster(ctx).Status.Phase).To(Equal(apiv1.PhaseHealthy))
			Expect(slotIsFree()).To(BeTrue())
		})

		It("leaves a replica alone outside of the windows", func(ctx SpecContext) {
			cluster := createCluster(ctx, 2, closedMaintenanceWindow(), false)
			podList := &postgres.PostgresqlStatusList{
				Items: []postgres.PostgresqlStatus{
					instanceStatus(ctx, primaryName, "postgres:16.0"),
					instanceStatus(ctx, replicaName, "postgres:16.0"),
				},
			}

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList)

			Expect(err).To(MatchError(errRolloutPostponed))
			Expect(restarted).To(BeFalse())
			Expect(podExists(ctx, replicaName)).To(BeTrue())
			Expect(podExists(ctx, primaryName)).To(BeTrue())
		})

		It("rolls out inside a window, recording when", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, openMaintenanceWindow(), false)

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(restarted).To(BeTrue())
			Expect(podExists(ctx, primaryName)).To(BeFalse())
			Expect(storedCluster(ctx).Status.LastUpdateTimestamp).ToNot(BeNil())
			Expect(slotIsFree()).To(BeFalse())
		})

		It("rolls out immediately without windows, recording when", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, nil, false)

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(restarted).To(BeTrue())
			Expect(podExists(ctx, primaryName)).To(BeFalse())
			lastUpdate := storedCluster(ctx).Status.LastUpdateTimestamp
			Expect(lastUpdate).ToNot(BeNil())
			Expect(lastUpdate.Time).To(BeTemporally("~", time.Now(), time.Minute))
		})

		It("starts no update in the reserved time of a window", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, endingMaintenanceWindow(), false)

			_, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).To(MatchError(errRolloutPostponed))
			Expect(podExists(ctx, primaryName)).To(BeTrue())
		})

		It("goes on in the reserved time with an update in progress", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, endingMaintenanceWindow(), true)

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(restarted).To(BeTrue())
			Expect(podExists(ctx, primaryName)).To(BeFalse())
		})

		It("goes on outside of the windows with an update in progress", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), true)

			restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(restarted).To(BeTrue())
			Expect(podExists(ctx, primaryName)).To(BeFalse())
		})

		It("does not record an update when the operator delays the rollout", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, openMaintenanceWindow(), false)
			Expect(slotIsFree()).To(BeTrue())

			_, err := reconciler.rolloutRequiredInstances(ctx, cluster, outdatedPrimary(ctx))

			Expect(err).To(MatchError(errRolloutDelayed))
			Expect(podExists(ctx, primaryName)).To(BeTrue())
			Expect(storedCluster(ctx).Status.LastUpdateTimestamp).To(BeNil())
		})

		Context("with a plugin that injects a sidecar", func() {
			const sidecarName = "plugin-sidecar"

			// sidecarPrimary creates the Pod of the primary as the operator
			// did when the plugin injected the first image of its sidecar,
			// and returns a context in which the plugin injects the passed one
			sidecarPrimary := func(
				ctx context.Context,
				cluster *apiv1.Cluster,
				injectedImage string,
			) (context.Context, *postgres.PostgresqlStatusList) {
				GinkgoHelper()
				instance, err := specs.NewInstance(ctx, *cluster, 1)
				Expect(err).ToNot(HaveOccurred())
				withSidecar := func(image string) *corev1.Pod {
					pod := instance.DeepCopy()
					pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: sidecarName, Image: image})
					return pod
				}

				running := withSidecar("plugin:1")
				runningSpec, err := json.Marshal(running.Spec)
				Expect(err).ToNot(HaveOccurred())
				running.Annotations[utils.PodSpecAnnotationName] = string(runningSpec)
				Expect(k8sClient.Create(ctx, running)).To(Succeed())

				return pluginClient.SetPluginClientInContext(ctx, fakePluginClientRollout{
					returnedPod: withSidecar(injectedImage),
				}), &postgres.PostgresqlStatusList{
					Items: []postgres.PostgresqlStatus{{Pod: running, IsPodReady: true, ExecutableHash: "test_hash"}},
				}
			}

			It("needs no rollout while the plugin injects the same image", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
				pluginCtx, podList := sidecarPrimary(ctx, cluster, "plugin:1")

				restarted, err := reconciler.rolloutRequiredInstances(pluginCtx, cluster, podList)

				Expect(err).ToNot(HaveOccurred())
				Expect(restarted).To(BeFalse())
				Expect(podExists(ctx, primaryName)).To(BeTrue())
			})

			It("waits for a window to roll out a new image of the sidecar", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
				pluginCtx, podList := sidecarPrimary(ctx, cluster, "plugin:2")
				Expect(isPodNeedingRollout(pluginCtx, podList.Items[0].Pod, cluster).reason).To(
					ContainSubstring("container " + sidecarName + " differs in image"))

				restarted, err := reconciler.rolloutRequiredInstances(pluginCtx, cluster, podList)

				Expect(err).To(MatchError(errRolloutPostponed))
				Expect(restarted).To(BeFalse())
				Expect(podExists(ctx, primaryName)).To(BeTrue())
				Expect(storedCluster(ctx).Status.LastUpdateTimestamp).To(BeNil())
			})

			It("rolls out a new image of the sidecar inside a window", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, openMaintenanceWindow(), false)
				pluginCtx, podList := sidecarPrimary(ctx, cluster, "plugin:2")

				restarted, err := reconciler.rolloutRequiredInstances(pluginCtx, cluster, podList)

				Expect(err).ToNot(HaveOccurred())
				Expect(restarted).To(BeTrue())
				Expect(podExists(ctx, primaryName)).To(BeFalse())
			})
		})

		Context("with a primary waiting to restart for decreased hot standby parameters", func() {
			waitingPrimary := func(ctx context.Context) *postgres.PostgresqlStatusList {
				GinkgoHelper()
				primary := instanceStatus(ctx, primaryName, "postgres:16.0")
				primary.PendingRestart = true
				primary.PendingRestartForDecrease = true
				return &postgres.PostgresqlStatusList{Items: []postgres.PostgresqlStatus{primary}}
			}

			It("leaves the restart to the instance manager without windows", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, nil, false)

				restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, waitingPrimary(ctx))

				Expect(err).ToNot(HaveOccurred())
				Expect(restarted).To(BeFalse())
				Expect(podExists(ctx, primaryName)).To(BeTrue())
				Expect(storedCluster(ctx).Status.LastUpdateTimestamp).To(BeNil())
			})

			It("waits for a window", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)

				restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, waitingPrimary(ctx))

				Expect(err).To(MatchError(errRolloutPostponed))
				Expect(restarted).To(BeFalse())
				Expect(podExists(ctx, primaryName)).To(BeTrue())
			})

			It("restarts the primary inside a window", func(ctx SpecContext) {
				cluster := createCluster(ctx, 1, openMaintenanceWindow(), false)

				restarted, err := reconciler.rolloutRequiredInstances(ctx, cluster, waitingPrimary(ctx))

				Expect(err).ToNot(HaveOccurred())
				Expect(restarted).To(BeTrue())
				Expect(storedCluster(ctx).Status.LastUpdateTimestamp).ToNot(BeNil())
			})
		})
	})

	Context("handleRollingUpdate", func() {
		postponedCondition := func(ctx context.Context) *metav1.Condition {
			GinkgoHelper()
			return meta.FindStatusCondition(
				storedCluster(ctx).Status.Conditions, string(apiv1.ConditionUpdatePostponed))
		}

		It("reports the window a rollout waits for, and lets the reconciliation go on", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)

			result, err := reconciler.handleRollingUpdate(ctx, cluster, *outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			condition := postponedCondition(ctx)
			Expect(condition).ToNot(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Message).To(ContainSubstring(
				cluster.GetNextUpdateTime(time.Now()).UTC().Format(time.RFC3339)))
			Expect(storedCluster(ctx).Status.Phase).To(Equal(apiv1.PhaseHealthy))
			Expect(podExists(ctx, primaryName)).To(BeTrue())
		})

		It("removes the report when the rollout starts", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, openMaintenanceWindow(), false)
			Expect(status.PatchWithOptimisticLock(ctx, k8sClient, cluster,
				status.SetUpdatePostponedCondition(true, time.Now()))).To(Succeed())
			Expect(postponedCondition(ctx)).ToNot(BeNil())

			_, err := reconciler.handleRollingUpdate(ctx, cluster, *outdatedPrimary(ctx))

			Expect(err).To(MatchError(ErrNextLoop))
			Expect(postponedCondition(ctx)).To(BeNil())
			Expect(podExists(ctx, primaryName)).To(BeFalse())
			Expect(meta.IsStatusConditionTrue(
				storedCluster(ctx).Status.Conditions, string(apiv1.ConditionUpdateInProgress))).To(BeTrue())
		})

		It("keeps the update in progress while an instance is delayed by the operator", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), true)
			Expect(slotIsFree()).To(BeTrue())

			_, err := reconciler.handleRollingUpdate(ctx, cluster, *outdatedPrimary(ctx))

			Expect(err).ToNot(HaveOccurred())
			Expect(podExists(ctx, primaryName)).To(BeTrue())
			Expect(meta.IsStatusConditionTrue(
				storedCluster(ctx).Status.Conditions, string(apiv1.ConditionUpdateInProgress))).To(BeTrue())
		})

		It("ends the update in progress when no instance is left to roll out", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), true)
			// A fenced primary is never rolled out
			podList := outdatedPrimary(ctx)
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + primaryName + `"]`}

			result, err := reconciler.handleRollingUpdate(ctx, cluster, *podList)

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(meta.FindStatusCondition(
				storedCluster(ctx).Status.Conditions, string(apiv1.ConditionUpdateInProgress))).To(BeNil())
		})

		It("removes the report when no instance needs a rollout anymore", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
			Expect(status.PatchWithOptimisticLock(ctx, k8sClient, cluster,
				status.SetUpdatePostponedCondition(true, time.Now()))).To(Succeed())
			// A fenced primary is never rolled out
			podList := outdatedPrimary(ctx)
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + primaryName + `"]`}

			result, err := reconciler.handleRollingUpdate(ctx, cluster, *podList)

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(postponedCondition(ctx)).To(BeNil())
		})

		It("reports a major version upgrade waiting for a window", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
			cluster.Spec.ImageName = "postgres:17.2"
			cluster.Status.PGDataImageInfo = &apiv1.ImageInfo{Image: "postgres:16.1", MajorVersion: 16}
			// The instance runs the image in the status: nothing to roll out
			podList := &postgres.PostgresqlStatusList{
				Items: []postgres.PostgresqlStatus{instanceStatus(ctx, primaryName, "postgres:16.1")},
			}
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + primaryName + `"]`}

			_, err := reconciler.handleRollingUpdate(ctx, cluster, *podList)

			Expect(err).ToNot(HaveOccurred())
			Expect(postponedCondition(ctx)).ToNot(BeNil())
		})

		It("reports an image of the same major version waiting for a window", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
			cluster.Spec.ImageName = "postgres:16.4"
			cluster.Status.PGDataImageInfo = &apiv1.ImageInfo{Image: "postgres:16.1", MajorVersion: 16}
			// The instance runs the image in the status: nothing to roll out
			podList := &postgres.PostgresqlStatusList{
				Items: []postgres.PostgresqlStatus{instanceStatus(ctx, primaryName, "postgres:16.1")},
			}
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + primaryName + `"]`}

			_, err := reconciler.handleRollingUpdate(ctx, cluster, *podList)

			Expect(err).ToNot(HaveOccurred())
			Expect(postponedCondition(ctx)).ToNot(BeNil())
		})

		It("reports nothing for a major version upgrade that has its image", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
			cluster.Spec.ImageName = "postgres:17.2"
			cluster.Status.Image = "postgres:17.2"
			cluster.Status.PGDataImageInfo = &apiv1.ImageInfo{Image: "postgres:16.1", MajorVersion: 16}
			podList := &postgres.PostgresqlStatusList{
				Items: []postgres.PostgresqlStatus{instanceStatus(ctx, primaryName, "postgres:16.1")},
			}
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + primaryName + `"]`}

			_, err := reconciler.handleRollingUpdate(ctx, cluster, *podList)

			Expect(err).ToNot(HaveOccurred())
			Expect(postponedCondition(ctx)).To(BeNil())
		})

		It("does not requeue every second while the restart for decreased parameters waits", func(ctx SpecContext) {
			cluster := createCluster(ctx, 1, closedMaintenanceWindow(), false)
			primary := instanceStatus(ctx, primaryName, "postgres:16.0")
			primary.PendingRestart = true
			primary.PendingRestartForDecrease = true

			result, err := reconciler.handleRollingUpdate(ctx, cluster,
				postgres.PostgresqlStatusList{Items: []postgres.PostgresqlStatus{primary}})

			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(postponedCondition(ctx)).ToNot(BeNil())
		})
	})
})

var _ = Describe("requeueAtNextUpdate", func() {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) // a Wednesday
	saturday := []apiv1.MaintenanceWindow{{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "08:00"}}
	untilSaturday := 64 * time.Hour

	DescribeTable("the reconciliation at the start of the next window",
		func(windows []apiv1.MaintenanceWindow, now time.Time, requested, expected time.Duration) {
			cluster := &apiv1.Cluster{Spec: apiv1.ClusterSpec{MaintenanceWindows: windows}}
			result := requeueAtNextUpdate(cluster, now, ctrl.Result{RequeueAfter: requested})
			Expect(result.RequeueAfter).To(Equal(expected))
		},
		Entry("is not requested without windows", nil, now, time.Duration(0), time.Duration(0)),
		Entry("is requested when nothing else is", saturday, now, time.Duration(0), untilSaturday),
		Entry("replaces a later one", saturday, now, 100*time.Hour, untilSaturday),
		Entry("leaves an earlier one", saturday, now, 5*time.Second, 5*time.Second),
		Entry("is not requested while a window allows an update to start",
			saturday, now.Add(untilSaturday+time.Hour), time.Duration(0), time.Duration(0)),
		Entry("is requested for the following window during the reserved time",
			saturday, now.Add(untilSaturday+4*time.Hour), time.Duration(0), 7*24*time.Hour-4*time.Hour),
	)
})

var _ = Describe("major version upgrade with maintenance windows", func() {
	newCluster := func(image string, windows []apiv1.MaintenanceWindow, phase string) *apiv1.Cluster {
		return &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{ImageName: image, MaintenanceWindows: windows},
			Status: apiv1.ClusterStatus{
				Phase:           phase,
				Image:           "postgres:16.2",
				PGDataImageInfo: &apiv1.ImageInfo{Image: "postgres:16.2", MajorVersion: 16},
			},
		}
	}

	It("keeps the current image outside of the windows", func(ctx SpecContext) {
		cluster := newCluster("postgres:17.2", closedMaintenanceWindow(), apiv1.PhaseHealthy)
		r := newFakeReconcilerFor(cluster, nil)

		result, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(BeNil())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
		Expect(cluster.Status.LastUpdateTimestamp).To(BeNil())
	})

	It("keeps the current image in the reserved time of a window", func(ctx SpecContext) {
		cluster := newCluster("postgres:17.2", endingMaintenanceWindow(), apiv1.PhaseHealthy)
		status.SetUpdateInProgressCondition(true)(cluster)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
	})

	It("keeps the current image inside a window while the cluster is not healthy", func(ctx SpecContext) {
		cluster := newCluster("postgres:17.2", openMaintenanceWindow(), apiv1.PhaseFailOver)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
	})

	It("takes the new image inside a window, recording when and removing the report", func(ctx SpecContext) {
		cluster := newCluster("postgres:17.2", openMaintenanceWindow(), apiv1.PhaseHealthy)
		status.SetUpdatePostponedCondition(true, time.Now())(cluster)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:17.2"))
		Expect(cluster.Status.PGDataImageInfo.Image).To(Equal("postgres:16.2"))
		Expect(cluster.Status.LastUpdateTimestamp).ToNot(BeNil())
		Expect(meta.FindStatusCondition(
			cluster.Status.Conditions, string(apiv1.ConditionUpdatePostponed))).To(BeNil())
	})

	It("takes the new image at once without windows, healthy or not, recording when", func(ctx SpecContext) {
		cluster := newCluster("postgres:17.2", nil, apiv1.PhaseFailOver)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:17.2"))
		Expect(cluster.Status.LastUpdateTimestamp).ToNot(BeNil())
	})

	It("keeps the current image of the same major version outside of the windows", func(ctx SpecContext) {
		cluster := newCluster("postgres:16.4", closedMaintenanceWindow(), apiv1.PhaseHealthy)
		r := newFakeReconcilerFor(cluster, nil)

		result, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(BeNil())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
		Expect(cluster.Status.PGDataImageInfo.Image).To(Equal("postgres:16.2"))
		Expect(cluster.Status.LastUpdateTimestamp).To(BeNil())
	})

	It("keeps the current image of the same major version in the reserved time", func(ctx SpecContext) {
		cluster := newCluster("postgres:16.4", endingMaintenanceWindow(), apiv1.PhaseHealthy)
		status.SetUpdateInProgressCondition(true)(cluster)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
	})

	It("keeps the current extension images outside of the windows", func(ctx SpecContext) {
		cluster := newCluster("postgres:16.2", closedMaintenanceWindow(), apiv1.PhaseHealthy)
		cluster.Spec.PostgresConfiguration.Extensions = []apiv1.ExtensionConfiguration{{
			Name:              "foo",
			ImageVolumeSource: corev1.ImageVolumeSource{Reference: "foo:1"},
		}}
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.PGDataImageInfo.Extensions).To(BeEmpty())
	})

	It("takes inside a window an image of the same major version, starting the update", func(ctx SpecContext) {
		cluster := newCluster("postgres:16.4", openMaintenanceWindow(), apiv1.PhaseFailOver)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.4"))
		Expect(cluster.Status.PGDataImageInfo.Image).To(Equal("postgres:16.4"))
		Expect(cluster.Status.LastUpdateTimestamp).ToNot(BeNil())
		Expect(meta.IsStatusConditionTrue(
			cluster.Status.Conditions, string(apiv1.ConditionUpdateInProgress))).To(BeTrue())
	})

	It("takes at once without windows an image of the same major version", func(ctx SpecContext) {
		cluster := newCluster("postgres:16.4", nil, apiv1.PhaseHealthy)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.4"))
	})

	It("refuses a major version downgrade without waiting for a window", func(ctx SpecContext) {
		cluster := newCluster("postgres:15.2", closedMaintenanceWindow(), apiv1.PhaseHealthy)
		r := newFakeReconcilerFor(cluster, nil)

		_, err := r.reconcileImage(ctx, cluster)

		Expect(err).To(HaveOccurred())
		Expect(cluster.Status.Image).To(Equal("postgres:16.2"))
	})
})
