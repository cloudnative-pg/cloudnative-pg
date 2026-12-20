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
	"errors"
	"time"

	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	webhookv1 "github.com/cloudnative-pg/cloudnative-pg/internal/webhook/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/client/remote"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("backup reconciliation disabled", func() {
	var env *testingEnvironment
	BeforeEach(func() {
		env = buildTestEnvironment()
	})

	It("skips reconciliation when the annotation is set", func(ctx context.Context) {
		ns := newFakeNamespace(env.client)

		// The backup points to a non-existent cluster on purpose: if the
		// reconciliation-disabled check is bypassed, getCluster will set the
		// backup status to Pending and return RequeueAfter=30s, making the
		// assertions below fail.
		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "backup-disabled",
				Namespace: ns,
				Annotations: map[string]string{
					utils.ReconciliationLoopAnnotationName: "disabled",
				},
			},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: "non-existent-cluster"},
				Method:  apiv1.BackupMethodBarmanObjectStore,
			},
		}
		Expect(env.client.Create(ctx, backup)).To(Succeed())

		result, err := env.backupReconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: client.ObjectKeyFromObject(backup),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))

		// Verify the backup status was not modified (no Pending phase set)
		var stored apiv1.Backup
		Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
		Expect(stored.Status.Phase).To(BeEmpty())
	})
})

var _ = Describe("backup taken with the native Barman Cloud support", func() {
	var env *testingEnvironment
	BeforeEach(func() {
		env = buildTestEnvironment()
		env.backupReconciler.admission = webhookv1.NewBackupAdmissionGuard()
	})

	It("is left as completed, even if its method is now rejected", func(ctx context.Context) {
		ns := newFakeNamespace(env.client)

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "backup-completed", Namespace: ns},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: "cluster-example"},
				Method:  apiv1.BackupMethodBarmanObjectStore,
			},
			Status: apiv1.BackupStatus{
				Phase: apiv1.BackupPhaseCompleted,
			},
		}
		Expect(env.client.Create(ctx, backup)).To(Succeed())

		result, err := env.backupReconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: client.ObjectKeyFromObject(backup),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))

		var stored apiv1.Backup
		Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
		Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted))
	})
})

