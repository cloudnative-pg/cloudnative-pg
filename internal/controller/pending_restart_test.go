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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	rolloutManager "github.com/cloudnative-pg/cloudnative-pg/internal/controller/rollout"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Rollout approval", func() {
	const (
		namespace   = "supervised-restart-test"
		clusterName = "test-cluster"
		primaryName = "test-cluster-1"
	)

	var (
		reconciler *ClusterReconciler
		rm         *rolloutManager.Manager
		k8sClient  k8client.Client
		pendingAt  time.Time
	)

	BeforeEach(func() {
		scheme := schemeBuilder.BuildWithAllKnownScheme()
		k8sClient = fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&apiv1.Cluster{}).
			Build()
		Expect(k8sClient.Create(context.Background(), &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		})).To(Succeed())

		// A large cluster delay lets us detect the consumption of the slot
		rm = rolloutManager.New(time.Hour, 0)
		reconciler = &ClusterReconciler{
			Client:         k8sClient,
			Scheme:         scheme,
			Recorder:       record.NewFakeRecorder(120),
			rolloutManager: rm,
		}
		configuration.Current = configuration.NewConfiguration()

		pendingAt = time.Now().Add(-time.Hour).Truncate(time.Second)
	})

	createCluster := func(
		ctx context.Context,
		approval apiv1.RolloutApproval,
		conditions ...metav1.Condition,
	) *apiv1.Cluster {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName,
				Namespace: namespace,
				// The Pods built by these tests have no recorded PodSpec: this
				// keeps the legacy PodSpec checks, which don't matter here, out
				Annotations: map[string]string{utils.ReconcilePodSpecAnnotationName: "disabled"},
			},
			Spec: apiv1.ClusterSpec{
				Instances:            1,
				ImageName:            "postgres:16.0",
				RolloutStrategy:      &apiv1.RolloutStrategy{Approval: approval},
				PrimaryUpdateMethod:  apiv1.PrimaryUpdateMethodRestart,
				StorageConfiguration: apiv1.StorageConfiguration{Size: "1Gi"},
			},
		}
		cluster.SetDefaults()
		cluster.Status.CurrentPrimary = primaryName
		cluster.Status.Image = "postgres:16.1"
		cluster.Status.Instances = 1
		cluster.Status.Conditions = conditions
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
		Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())
		return cluster
	}

	pendingCondition := func() metav1.Condition {
		return metav1.Condition{
			Type:               string(apiv1.ConditionPendingRestart),
			Status:             metav1.ConditionTrue,
			Reason:             string(apiv1.ConditionReasonPodRolloutRequired),
			Message:            "an old message",
			LastTransitionTime: metav1.NewTime(pendingAt),
		}
	}

	authorize := func(ctx context.Context, cluster *apiv1.Cluster, at time.Time) {
		cluster.Annotations[utils.RestartAuthorizedAtAnnotationName] = at.Format(time.RFC3339)
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())
	}

	// A pod, using the image of the cluster only when upToDate is true
	instanceStatus := func(
		cluster *apiv1.Cluster,
		name string,
		isPrimary bool,
		upToDate bool,
	) postgres.PostgresqlStatus {
		image := "postgres:16.0"
		if upToDate {
			image = cluster.Status.Image
		}
		return postgres.PostgresqlStatus{
			Pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:        name,
					Namespace:   namespace,
					Annotations: map[string]string{utils.ClusterSerialAnnotationName: "1"},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "postgres", Image: image}},
					Volumes: []corev1.Volume{{
						Name: "pgdata",
						VolumeSource: corev1.VolumeSource{
							PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name},
						},
					}},
				},
			},
			IsPrimary:      isPrimary,
			IsPodReady:     true,
			ExecutableHash: "test_hash",
		}
	}

	primaryStatus := func(cluster *apiv1.Cluster, upToDate bool) postgres.PostgresqlStatus {
		return instanceStatus(cluster, primaryName, true, upToDate)
	}

	podList := func(items ...postgres.PostgresqlStatus) *postgres.PostgresqlStatusList {
		return &postgres.PostgresqlStatusList{Items: items}
	}

	getCluster := func(ctx context.Context) *apiv1.Cluster {
		var cluster apiv1.Cluster
		Expect(k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: clusterName}, &cluster)).To(Succeed())
		return &cluster
	}

	podExists := func(ctx context.Context) bool {
		var pod corev1.Pod
		err := k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: primaryName}, &pod)
		if apierrs.IsNotFound(err) {
			return false
		}
		Expect(err).ToNot(HaveOccurred())
		return true
	}

	slotIsFree := func() bool {
		return rm.CoordinateRollout(k8client.ObjectKey{Namespace: namespace, Name: "other"}, "other-1").RolloutAllowed
	}

	It("rolls out as usual and reports nothing when approval is not required", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalNotRequired)
		status := primaryStatus(cluster, false)
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(podExists(ctx)).To(BeFalse())
		Expect(slotIsFree()).To(BeFalse())
		Expect(meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))).To(BeNil())
	})

	It("removes a stale condition when approval is not required", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalNotRequired, pendingCondition())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster,
			podList(primaryStatus(cluster, true)))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))).To(BeNil())
	})

	It("waits for the authorization and reports what is pending", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
		status := primaryStatus(cluster, false)
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())

		Expect(podExists(ctx)).To(BeTrue(), "the Pod must not be touched")
		Expect(slotIsFree()).To(BeTrue(), "the rollout slot must not be consumed")

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		Expect(condition.Reason).To(Equal(string(apiv1.ConditionReasonPodRolloutRequired)))
		Expect(condition.Message).To(ContainSubstring("postgres:16.0 -> postgres:16.1"))
	})

	It("reports a restart of PostgreSQL apart from a rollout", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
		status := primaryStatus(cluster, true)
		status.PendingRestart = true

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Reason).To(Equal(string(apiv1.ConditionReasonPostgresRestartRequired)))
	})

	It("reports the restart of the primary done by the instance manager", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
		status := primaryStatus(cluster, true)
		status.PendingRestart = true
		status.PendingRestartForDecrease = true

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		Expect(condition.Message).To(ContainSubstring("decrease of the hot standby sensitive parameters"))
	})

	It("restarts the primary in-place for a decrease of parameters once authorized", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		authorize(ctx, cluster, pendingAt)
		status := primaryStatus(cluster, true)
		status.PendingRestart = true
		status.PendingRestartForDecrease = true

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(getCluster(ctx).Status.Phase).To(Equal(apiv1.PhaseInplacePrimaryRestart))
		Expect(slotIsFree()).To(BeTrue(), "an in-place restart takes no rollout slot")
	})

	It("does not restart the primary for a decrease of parameters until authorized", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		status := primaryStatus(cluster, true)
		status.PendingRestart = true
		status.PendingRestartForDecrease = true

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(getCluster(ctx).Status.Phase).ToNot(Equal(apiv1.PhaseInplacePrimaryRestart))
	})

	It("restarts the primary in-place for a decrease of parameters when the user explicitly requests it",
		func(ctx SpecContext) {
			const restartedAt = "2026-12-16T10:00:00Z"
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
			cluster.Annotations[utils.ClusterRestartAnnotationName] = restartedAt
			Expect(k8sClient.Update(ctx, cluster)).To(Succeed())
			status := primaryStatus(cluster, true)
			status.PendingRestart = true
			status.PendingRestartForDecrease = true
			Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(getCluster(ctx).Status.Phase).To(Equal(apiv1.PhaseInplacePrimaryRestart))

			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: primaryName}, &pod)).To(Succeed())
			Expect(pod.Annotations).To(HaveKeyWithValue(utils.ClusterRestartAnnotationName, restartedAt))
		})

	It("leaves the decrease of parameters to the instance manager when approval is not required", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalNotRequired)
		status := primaryStatus(cluster, true)
		status.PendingRestart = true
		status.PendingRestartForDecrease = true

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(getCluster(ctx).Status.Phase).ToNot(Equal(apiv1.PhaseInplacePrimaryRestart))
	})

	Context("with the BeforePrimary approval", func() {
		const replicaName = "test-cluster-2"

		replicaExists := func(ctx context.Context) bool {
			var pod corev1.Pod
			err := k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: replicaName}, &pod)
			if apierrs.IsNotFound(err) {
				return false
			}
			Expect(err).ToNot(HaveOccurred())
			return true
		}

		It("rolls out a replica without waiting for the authorization", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforePrimary)
			primary := primaryStatus(cluster, false)
			replica := instanceStatus(cluster, replicaName, false, false)
			Expect(k8sClient.Create(ctx, primary.Pod.DeepCopy())).To(Succeed())
			Expect(k8sClient.Create(ctx, replica.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(replicaExists(ctx)).To(BeFalse())
			Expect(podExists(ctx)).To(BeTrue(), "the primary must not be touched")
		})

		It("holds the replica back with the BeforeRollout approval", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
			primary := primaryStatus(cluster, false)
			replica := instanceStatus(cluster, replicaName, false, false)
			Expect(k8sClient.Create(ctx, primary.Pod.DeepCopy())).To(Succeed())
			Expect(k8sClient.Create(ctx, replica.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(replicaExists(ctx)).To(BeTrue())
			Expect(podExists(ctx)).To(BeTrue())
		})

		It("waits for the authorization before rolling out the primary", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforePrimary)
			primary := primaryStatus(cluster, false)
			replica := instanceStatus(cluster, replicaName, false, true)
			Expect(k8sClient.Create(ctx, primary.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(podExists(ctx)).To(BeTrue(), "the Pod must not be touched")
			Expect(slotIsFree()).To(BeTrue(), "the rollout slot must not be consumed")

			condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
				string(apiv1.ConditionPendingRestart))
			Expect(condition).ToNot(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Message).To(ContainSubstring("postgres:16.0 -> postgres:16.1"))
		})

		It("does not report the rollout of a replica as pending", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforePrimary)
			primary := primaryStatus(cluster, true)
			replica := instanceStatus(cluster, replicaName, false, false)
			Expect(k8sClient.Create(ctx, replica.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
				string(apiv1.ConditionPendingRestart))).To(BeNil())
		})

		It("rolls out the primary once authorized", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforePrimary, pendingCondition())
			authorize(ctx, cluster, pendingAt)
			primary := primaryStatus(cluster, false)
			replica := instanceStatus(cluster, replicaName, false, true)
			Expect(k8sClient.Create(ctx, primary.Pod.DeepCopy())).To(Succeed())

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(podExists(ctx)).To(BeFalse())
		})

		It("restarts the primary in-place for a decrease of parameters only once authorized", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforePrimary, pendingCondition())
			primary := primaryStatus(cluster, true)
			primary.PendingRestart = true
			primary.PendingRestartForDecrease = true

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeFalse())

			cluster = getCluster(ctx)
			authorize(ctx, cluster, pendingAt)
			done, err = reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(getCluster(ctx).Status.Phase).To(Equal(apiv1.PhaseInplacePrimaryRestart))
		})
	})

	It("rolls out once authorized", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		authorize(ctx, cluster, pendingAt)
		status := primaryStatus(cluster, false)
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(podExists(ctx)).To(BeFalse())
		Expect(slotIsFree()).To(BeFalse())
	})

	It("keeps waiting when the authorization is older than the pending restart", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		authorize(ctx, cluster, pendingAt.Add(-time.Minute))
		status := primaryStatus(cluster, false)
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())
		Expect(podExists(ctx)).To(BeTrue())
	})

	It("never gates the rollout replacing the instance manager", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
		status := primaryStatus(cluster, true)
		// An instance manager too old to report its executable hash
		status.ExecutableHash = ""
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(podExists(ctx)).To(BeFalse())
	})

	It("never gates a restart explicitly requested by the user", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
		cluster.Annotations[utils.ClusterRestartAnnotationName] = "2026-12-16T10:00:00Z"
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())

		// The image of the Pod is outdated too: the restart has to proceed
		// whichever of the two reasons the rollout is reported for
		status := primaryStatus(cluster, false)
		Expect(k8sClient.Create(ctx, status.Pod.DeepCopy())).To(Succeed())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(podExists(ctx)).To(BeFalse())
	})

	It("keeps the authorization through the restart of the primary after a decrease of parameters",
		func(ctx SpecContext) {
			const replicaName = "test-cluster-2"

			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
			authorize(ctx, cluster, pendingAt)

			// The primary has been restarted, and the replica has not yet
			// received the new value of the parameter from it: it reports the
			// decrease, but it doesn't ask for the restart yet
			primary := primaryStatus(cluster, true)
			replica := instanceStatus(cluster, replicaName, false, true)
			replica.PendingRestartForDecrease = true

			done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeFalse())

			condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
				string(apiv1.ConditionPendingRestart))
			Expect(condition).ToNot(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.LastTransitionTime.Time).To(BeTemporally("==", pendingAt))

			// The replica now asks for the restart, which is still authorized
			replica.PendingRestart = true
			Expect(k8sClient.Create(ctx, replica.Pod.DeepCopy())).To(Succeed())

			done, err = reconciler.rolloutRequiredInstances(ctx, cluster, podList(primary, replica))
			Expect(err).ToNot(HaveOccurred())
			Expect(done).To(BeTrue())

			var pod corev1.Pod
			err = k8sClient.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: replicaName}, &pod)
			Expect(apierrs.IsNotFound(err)).To(BeTrue(), "the replica must have been rolled out")
		})

	It("clears the condition when nothing is pending", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster,
			podList(primaryStatus(cluster, true)))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Reason).To(Equal(string(apiv1.ConditionReasonNoRestartPending)))
	})

	It("always reports the condition when approval is required", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)

		_, err := reconciler.rolloutRequiredInstances(ctx, cluster,
			podList(primaryStatus(cluster, true)))
		Expect(err).ToNot(HaveOccurred())

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
	})

	It("keeps the condition, and its time, while an instance is not ready", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		status := primaryStatus(cluster, true)
		status.IsPodReady = false

		done, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
		Expect(err).ToNot(HaveOccurred())
		Expect(done).To(BeFalse())

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		Expect(condition.LastTransitionTime.Time).To(BeTemporally("==", pendingAt))
	})

	It("does not move the transition time while the restart stays pending", func(ctx SpecContext) {
		cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout, pendingCondition())
		status := primaryStatus(cluster, false)

		for range 2 {
			_, err := reconciler.rolloutRequiredInstances(ctx, cluster, podList(status))
			Expect(err).ToNot(HaveOccurred())
		}

		condition := meta.FindStatusCondition(getCluster(ctx).Status.Conditions,
			string(apiv1.ConditionPendingRestart))
		Expect(condition).ToNot(BeNil())
		Expect(condition.LastTransitionTime.Time).To(BeTemporally("==", pendingAt))
		Expect(condition.Message).ToNot(Equal("an old message"))
	})

	Describe("waiting for the replicas after a decrease of parameters", func() {
		const replicaName = "test-cluster-2"

		It("looks again when the primary has restarted and a replica does not ask for a restart yet",
			func(ctx SpecContext) {
				cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
				replica := instanceStatus(cluster, replicaName, false, true)
				replica.PendingRestartForDecrease = true

				Expect(areReplicasWaitingForPrimaryRestart(cluster,
					podList(primaryStatus(cluster, true), replica))).To(BeTrue())
			})

		It("does not look again while the primary waits for the authorization", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
			primary := primaryStatus(cluster, true)
			primary.PendingRestart = true
			primary.PendingRestartForDecrease = true
			replica := instanceStatus(cluster, replicaName, false, true)
			replica.PendingRestartForDecrease = true

			Expect(areReplicasWaitingForPrimaryRestart(cluster, podList(primary, replica))).To(BeFalse())
		})

		It("does not look again when the replica asks for its restart", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)
			replica := instanceStatus(cluster, replicaName, false, true)
			replica.PendingRestart = true
			replica.PendingRestartForDecrease = true

			Expect(areReplicasWaitingForPrimaryRestart(cluster,
				podList(primaryStatus(cluster, true), replica))).To(BeFalse())
		})

		It("does not look again when nothing is waiting", func(ctx SpecContext) {
			cluster := createCluster(ctx, apiv1.RolloutApprovalBeforeRollout)

			Expect(areReplicasWaitingForPrimaryRestart(cluster,
				podList(primaryStatus(cluster, true), instanceStatus(cluster, replicaName, false, true)))).To(BeFalse())
		})
	})
})
