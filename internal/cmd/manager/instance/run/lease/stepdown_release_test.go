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

package lease

import (
	"context"
	"sync/atomic"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Runnable.StepDownAndRelease", func() {
	const (
		namespace   = "test-ns"
		clusterName = "test-cluster"
		thisPod     = "test-cluster-1"
		controldata = `Database cluster state:               shut down
Latest checkpoint's REDO location:    0/70000D8
Latest checkpoint's TimeLineID:       3
WAL block size:                       8192
Bytes per WAL segment:                16777216
`
	)

	var (
		kubeClient *fake.Clientset
		r          *Runnable
		hardStops  atomic.Int32
		writes     atomic.Int32
		stopRun    func()
	)

	getLease := func(ctx context.Context) *coordinationv1.Lease {
		lease, err := kubeClient.CoordinationV1().Leases(namespace).Get(ctx, clusterName, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		return lease
	}

	BeforeEach(func() {
		kubeClient = fake.NewClientset(&coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
			Spec:       coordinationv1.LeaseSpec{HolderIdentity: ptr.To("")},
		})
		writes.Store(0)
		kubeClient.PrependReactor("update", "leases",
			func(k8stesting.Action) (bool, runtime.Object, error) {
				writes.Add(1)
				return false, nil, nil
			})

		instance := postgres.NewInstance().
			WithNamespace(namespace).
			WithPodName(thisPod).
			WithClusterName(clusterName)
		instance.SetCluster(&apiv1.Cluster{Status: apiv1.ClusterStatus{TargetPrimary: thisPod}})
		r = New(kubeClient, instance)
		r.config.RetryPeriod = 10 * time.Millisecond
		r.config.RenewDeadline = 50 * time.Millisecond
		r.config.LeaseDuration = 500 * time.Millisecond
		r.readControldata = func() (string, error) { return controldata, nil }
		// Any stale lease is a step-down, and a stale lease ends in a hard
		// stop: only a monitor that is still running can get there.
		r.checkStepDown = func(*apiv1.Cluster, string) (bool, error) { return true, nil }
		hardStops.Store(0)
		r.hardStop = func() { hardStops.Add(1) }

		runCtx, cancelRun := context.WithCancel(context.Background())
		returned := make(chan struct{})
		go func(r *Runnable) {
			defer GinkgoRecover()
			defer close(returned)
			Expect(r.Start(runCtx)).To(Succeed())
		}(r)
		stopRun = func() {
			cancelRun()
			Eventually(returned).Should(BeClosed())
		}
		DeferCleanup(func() { stopRun() })
	})

	It("does nothing when the runnable was never activated", func(ctx context.Context) {
		Expect(r.StepDownAndRelease(ctx)).To(Succeed())
		Expect(writes.Load()).To(BeZero())
	})

	It("releases the lease publishing the final position, and stops writing it", func(ctx context.Context) {
		Expect(r.Acquire(ctx, r.config)).To(Succeed())

		Expect(r.StepDownAndRelease(ctx)).To(Succeed())

		lease := getLease(ctx)
		Expect(lease.Spec.HolderIdentity).To(HaveValue(BeEmpty()))
		position, err := utils.ParseLeasePosition(lease.Annotations[utils.LeasePositionAnnotationName])
		Expect(err).ToNot(HaveOccurred())
		Expect(position).To(Equal(&utils.LeasePosition{
			LSN:      "0/70000D8",
			Timeline: 3,
			State:    utils.PgDataStateShutDown,
			Pod:      thisPod,
		}))
		Expect(r.held()).To(BeFalse())

		// Not even a renewal, nor a retake of the record we just released:
		// the pod is the target, so a loop that was not stopped would claim it.
		written := writes.Load()
		Consistently(func() string {
			return ptr.Deref(getLease(ctx).Spec.HolderIdentity, "")
		}, 3*r.config.RenewDeadline).Should(BeEmpty())
		Expect(writes.Load()).To(Equal(written))
	})

	It("does not let the monitor stop the replica that starts next", func(ctx context.Context) {
		Expect(r.Acquire(ctx, r.config)).To(Succeed())
		Expect(r.StepDownAndRelease(ctx)).To(Succeed())

		Consistently(hardStops.Load, 2*r.config.LeaseDuration).Should(BeZero())
	})

	It("keeps the watchdog fed, so the liveness probe never restarts the container", func(ctx context.Context) {
		Expect(r.Acquire(ctx, r.config)).To(Succeed())
		Expect(r.StepDownAndRelease(ctx)).To(Succeed())

		// The silence limit is RenewDeadline + 2*RetryPeriod
		Consistently(r.Watchdog().IsHealthy, 5*r.config.RenewDeadline).Should(Succeed())
	})

	It("leaves nothing for the release at process exit to do", func(ctx context.Context) {
		Expect(r.Acquire(ctx, r.config)).To(Succeed())
		Expect(r.StepDownAndRelease(ctx)).To(Succeed())

		stopRun()
		written := writes.Load()
		Expect(r.Release(ctx)).To(Succeed())
		Expect(writes.Load()).To(Equal(written))
	})

	It("lets the next Acquire take the lease again", func(ctx context.Context) {
		Expect(r.Acquire(ctx, r.config)).To(Succeed())
		Expect(r.StepDownAndRelease(ctx)).To(Succeed())

		acquireCtx, cancel := context.WithTimeout(ctx, 3*r.config.LeaseDuration)
		defer cancel()
		Expect(r.Acquire(acquireCtx, r.config)).To(Succeed())
		Expect(ptr.Deref(getLease(ctx).Spec.HolderIdentity, "")).To(Equal(thisPod))
	})
})