var _ = Describe("backup_controller barmanObjectStore unit tests", func() {
	var env *testingEnvironment
	BeforeEach(func() {
		env = buildTestEnvironment()
	})

	Context("isValidBackupRunning works correctly", func() {
		const (
			clusterPrimary = "cluster-example-1"
			containerID    = "container-id"
		)

		var cluster *apiv1.Cluster
		var backup *apiv1.Backup
		var pod *corev1.Pod

		BeforeEach(func(ctx context.Context) {
			namespace := newFakeNamespace(env.client)

			cluster = &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cluster-example",
					Namespace: namespace,
				},
				Status: apiv1.ClusterStatus{
					TargetPrimary: clusterPrimary,
				},
			}
			err := env.backupReconciler.Create(ctx, cluster)
			Expect(err).ToNot(HaveOccurred())

			backup = &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      cluster.Name,
					Namespace: cluster.Namespace,
				},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{
						Name: cluster.Name,
					},
				},
				Status: apiv1.BackupStatus{
					Phase: apiv1.BackupPhaseRunning,
					InstanceID: &apiv1.InstanceID{
						PodName:     clusterPrimary,
						ContainerID: containerID,
					},
				},
			}
			err = env.backupReconciler.Create(ctx, backup)
			Expect(err).ToNot(HaveOccurred())

			pod = &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      clusterPrimary,
					Namespace: cluster.Namespace,
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "postgres",
							Image: "postgres",
						},
					},
				},
			}
			err = env.backupReconciler.Create(ctx, pod)
			Expect(err).ToNot(HaveOccurred())

			pod.Status = corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{
						Name:        "postgres",
						ContainerID: containerID,
					},
				},
			}
			err = env.backupReconciler.Status().Update(ctx, pod)
			Expect(err).ToNot(HaveOccurred())
		})

		It("returning true when a backup is in running phase (primary)", func(ctx context.Context) {
			backup.Spec.Target = apiv1.BackupTargetPrimary
			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeTrue())
		})

		It("returning true when a backup is in running phase (standby)", func(ctx context.Context) {
			backup.Spec.Target = apiv1.BackupTargetStandby
			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeTrue())
		})

		It("returning false when a backup has no Phase or InstanceID", func(ctx context.Context) {
			backup.Status.Phase = ""
			backup.Status.InstanceID = nil
			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeFalse())
		})

		It("returning false if the elected backup pod is inactive", func(ctx context.Context) {
			pod.Status.Phase = corev1.PodFailed
			err := env.backupReconciler.Status().Update(ctx, pod)
			Expect(err).NotTo(HaveOccurred())

			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeFalse())
		})

		It("returning false if the elected backup pod has been restarted", func(ctx context.Context) {
			backup.Status.InstanceID.ContainerID = containerID + "-new"
			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeFalse())
		})

		It("returning an error when the backup target is wrong", func(ctx context.Context) {
			backup.Spec.Target = "fakeTarget"
			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).To(HaveOccurred())
			Expect(res).To(BeFalse())
		})

		It("failing the backup when the instance manager was restarted during it", func(ctx context.Context) {
			backup.Spec.Method = apiv1.BackupMethodPlugin
			backup.Status.Phase = apiv1.BackupPhaseStarted
			backup.Status.InstanceID.SessionID = "session-before-restart"
			env.backupReconciler.instanceStatusClient = &fakeInstanceStatusClient{
				sessionID: "session-after-restart",
			}

			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).To(HaveOccurred())
			Expect(res).To(BeFalse())

			var stored apiv1.Backup
			Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
			Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseFailed))
		})

		It("considering the backup running when the instance manager session is unchanged", func(ctx context.Context) {
			backup.Spec.Method = apiv1.BackupMethodPlugin
			backup.Status.InstanceID.SessionID = "session-stable"
			env.backupReconciler.instanceStatusClient = &fakeInstanceStatusClient{
				sessionID: "session-stable",
			}

			res, err := env.backupReconciler.isValidBackupRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).To(BeTrue())
		})
	})
})

// fakeInstanceStatusClient reports a fixed instance manager session ID for
// every queried pod. The other InstanceClient methods are inherited from the
// embedded nil interface and panic if called.
type fakeInstanceStatusClient struct {
	remote.InstanceClient
	sessionID string
}

func (f *fakeInstanceStatusClient) GetStatusFromInstances(
	_ context.Context,
	pods corev1.PodList,
) postgres.PostgresqlStatusList {
	items := make([]postgres.PostgresqlStatus, 0, len(pods.Items))
	for i := range pods.Items {
		items = append(items, postgres.PostgresqlStatus{
			Pod:       &pods.Items[i],
			SessionID: f.sessionID,
		})
	}
	return postgres.PostgresqlStatusList{Items: items}
}

