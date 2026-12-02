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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("lifting the fence of an instance", func() {
	// After lifting the fence nothing else may trigger the instance reconciler:
	// the former primary of a switchover must still be reconciled again, so
	// that it is demoted instead of staying primary.
	It("asks to be reconciled again", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 1},
		}
		r := &InstanceReconciler{
			instance: pgInstance,
			client: fake.NewClientBuilder().WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
				WithObjects(cluster.DeepCopy()).Build(),
		}

		// Nothing restarts PostgreSQL here: cancel the wait once the command is sent
		ctx2, cancel := context.WithCancel(ctx)
		defer cancel()
		received := make(chan postgres.InstanceCommand, 1)
		go func() {
			select {
			case req := <-r.instance.GetInstanceCommandChan():
				received <- req
				cancel()
			case <-ctx2.Done():
			}
		}()

		result := r.reconcileFencing(ctx2, cluster)

		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Expect(received).To(Receive(Equal(postgres.InstanceCommand("FenceOff"))), "the lift must be sent before the requeue")
	})

	// The fence is set again while the instance manager waits after lifting
	// it: the wait must end, so that the next reconciliation fences the
	// instance at once
	It("stops waiting when the fence is set again", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 60},
		}
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster.DeepCopy()).
			Build()
		r := &InstanceReconciler{instance: pgInstance, client: fakeClient}

		// Nothing restarts PostgreSQL here. Once the request to lift the fence
		// is sent, the fence is set again
		go func() {
			defer GinkgoRecover()
			Eventually(r.instance.GetInstanceCommandChan()).WithTimeout(5 * time.Second).Should(Receive())
			var stored apiv1.Cluster
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(cluster), &stored)).To(Succeed())
			stored.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster-example-1"]`}
			Expect(fakeClient.Update(ctx, &stored)).To(Succeed())
		}()

		start := time.Now()
		result := r.reconcileFencing(ctx, cluster)
		Expect(time.Since(start)).To(BeNumerically("<", 10*time.Second))
		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	})

	It("does not lift the fence when it is set again before the request is sent", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 60},
		}
		// The reconcile read the Cluster without the fence; the stored one has it again
		stored := cluster.DeepCopy()
		stored.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster-example-1"]`}
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(stored).
			Build()
		r := &InstanceReconciler{instance: pgInstance, client: fakeClient}
		// The lifecycle takes every request at once
		received := make(chan struct{}, 1)
		go func() {
			select {
			case <-r.instance.GetInstanceCommandChan():
				received <- struct{}{}
			case <-ctx.Done():
			}
		}()

		result := r.reconcileFencing(ctx, cluster)
		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Consistently(received, time.Second).ShouldNot(Receive())
		Expect(pgInstance.IsFenced()).To(BeTrue())
	})

	It("does not lift the fence when the target primary changed before the request is sent", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 60},
			Status:     apiv1.ClusterStatus{TargetPrimary: "cluster-example-1"},
		}
		// A switchover to another instance was requested after the reconcile read the Cluster
		stored := cluster.DeepCopy()
		stored.Status.TargetPrimary = "cluster-example-2"
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(stored).
			Build()
		r := &InstanceReconciler{instance: pgInstance, client: fakeClient}
		received := make(chan struct{}, 1)
		go func() {
			select {
			case <-r.instance.GetInstanceCommandChan():
				received <- struct{}{}
			case <-ctx.Done():
			}
		}()

		result := r.reconcileFencing(ctx, cluster)
		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		Consistently(received, time.Second).ShouldNot(Receive())
		Expect(pgInstance.IsFenced()).To(BeTrue())
	})

	It("stops waiting when the target primary changes during the lift", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 60},
			Status:     apiv1.ClusterStatus{TargetPrimary: "cluster-example-1"},
		}
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster.DeepCopy()).
			WithStatusSubresource(&apiv1.Cluster{}).
			Build()
		r := &InstanceReconciler{instance: pgInstance, client: fakeClient}

		// Once the lift is sent, a switchover names another instance
		go func() {
			defer GinkgoRecover()
			Eventually(r.instance.GetInstanceCommandChan()).WithTimeout(5 * time.Second).Should(Receive())
			var stored apiv1.Cluster
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(cluster), &stored)).To(Succeed())
			stored.Status.TargetPrimary = "cluster-example-2"
			Expect(fakeClient.Status().Update(ctx, &stored)).To(Succeed())
		}()

		start := time.Now()
		result := r.reconcileFencing(ctx, cluster)
		Expect(time.Since(start)).To(BeNumerically("<", 10*time.Second))
		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	})

	It("stops PostgreSQL again when the fence is set again after the lift was done", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 60},
		}
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster.DeepCopy()).
			Build()
		r := &InstanceReconciler{instance: pgInstance, client: fakeClient}

		// The lifecycle lifts the fence, then the fence is set again
		fencedAgain := make(chan postgres.InstanceCommand, 1)
		go func() {
			defer GinkgoRecover()
			var req postgres.InstanceCommand
			Eventually(r.instance.GetInstanceCommandChan()).WithTimeout(5 * time.Second).Should(Receive(&req))
			restart, err := r.instance.HandleInstanceCommandRequests(ctx, req)
			Expect(err).ToNot(HaveOccurred())
			Expect(restart).To(BeTrue())
			var stored apiv1.Cluster
			Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(cluster), &stored)).To(Succeed())
			stored.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster-example-1"]`}
			stored.Spec.MaxSwitchoverDelay = 5
			Expect(fakeClient.Update(ctx, &stored)).To(Succeed())
			Eventually(r.instance.GetInstanceCommandChan()).WithTimeout(10 * time.Second).Should(Receive(&req))
			fencedAgain <- req
		}()

		result := r.reconcileFencing(ctx, cluster)
		Expect(result).ToNot(BeNil())
		Eventually(fencedAgain, 15*time.Second).Should(Receive(Equal(postgres.InstanceCommand("FenceOn"))))
		Expect(r.instance.IsFenced()).To(BeTrue())
		// The shutdown uses the timeouts of the Cluster that set the fence again
		Expect(r.instance.GetClusterOrDefault().GetMaxSwitchoverDelay()).To(BeEquivalentTo(5))
	})
})
