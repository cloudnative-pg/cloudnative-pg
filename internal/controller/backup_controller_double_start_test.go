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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/certs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/backup/volumesnapshot"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// laggingBackupClient mimics an informer cache that has not yet observed the
// latest writes: while a snapshot is set, reads of that Backup return the
// snapshot. Writes always reach the underlying store.
type laggingBackupClient struct {
	client.Client

	snapshot *apiv1.Backup
}

func (l *laggingBackupClient) freeze(ctx context.Context, key client.ObjectKey) {
	var current apiv1.Backup
	Expect(l.Client.Get(ctx, key, &current)).To(Succeed())
	l.snapshot = current.DeepCopy()
}

func (l *laggingBackupClient) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	if backup, ok := obj.(*apiv1.Backup); ok && l.snapshot != nil && l.snapshot.Name == key.Name {
		l.snapshot.DeepCopyInto(backup)
		return nil
	}
	return l.Client.Get(ctx, key, obj, opts...)
}

var _ = Describe("backup_controller starting a backup", func() {
	const (
		clusterName = "cluster-example"
		pluginName  = "barman-cloud.cloudnative-pg.io"
		podName     = "cluster-example-1"
		backupName  = "backup-example"
		image       = "ghcr.io/cloudnative-pg/postgresql:18.1"
	)

	var (
		store      client.WithWatch
		lagging    *laggingBackupClient
		backup     *apiv1.Backup
		key        client.ObjectKey
		starts     []string
		recorder   *record.FakeRecorder
		reconciler *BackupReconciler
	)

	reconcileOnce := func(ctx context.Context) ctrl.Result {
		res, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).ToNot(HaveOccurred())
		return res
	}

	expectStartedOnce := func(ctx context.Context) {
		Expect(starts).To(HaveLen(1))

		var stored apiv1.Backup
		Expect(lagging.Client.Get(ctx, key, &stored)).To(Succeed())
		Expect(string(stored.Status.Phase)).To(Equal(apiv1.BackupPhaseStarted))
		Expect(stored.Status.MajorVersion).To(Equal(18))

		var startingEvents int
		for len(recorder.Events) > 0 {
			event := <-recorder.Events
			Expect(event).ToNot(HavePrefix("Warning "))
			if strings.HasPrefix(event, "Normal Starting ") {
				startingEvents++
			}
		}
		Expect(startingEvents).To(Equal(1))
	}

	BeforeEach(func(ctx context.Context) {
		starts = nil
		scheme := schemeBuilder.BuildWithAllKnownScheme()
		store = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&apiv1.Cluster{}, &apiv1.Backup{}).
			WithIndex(&corev1.Pod{}, podOwnerKey, func(rawObj client.Object) []string {
				if owner, ok := IsOwnedByCluster(rawObj.(*corev1.Pod)); ok {
					return []string{owner}
				}
				return nil
			}).
			WithIndex(&apiv1.Backup{}, ".spec.cluster.name", func(rawObj client.Object) []string {
				return []string{rawObj.(*apiv1.Backup).Spec.Cluster.Name}
			}).
			Build()
		lagging = &laggingBackupClient{Client: store}

		namespace := newFakeNamespace(store)

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
			Spec: apiv1.ClusterSpec{
				ImageName: image,
				// The plugin is disabled so that the reconciler doesn't need a
				// plugin repository: the start logic under test doesn't call it.
				Plugins: []apiv1.PluginConfiguration{{Name: pluginName, Enabled: ptr.To(false)}},
			},
			Status: apiv1.ClusterStatus{
				TargetPrimary:   podName,
				Image:           image,
				InstancesStatus: map[apiv1.PodStatus][]string{apiv1.PodHealthy: {podName}},
			},
		}
		Expect(store.Create(ctx, cluster)).To(Succeed())
		Expect(store.Status().Update(ctx, cluster)).To(Succeed())

		Expect(store.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      cluster.GetServerCASecretName(),
				Namespace: namespace,
			},
			Data: map[string][]byte{certs.CACertKey: []byte("ca")},
		})).To(Succeed())

		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      podName,
				Namespace: namespace,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: apiv1.SchemeGroupVersion.String(),
					Kind:       apiv1.ClusterKind,
					Name:       clusterName,
					Controller: ptr.To(true),
				}},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: specs.PostgresContainerName, Image: image}},
			},
		}
		Expect(store.Create(ctx, pod)).To(Succeed())
		pod.Status = corev1.PodStatus{
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: specs.PostgresContainerName,
			}},
		}
		Expect(store.Status().Update(ctx, pod)).To(Succeed())

		backup = &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: namespace},
			Spec: apiv1.BackupSpec{
				Cluster:             apiv1.LocalObjectReference{Name: clusterName},
				Method:              apiv1.BackupMethodPlugin,
				PluginConfiguration: &apiv1.BackupPluginConfiguration{Name: pluginName},
			},
		}
		Expect(store.Create(ctx, backup)).To(Succeed())
		key = client.ObjectKeyFromObject(backup)

		recorder = record.NewFakeRecorder(120)
		reconciler = &BackupReconciler{
			Client:               lagging,
			Scheme:               scheme,
			Recorder:             recorder,
			instanceStatusClient: &fakeInstanceStatusClient{sessionID: "session"},
			execInstanceBackup: func(_ context.Context, _ *corev1.Pod, name string) (string, string, error) {
				starts = append(starts, name)
				return "", "", nil
			},
		}
	})

	It("starts the backup once when the cache lags behind the first start", func(ctx context.Context) {
		// The second reconciliation is already queued by an earlier event and
		// runs before the cache observes the status written by the first one.
		lagging.freeze(ctx, key)
		reconcileOnce(ctx)
		res := reconcileOnce(ctx)

		Expect(res.RequeueAfter).To(Equal(time.Second))
		expectStartedOnce(ctx)
	})

	It("starts the backup when an admission webhook rewrote the image of the target", func(ctx context.Context) {
		// The annotation keeps the rendered image, the live one is rewritten
		var pod corev1.Pod
		Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: podName}, &pod)).To(Succeed())
		podSpec, err := json.Marshal(pod.Spec)
		Expect(err).ToNot(HaveOccurred())
		pod.Annotations = map[string]string{utils.PodSpecAnnotationName: string(podSpec)}
		pod.Spec.Containers[0].Image = "registry.internal.example/mirror/" + image
		Expect(store.Update(ctx, &pod)).To(Succeed())

		reconcileOnce(ctx)

		expectStartedOnce(ctx)
	})

	It("keeps the backup started when a stale reconciliation finds the target not ready", func(ctx context.Context) {
		lagging.freeze(ctx, key)
		reconcileOnce(ctx)

		var pod corev1.Pod
		Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: podName}, &pod)).To(Succeed())
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
		Expect(store.Status().Update(ctx, &pod)).To(Succeed())
		res := reconcileOnce(ctx)

		Expect(res.RequeueAfter).To(Equal(time.Second))
		expectStartedOnce(ctx)
	})

	It("keeps the backup started when a stale reconciliation does not find the target", func(ctx context.Context) {
		lagging.freeze(ctx, key)
		reconcileOnce(ctx)

		var pod corev1.Pod
		Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: podName}, &pod)).To(Succeed())
		Expect(store.Delete(ctx, &pod)).To(Succeed())
		res := reconcileOnce(ctx)

		Expect(res.RequeueAfter).To(Equal(time.Second))
		expectStartedOnce(ctx)
	})

	It("keeps the backup completed when the cache catches up during a stale reconciliation",
		func(ctx context.Context) {
			lagging.freeze(ctx, key)
			reconcileOnce(ctx)

			var stored apiv1.Backup
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			stored.Status.Phase = apiv1.BackupPhaseCompleted
			Expect(store.Status().Update(ctx, &stored)).To(Succeed())

			// The Backup is read stale, while the later List of the cluster
			// backups already sees it completed
			reconcileOnce(ctx)

			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			Expect(string(stored.Status.Phase)).To(Equal(apiv1.BackupPhaseCompleted))
		})

	It("keeps the backup started when a stale reconciliation does not find the cluster", func(ctx context.Context) {
		lagging.freeze(ctx, key)
		reconcileOnce(ctx)

		var cluster apiv1.Cluster
		Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: clusterName}, &cluster)).To(Succeed())
		Expect(store.Delete(ctx, &cluster)).To(Succeed())
		res := reconcileOnce(ctx)

		Expect(res.RequeueAfter).To(Equal(time.Second))
		expectStartedOnce(ctx)
	})

	Context("with a volume snapshot backup", func() {
		BeforeEach(func(ctx context.Context) {
			utils.SetVolumeSnapshot(true)
			DeferCleanup(utils.SetVolumeSnapshot, false)

			var cluster apiv1.Cluster
			Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: clusterName}, &cluster)).To(Succeed())
			cluster.Spec.Backup = &apiv1.BackupConfiguration{
				VolumeSnapshot: &apiv1.VolumeSnapshotConfiguration{},
			}
			Expect(store.Update(ctx, &cluster)).To(Succeed())

			reconciler.vsr = volumesnapshot.NewReconcilerBuilder(lagging, recorder).Build()

			backup.Spec.Method = apiv1.BackupMethodVolumeSnapshot
			backup.Spec.PluginConfiguration = nil
			Expect(store.Update(ctx, backup)).To(Succeed())
		})

		It("stores the major version when it starts", func(ctx context.Context) {
			reconcileOnce(ctx)

			var stored apiv1.Backup
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			Expect(stored.Status.InstanceID).ToNot(BeNil())
			Expect(stored.Status.MajorVersion).To(Equal(18))
		})

		It("does not start the backup again when a stale reconciliation sees it unstarted", func(ctx context.Context) {
			lagging.freeze(ctx, key)

			var stored apiv1.Backup
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			stored.Status.SetAsStarted(podName, "containerd://abc", "", apiv1.BackupMethodVolumeSnapshot)
			Expect(store.Status().Update(ctx, &stored)).To(Succeed())
			res := reconcileOnce(ctx)

			Expect(res.RequeueAfter).To(Equal(time.Second))
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			Expect(string(stored.Status.Phase)).To(Equal(apiv1.BackupPhaseStarted))

			// The stale reconciliation stops before taking the snapshot
			var cluster apiv1.Cluster
			Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: clusterName}, &cluster)).To(Succeed())
			Expect(meta.FindStatusCondition(cluster.Status.Conditions, string(apiv1.ConditionBackup))).To(BeNil())
		})

		It("does not move the backup back to pending when a stale reconciliation does not find the target",
			func(ctx context.Context) {
				lagging.freeze(ctx, key)
				reconcileOnce(ctx)

				var pod corev1.Pod
				Expect(store.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: podName}, &pod)).To(Succeed())
				Expect(store.Delete(ctx, &pod)).To(Succeed())
				res := reconcileOnce(ctx)

				Expect(res.RequeueAfter).To(Equal(time.Second))
				var stored apiv1.Backup
				Expect(store.Get(ctx, key, &stored)).To(Succeed())
				Expect(string(stored.Status.Phase)).ToNot(Equal(apiv1.BackupPhasePending))
				for len(recorder.Events) > 0 {
					Expect(<-recorder.Events).ToNot(HavePrefix("Warning FindingPod "))
				}
			})
	})

	DescribeTable("does not restart the backup when a stale reconciliation sees it on an old instance",
		func(ctx context.Context, oldPod, oldContainer string) {
			var stored apiv1.Backup
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			stored.Status.SetAsStarted(oldPod, oldContainer, "session", apiv1.BackupMethodPlugin)
			Expect(store.Status().Update(ctx, &stored)).To(Succeed())
			lagging.freeze(ctx, key)

			// Another reconciliation already restarted it on the current container
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			stored.Status.SetAsStarted(podName, "", "session", apiv1.BackupMethodPlugin)
			Expect(store.Status().Update(ctx, &stored)).To(Succeed())
			res := reconcileOnce(ctx)

			Expect(res.RequeueAfter).To(Equal(time.Second))
			Expect(starts).To(BeEmpty())
			Expect(recorder.Events).To(BeEmpty())
		},
		Entry("restarted container", podName, "containerd://old"),
		Entry("missing pod", "cluster-example-2", ""),
	)

	DescribeTable("restarts the backup when it runs on an old instance",
		func(ctx context.Context, oldPod, oldContainer string) {
			var stored apiv1.Backup
			Expect(store.Get(ctx, key, &stored)).To(Succeed())
			stored.Status.SetAsStarted(oldPod, oldContainer, "session", apiv1.BackupMethodPlugin)
			Expect(store.Status().Update(ctx, &stored)).To(Succeed())
			reconcileOnce(ctx)

			Expect(starts).To(HaveLen(1))
			Expect(recorder.Events).To(Receive(HavePrefix("Normal ReStarting ")))
			Expect(recorder.Events).To(Receive(HavePrefix("Normal Starting ")))
		},
		Entry("restarted container", podName, "containerd://old"),
		Entry("missing pod", "cluster-example-2", ""),
	)

	It("retries instead of failing the backup when the start patch fails", func(ctx context.Context) {
		failOnce := true
		lagging.Client = interceptor.NewClient(store, interceptor.Funcs{
			SubResourcePatch: func(
				ctx context.Context,
				cli client.Client,
				subResourceName string,
				obj client.Object,
				patch client.Patch,
				opts ...client.SubResourcePatchOption,
			) error {
				if _, isBackup := obj.(*apiv1.Backup); isBackup && failOnce {
					failOnce = false
					return apierrs.NewTimeoutError("timeout", 1)
				}
				return cli.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		})

		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).To(HaveOccurred())
		Expect(starts).To(BeEmpty())

		var stored apiv1.Backup
		Expect(lagging.Client.Get(ctx, key, &stored)).To(Succeed())
		Expect(string(stored.Status.Phase)).ToNot(Equal(apiv1.BackupPhaseFailed))

		reconcileOnce(ctx)
		expectStartedOnce(ctx)
	})
})