var _ = Describe("getBackupTargetPod supervised image update", func() {
	var env *testingEnvironment
	BeforeEach(func() {
		env = buildTestEnvironment()
		env.backupReconciler.instanceStatusClient = &fakeInstanceStatusClient{}
	})

	It("allows backup from primary with old minor image when cluster is mid-minor-update", func(ctx context.Context) {
		namespace := newFakeNamespace(env.client)

		oldImage := "postgres:16.1"
		newImage := "postgres:16.2"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example",
				Namespace: namespace,
			},
			Status: apiv1.ClusterStatus{
				TargetPrimary: "cluster-example-1",
				Image:         newImage,
				PGDataImageInfo: &apiv1.ImageInfo{
					// Minor update: PGDataImageInfo and Image are updated together to newImage
					Image:        newImage,
					MajorVersion: 16,
				},
			},
		}
		Expect(env.backupReconciler.Create(ctx, cluster)).To(Succeed())
		Expect(env.backupReconciler.Status().Update(ctx, cluster)).To(Succeed())

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "backup-example",
				Namespace: namespace,
			},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
				Target:  apiv1.BackupTargetPrimary,
			},
		}
		Expect(env.backupReconciler.Create(ctx, backup)).To(Succeed())

		// Primary pod still runs the old minor image (supervised update not yet applied)
		primaryPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example-1",
				Namespace: namespace,
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "postgres", Image: oldImage},
				},
			},
		}
		Expect(env.backupReconciler.Create(ctx, primaryPod)).To(Succeed())

		// Minor image mismatch must not block backup: same major version, data format compatible
		podStatus, err := env.backupReconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(podStatus).ToNot(BeNil())
		Expect(podStatus.Pod.Name).To(Equal("cluster-example-1"))
	})

	It("blocks backup when a major-version upgrade is in progress", func(ctx context.Context) {
		namespace := newFakeNamespace(env.client)

		oldMajorImage := "postgres:16.6"
		newMajorImage := "postgres:17.0"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example",
				Namespace: namespace,
			},
			Status: apiv1.ClusterStatus{
				TargetPrimary: "cluster-example-1",
				Image:         newMajorImage,
				PGDataImageInfo: &apiv1.ImageInfo{
					// Major upgrade: PGDataImageInfo stays at old image until pg_upgrade completes
					Image:        oldMajorImage,
					MajorVersion: 16,
				},
			},
		}
		Expect(env.backupReconciler.Create(ctx, cluster)).To(Succeed())
		Expect(env.backupReconciler.Status().Update(ctx, cluster)).To(Succeed())

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "backup-example",
				Namespace: namespace,
			},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
				Target:  apiv1.BackupTargetPrimary,
			},
		}
		Expect(env.backupReconciler.Create(ctx, backup)).To(Succeed())

		primaryPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example-1",
				Namespace: namespace,
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "postgres", Image: oldMajorImage},
				},
			},
		}
		Expect(env.backupReconciler.Create(ctx, primaryPod)).To(Succeed())

		// Major version upgrade must block backup entirely
		_, err := env.backupReconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(errors.Is(err, ErrPrimaryImageNeedsUpdate)).To(BeTrue())
	})
})

var _ = Describe("backup_controller volumeSnapshot unit tests", func() {
	When("there's a running backup", func() {
		It("prevents concurrent backups", func() {
			backupList := apiv1.BackupList{
				Items: []apiv1.Backup{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-1",
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-2",
						},
						Status: apiv1.BackupStatus{
							Phase: apiv1.BackupPhaseRunning,
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-3",
						},
					},
				},
			}

			// The currently running backup can be executed
			Expect(backupList.CanExecuteBackup("backup-1")).To(BeFalse())
			Expect(backupList.CanExecuteBackup("backup-2")).To(BeTrue())
			Expect(backupList.CanExecuteBackup("backup-3")).To(BeFalse())
		})
	})

	When("there are no running backups", func() {
		It("prevents concurrent backups", func() {
			backupList := apiv1.BackupList{
				Items: []apiv1.Backup{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-1",
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-2",
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-3",
						},
					},
				},
			}

			// The currently running backup can be executed
			Expect(backupList.CanExecuteBackup("backup-1")).To(BeTrue())
			Expect(backupList.CanExecuteBackup("backup-2")).To(BeFalse())
			Expect(backupList.CanExecuteBackup("backup-3")).To(BeFalse())
		})
	})

	When("there are multiple running backups", func() {
		It("prevents concurrent backups", func() {
			// This could happen if there is a race condition, and in this case we use a
			// tie-breaker algorithm
			backupList := apiv1.BackupList{
				Items: []apiv1.Backup{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-1",
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-2",
						},
						Status: apiv1.BackupStatus{
							Phase: apiv1.BackupPhaseRunning,
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "backup-3",
						},
						Status: apiv1.BackupStatus{
							Phase: apiv1.BackupPhaseRunning,
						},
					},
				},
			}

			// The currently running backup can be executed
			Expect(backupList.CanExecuteBackup("backup-1")).To(BeFalse())
			Expect(backupList.CanExecuteBackup("backup-2")).To(BeTrue())
			Expect(backupList.CanExecuteBackup("backup-3")).To(BeFalse())
		})
	})
})

