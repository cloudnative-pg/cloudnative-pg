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
	"sort"

	"github.com/cloudnative-pg/machinery/pkg/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/client/remote"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// sortingInstanceStatusClient reports a configurable replication progress for
// each pod and returns the list sorted the same way the real instance client
// does, so the backup target election sees the same ordering as in production.
type sortingInstanceStatusClient struct {
	remote.InstanceClient
	sessionID   string
	receivedLSN map[string]types.LSN
	failing     map[string]bool
}

func (f *sortingInstanceStatusClient) GetStatusFromInstances(
	_ context.Context,
	pods corev1.PodList,
) postgres.PostgresqlStatusList {
	list := postgres.PostgresqlStatusList{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		item := postgres.PostgresqlStatus{
			Pod:         pod,
			SessionID:   f.sessionID,
			IsPodReady:  utils.IsPodReady(*pod),
			ReceivedLsn: f.receivedLSN[pod.Name],
			ReplayLsn:   f.receivedLSN[pod.Name],
		}
		if f.failing[pod.Name] {
			item.Error = errors.New("instance manager unreachable")
		}
		list.Items = append(list.Items, item)
	}
	sort.Sort(&list)
	return list
}

var _ = Describe("backup target election", func() {
	const (
		clusterName = "cluster-example"
		primaryName = "cluster-example-1"
		image       = "ghcr.io/cloudnative-pg/postgresql:18.1"
		sessionID   = "session-1"
	)

	var (
		store      client.Client
		cluster    *apiv1.Cluster
		backup     *apiv1.Backup
		statuses   *sortingInstanceStatusClient
		reconciler *BackupReconciler
	)

	createInstance := func(ctx context.Context, name string, ready bool) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: cluster.Namespace,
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

		readyStatus := corev1.ConditionFalse
		if ready {
			readyStatus = corev1.ConditionTrue
		}
		pod.Status = corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: readyStatus}},
		}
		Expect(store.Status().Update(ctx, pod)).To(Succeed())
	}

	BeforeEach(func(ctx context.Context) {
		scheme := schemeBuilder.BuildWithAllKnownScheme()
		store = fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&apiv1.Cluster{}, &apiv1.Backup{}).
			WithIndex(&corev1.Pod{}, podOwnerKey, func(rawObj client.Object) []string {
				if owner, ok := IsOwnedByCluster(rawObj.(*corev1.Pod)); ok {
					return []string{owner}
				}
				return nil
			}).
			Build()

		namespace := newFakeNamespace(store)
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
			Spec:       apiv1.ClusterSpec{ImageName: image},
			Status: apiv1.ClusterStatus{
				TargetPrimary: primaryName,
				Image:         image,
			},
		}
		Expect(store.Create(ctx, cluster)).To(Succeed())

		backup = &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "backup-example", Namespace: namespace},
			Spec:       apiv1.BackupSpec{Cluster: apiv1.LocalObjectReference{Name: clusterName}},
		}

		statuses = &sortingInstanceStatusClient{
			sessionID: sessionID,
			receivedLSN: map[string]types.LSN{
				primaryName: "0/9000000",
			},
			failing: map[string]bool{},
		}
		reconciler = &BackupReconciler{
			Client:               store,
			Scheme:               scheme,
			instanceStatusClient: statuses,
		}

		createInstance(ctx, primaryName, true)
		createInstance(ctx, "cluster-example-2", true)
		createInstance(ctx, "cluster-example-3", true)
	})

	It("elects the most up-to-date standby, not the first one by name", func(ctx context.Context) {
		// cluster-example-2 stopped replicating long ago; cluster-example-3 is current.
		statuses.receivedLSN["cluster-example-2"] = "0/1000000"
		statuses.receivedLSN["cluster-example-3"] = "0/8000000"

		status, err := reconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Pod.Name).To(Equal("cluster-example-3"))
		Expect(status.SessionID).To(Equal(sessionID))
	})

	It("falls back to the pod name when standbys are equally up to date", func(ctx context.Context) {
		statuses.receivedLSN["cluster-example-2"] = "0/8000000"
		statuses.receivedLSN["cluster-example-3"] = "0/8000000"

		status, err := reconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Pod.Name).To(Equal("cluster-example-2"))
	})

	It("skips standbys whose status cannot be retrieved", func(ctx context.Context) {
		statuses.receivedLSN["cluster-example-2"] = "0/1000000"
		statuses.receivedLSN["cluster-example-3"] = "0/8000000"
		statuses.failing["cluster-example-3"] = true

		status, err := reconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Pod.Name).To(Equal("cluster-example-2"))
	})

	It("falls back to the primary when no standby is ready", func(ctx context.Context) {
		var pod corev1.Pod
		for _, name := range []string{"cluster-example-2", "cluster-example-3"} {
			Expect(store.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, &pod)).To(Succeed())
			pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
			Expect(store.Status().Update(ctx, &pod)).To(Succeed())
		}

		status, err := reconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Pod.Name).To(Equal(primaryName))
	})

	It("elects the primary when the target is primary", func(ctx context.Context) {
		statuses.receivedLSN["cluster-example-2"] = "0/8000000"
		statuses.receivedLSN["cluster-example-3"] = "0/8000000"
		backup.Spec.Target = apiv1.BackupTargetPrimary

		status, err := reconciler.getBackupTargetPod(ctx, cluster, backup)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Pod.Name).To(Equal(primaryName))
		Expect(status.SessionID).To(Equal(sessionID))
	})
})