var _ = Describe("update snapshot backup metadata", func() {
	var (
		env           *testingEnvironment
		snapshots     volumesnapshotv1.VolumeSnapshotList
		cluster       *apiv1.Cluster
		now           = metav1.NewTime(time.Now().Local().Truncate(time.Second))
		oneHourAgo    = metav1.NewTime(now.Add(-1 * time.Hour))
		twoHoursAgo   = metav1.NewTime(now.Add(-2 * time.Hour))
		threeHoursAgo = metav1.NewTime(now.Add(-3 * time.Hour))
	)

	BeforeEach(func() {
		env = buildTestEnvironment()
		namespace := newFakeNamespace(env.client)
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example",
				Namespace: namespace,
			},
			Status: apiv1.ClusterStatus{
				TargetPrimary: "cluster-example-2",
			},
		}
		snapshots = volumesnapshotv1.VolumeSnapshotList{
			Items: []volumesnapshotv1.VolumeSnapshot{
				{ObjectMeta: metav1.ObjectMeta{
					Name:      "snapshot-0",
					Namespace: namespace,
					Annotations: map[string]string{
						utils.BackupEndTimeAnnotationName: threeHoursAgo.Format(time.RFC3339),
						utils.PvcRoleLabelName:            string(utils.PVCRolePgData),
					},
					Labels: map[string]string{
						utils.ClusterLabelName: "DIFFERENT-CLUSTER",
					},
				}},
				{ObjectMeta: metav1.ObjectMeta{
					Name:      "snapshot-01",
					Namespace: namespace,
					Annotations: map[string]string{
						utils.BackupEndTimeAnnotationName: threeHoursAgo.Format(time.RFC3339),
						utils.PvcRoleLabelName:            string(utils.PVCRolePgWal),
					},
					Labels: map[string]string{
						utils.ClusterLabelName: cluster.Name,
					},
				}},
				{ObjectMeta: metav1.ObjectMeta{
					Name:      "snapshot-1",
					Namespace: namespace,
					Annotations: map[string]string{
						utils.BackupEndTimeAnnotationName: twoHoursAgo.Format(time.RFC3339),
						utils.PvcRoleLabelName:            string(utils.PVCRolePgData),
					},
					Labels: map[string]string{
						utils.ClusterLabelName: cluster.Name,
					},
				}},
				{ObjectMeta: metav1.ObjectMeta{
					Name:      "snapshot-2",
					Namespace: namespace,
					Annotations: map[string]string{
						utils.BackupEndTimeAnnotationName: oneHourAgo.Format(time.RFC3339),
						utils.PvcRoleLabelName:            string(utils.PVCRolePgData),
					},
					Labels: map[string]string{
						utils.ClusterLabelName: cluster.Name,
					},
				}},
			},
		}
	})

	It("should update cluster with no metadata", func(ctx context.Context) {
		//nolint:staticcheck
		Expect(cluster.Status.FirstRecoverabilityPoint).To(BeEmpty())
		//nolint:staticcheck
		Expect(cluster.Status.FirstRecoverabilityPointByMethod).To(BeEmpty())
		//nolint:staticcheck
		Expect(cluster.Status.LastSuccessfulBackup).To(BeEmpty())
		//nolint:staticcheck
		Expect(cluster.Status.LastSuccessfulBackupByMethod).To(BeEmpty())
		fakeClient := fake.NewClientBuilder().WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			WithStatusSubresource(cluster).
			WithLists(&snapshots).Build()

		err := updateClusterWithSnapshotsBackupTimes(ctx, fakeClient, cluster.Namespace, cluster.Name)
		Expect(err).ToNot(HaveOccurred())

		var updatedCluster apiv1.Cluster
		err = fakeClient.Get(ctx, client.ObjectKey{
			Namespace: cluster.Namespace,
			Name:      cluster.Name,
		}, &updatedCluster)
		Expect(err).ToNot(HaveOccurred())
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPoint).To(Equal(twoHoursAgo.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod).
			ToNot(HaveKey(apiv1.BackupMethodBarmanObjectStore))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(twoHoursAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackup).To(Equal(oneHourAgo.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod).
			ToNot(HaveKey(apiv1.BackupMethodBarmanObjectStore))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(oneHourAgo))
	})

	It("should consider other methods when update the metadata", func(ctx context.Context) {
		//nolint:staticcheck
		cluster.Status.FirstRecoverabilityPoint = threeHoursAgo.Format(time.RFC3339)
		//nolint:staticcheck
		cluster.Status.FirstRecoverabilityPointByMethod = map[apiv1.BackupMethod]metav1.Time{
			apiv1.BackupMethodBarmanObjectStore: threeHoursAgo,
		}
		//nolint:staticcheck
		cluster.Status.LastSuccessfulBackup = now.Format(time.RFC3339)
		//nolint:staticcheck
		cluster.Status.LastSuccessfulBackupByMethod = map[apiv1.BackupMethod]metav1.Time{
			apiv1.BackupMethodBarmanObjectStore: now,
		}
		fakeClient := fake.NewClientBuilder().WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			WithStatusSubresource(cluster).
			WithLists(&snapshots).Build()

		err := updateClusterWithSnapshotsBackupTimes(ctx, fakeClient, cluster.Namespace, cluster.Name)
		Expect(err).ToNot(HaveOccurred())

		var updatedCluster apiv1.Cluster
		err = fakeClient.Get(ctx, client.ObjectKey{
			Namespace: cluster.Namespace,
			Name:      cluster.Name,
		}, &updatedCluster)
		Expect(err).ToNot(HaveOccurred())
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPoint).To(Equal(threeHoursAgo.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod[apiv1.BackupMethodBarmanObjectStore]).
			To(Equal(threeHoursAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(twoHoursAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackup).To(Equal(now.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod[apiv1.BackupMethodBarmanObjectStore]).
			To(Equal(now))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(oneHourAgo))
	})

	It("should override other method metadata when appropriate", func(ctx context.Context) {
		//nolint:staticcheck
		cluster.Status.FirstRecoverabilityPoint = oneHourAgo.Format(time.RFC3339)
		//nolint:staticcheck
		cluster.Status.FirstRecoverabilityPointByMethod = map[apiv1.BackupMethod]metav1.Time{
			apiv1.BackupMethodBarmanObjectStore: oneHourAgo,
			apiv1.BackupMethodVolumeSnapshot:    now,
		}
		//nolint:staticcheck
		cluster.Status.LastSuccessfulBackup = oneHourAgo.Format(time.RFC3339)
		//nolint:staticcheck
		cluster.Status.LastSuccessfulBackupByMethod = map[apiv1.BackupMethod]metav1.Time{
			apiv1.BackupMethodBarmanObjectStore: twoHoursAgo,
			apiv1.BackupMethodVolumeSnapshot:    threeHoursAgo,
		}
		fakeClient := fake.NewClientBuilder().WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			WithStatusSubresource(cluster).
			WithLists(&snapshots).Build()

		err := updateClusterWithSnapshotsBackupTimes(ctx, fakeClient, cluster.Namespace, cluster.Name)
		Expect(err).ToNot(HaveOccurred())

		var updatedCluster apiv1.Cluster
		err = fakeClient.Get(ctx, client.ObjectKey{
			Namespace: cluster.Namespace,
			Name:      cluster.Name,
		}, &updatedCluster)
		Expect(err).ToNot(HaveOccurred())
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPoint).To(Equal(twoHoursAgo.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod[apiv1.BackupMethodBarmanObjectStore]).
			To(Equal(oneHourAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.FirstRecoverabilityPointByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(twoHoursAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackup).To(Equal(oneHourAgo.Format(time.RFC3339)))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod[apiv1.BackupMethodBarmanObjectStore]).
			To(Equal(twoHoursAgo))
		//nolint:staticcheck
		Expect(updatedCluster.Status.LastSuccessfulBackupByMethod[apiv1.BackupMethodVolumeSnapshot]).
			To(Equal(oneHourAgo))
	})
})

var _ = Describe("checkPrerequisites for plugin backups", func() {
	var env *testingEnvironment
	BeforeEach(func() { env = buildTestEnvironment() })

	It("allows plugin backups without cluster.spec.backup when a plugin is configured", func(ctx context.Context) {
		ns := newFakeNamespace(env.client)

		cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
			c.Spec.Backup = nil
			c.Spec.Plugins = []apiv1.PluginConfiguration{{
				Name:       "test",
				Enabled:    ptr.To(true),
				Parameters: map[string]string{"key": "value"},
			}}
		})

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plugin-backup", Namespace: ns},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
				Method:  apiv1.BackupMethodPlugin,
			},
		}
		// Create the backup so that status updates in prerequisites can patch it if needed
		expectErr := env.client.Create(ctx, backup)
		Expect(expectErr).ToNot(HaveOccurred())

		res, err := env.backupReconciler.checkPrerequisites(ctx, *backup, *cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(res).To(BeNil())

		// Ensure backup was not marked as failed
		var stored apiv1.Backup
		expectErr = env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)
		Expect(expectErr).ToNot(HaveOccurred())
		Expect(stored.Status.Phase).To(BeEmpty())
	})

	It("fails plugin backups when no plugin is configured on the cluster", func(ctx context.Context) {
		ns := newFakeNamespace(env.client)

		cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
			c.Spec.Backup = nil
			c.Spec.Plugins = nil
		})

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plugin-backup-missing", Namespace: ns},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
				Method:  apiv1.BackupMethodPlugin,
			},
		}
		expectErr := env.client.Create(ctx, backup)
		Expect(expectErr).ToNot(HaveOccurred())

		res, err := env.backupReconciler.checkPrerequisites(ctx, *backup, *cluster)
		// We expect the reconciler to flag failure and return a non-nil result with a terminal error
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, reconcile.TerminalError(nil))).To(BeTrue())
		Expect(res).ToNot(BeNil())

		var stored apiv1.Backup
		expectErr = env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)
		Expect(expectErr).ToNot(HaveOccurred())
		Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseFailed))
		Expect(stored.Status.Method).To(BeEquivalentTo(apiv1.BackupMethodPlugin))
	})
})

var _ = Describe("checkPrerequisites for the native Barman Cloud support", func() {
	var env *testingEnvironment
	BeforeEach(func() { env = buildTestEnvironment() })

	It("fails the backup, even when the cluster still has an object store", func(ctx context.Context) {
		ns := newFakeNamespace(env.client)

		cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
			c.Spec.Backup = &apiv1.BackupConfiguration{
				BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://bucket/path"},
			}
		})

		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "test-native-backup", Namespace: ns},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
				Method:  apiv1.BackupMethodBarmanObjectStore,
			},
		}
		Expect(env.client.Create(ctx, backup)).To(Succeed())

		res, err := env.backupReconciler.checkPrerequisites(ctx, *backup, *cluster)
		Expect(err).To(MatchError(reconcile.TerminalError(nil)))
		Expect(res).ToNot(BeNil())

		var stored apiv1.Backup
		Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
		Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseFailed))
	})
})

var _ = Describe("backup pending state", func() {
	var env *testingEnvironment
	BeforeEach(func() { env = buildTestEnvironment() })

	Context("getCluster sets pending state", func() {
		It("sets backup as pending when cluster is not found", func(ctx context.Context) {
			ns := newFakeNamespace(env.client)

			backup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-backup-pending", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: "non-existent-cluster"},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
			}
			Expect(env.client.Create(ctx, backup)).To(Succeed())

			var cluster apiv1.Cluster
			res, err := env.backupReconciler.getCluster(ctx, backup, &cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res).ToNot(BeNil())
			Expect(res.RequeueAfter).To(Equal(30 * time.Second))

			var stored apiv1.Backup
			Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
			Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhasePending))
		})
	})

	Context("waitIfOtherBackupsRunning sets pending state", func() {
		It("sets backup as pending when another backup is running", func(ctx context.Context) {
			ns := newFakeNamespace(env.client)

			cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
				c.Spec.Backup = &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{
								AccessKeyIDReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "ACCESS_KEY_ID",
								},
								SecretAccessKeyReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "SECRET_ACCESS_KEY",
								},
							},
						},
						DestinationPath: "s3://bucket/path",
					},
				}
			})

			// Create a running backup
			runningBackup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup-1-running", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
				Status: apiv1.BackupStatus{
					Phase: apiv1.BackupPhaseRunning,
				},
			}
			Expect(env.client.Create(ctx, runningBackup)).To(Succeed())

			// Create a backup that will be pending
			pendingBackup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup-2-pending", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
			}
			Expect(env.client.Create(ctx, pendingBackup)).To(Succeed())

			res, err := env.backupReconciler.waitIfOtherBackupsRunning(ctx, pendingBackup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(10 * time.Second))

			var stored apiv1.Backup
			Expect(env.client.Get(ctx, client.ObjectKeyFromObject(pendingBackup), &stored)).To(Succeed())
			Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhasePending))
		})

		It("does not set pending when backup can execute", func(ctx context.Context) {
			ns := newFakeNamespace(env.client)

			cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
				c.Spec.Backup = &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{
								AccessKeyIDReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "ACCESS_KEY_ID",
								},
								SecretAccessKeyReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "SECRET_ACCESS_KEY",
								},
							},
						},
						DestinationPath: "s3://bucket/path",
					},
				}
			})

			// Create a backup that can execute (no other backups running)
			backup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup-can-execute", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
			}
			Expect(env.client.Create(ctx, backup)).To(Succeed())

			res, err := env.backupReconciler.waitIfOtherBackupsRunning(ctx, backup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.IsZero()).To(BeTrue())

			var stored apiv1.Backup
			Expect(env.client.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
			// Phase should still be empty since we didn't need to set it as pending
			Expect(stored.Status.Phase).To(BeEmpty())
		})

		It("does not regress a backup that already moved past pending", func(ctx context.Context) {
			ns := newFakeNamespace(env.client)

			cluster := newFakeCNPGCluster(env.client, ns, func(c *apiv1.Cluster) {
				c.Spec.Backup = &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{
								AccessKeyIDReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "ACCESS_KEY_ID",
								},
								SecretAccessKeyReference: &apiv1.SecretKeySelector{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "aws-creds"},
									Key:                  "SECRET_ACCESS_KEY",
								},
							},
						},
						DestinationPath: "s3://bucket/path",
					},
				}
			})

			// Another backup is running, so CanExecuteBackup would return false
			// for any other backup and the pre-guard code would set it as pending.
			runningBackup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup-1-running", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
				Status: apiv1.BackupStatus{
					Phase: apiv1.BackupPhaseRunning,
				},
			}
			Expect(env.client.Create(ctx, runningBackup)).To(Succeed())

			// A backup whose phase the instance manager has already advanced to
			// completed. Reconciling it must not flip it back to pending.
			completedBackup := &apiv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup-2-completed", Namespace: ns},
				Spec: apiv1.BackupSpec{
					Cluster: apiv1.LocalObjectReference{Name: cluster.Name},
					Method:  apiv1.BackupMethodBarmanObjectStore,
				},
				Status: apiv1.BackupStatus{
					Phase: apiv1.BackupPhaseCompleted,
				},
			}
			Expect(env.client.Create(ctx, completedBackup)).To(Succeed())

			res, err := env.backupReconciler.waitIfOtherBackupsRunning(ctx, completedBackup, cluster)
			Expect(err).ToNot(HaveOccurred())
			Expect(res.IsZero()).To(BeTrue())

			var stored apiv1.Backup
			Expect(env.client.Get(ctx, client.ObjectKeyFromObject(completedBackup), &stored)).To(Succeed())
			Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseCompleted))
		})
	})
})
