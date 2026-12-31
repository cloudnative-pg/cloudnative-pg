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
	"errors"
	"fmt"
	"strings"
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

var _ = Describe("Runnable.PublishFinalPosition", func() {
	const (
		namespace   = "test-ns"
		clusterName = "test-cluster"
		thisPod     = "test-cluster-1"
	)

	var (
		kubeClient *fake.Clientset
		instance   *postgres.Instance
		r          *Runnable
		// pgStopped switches the live position the renewals read
		pgStopped atomic.Bool
		// onUpdate, when set, sees each update of the lease before the fake
		// client applies it
		onUpdate atomic.Pointer[func(*coordinationv1.Lease)]
		// stopRun stops the run loop and waits for it to return
		stopRun func()
	)

	controldata := func(state string) string {
		return fmt.Sprintf(`pg_control version number:            1700
Database cluster state:               %s
Latest checkpoint location:           0/7000028
Latest checkpoint's REDO location:    0/7000028
Latest checkpoint's REDO WAL file:    000000010000000000000007
Latest checkpoint's TimeLineID:       1
WAL block size:                       8192
Bytes per WAL segment:                16777216
`, state)
	}

	getLease := func(ctx context.Context) *coordinationv1.Lease {
		lease, err := kubeClient.CoordinationV1().Leases(namespace).Get(ctx, clusterName, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		return lease
	}

	position := func(ctx context.Context) *utils.LeasePosition {
		value := getLease(ctx).Annotations[utils.LeasePositionAnnotationName]
		if value == "" {
			return nil
		}
		result, err := utils.ParseLeasePosition(value)
		Expect(err).NotTo(HaveOccurred())
		return result
	}

	// A released lease, with this pod as the target: the run loop claims it and
	// renews it, publishing the live position of a running primary.
	BeforeEach(func(ctx context.Context) {
		kubeClient = fake.NewClientset(&coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
			Spec:       coordinationv1.LeaseSpec{HolderIdentity: ptr.To("")},
		})
		instance = postgres.NewInstance().
			WithNamespace(namespace).
			WithPodName(thisPod).
			WithClusterName(clusterName)
		instance.SetCluster(&apiv1.Cluster{Status: apiv1.ClusterStatus{TargetPrimary: thisPod}})
		// One reactor for the whole spec: adding one while the runnable writes
		// the lease races in the fake client
		onUpdate.Store(nil)
		kubeClient.PrependReactor("update", "leases", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if hook := onUpdate.Load(); hook != nil {
				(*hook)(action.(k8stesting.UpdateAction).GetObject().(*coordinationv1.Lease))
			}
			return false, nil, nil
		})
		r = New(kubeClient, instance)
		r.config.RetryPeriod = 10 * time.Millisecond
		r.config.RenewDeadline = 50 * time.Millisecond
		r.config.LeaseDuration = 200 * time.Millisecond
		r.checkStepDown = func(*apiv1.Cluster, string) (bool, error) { return false, nil }
		r.hardStop = func() {}
		pgStopped.Store(false)
		r.queryLivePosition = func(context.Context) (string, string, error) {
			if pgStopped.Load() {
				return "", "", errors.New("connection refused")
			}
			return "0/6032FE8", "000000010000000000000006", nil
		}

		// As in the instance manager, the step-down monitor outlives the run loop
		monitorCtx, cancelMonitor := context.WithCancel(context.Background())
		DeferCleanup(cancelMonitor)
		r.SetMonitorContext(monitorCtx)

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

		Expect(r.Acquire(ctx, r.config)).To(Succeed())
		Eventually(position).WithContext(ctx).Should(HaveField("State", utils.PgDataStateInProduction))
	})

	It("keeps renewing while pg_control is read, then publishes the final position", func(ctx context.Context) {
		// PostgreSQL has stopped: the live position cannot be read any more
		pgStopped.Store(true)
		release := make(chan struct{})
		r.readControldata = func() (string, error) {
			<-release
			return controldata(string(utils.PgDataStateShutDown)), nil
		}

		done := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(done)
			r.PublishFinalPosition(ctx)
		}()

		// The read takes longer than the lease lasts: the lease is still renewed
		renewed := getLease(ctx).Spec.RenewTime.DeepCopy()
		Consistently(done, 3*r.config.LeaseDuration/2).ShouldNot(BeClosed())
		lease := getLease(ctx)
		Expect(lease.Spec.HolderIdentity).To(HaveValue(Equal(thisPod)))
		Expect(lease.Spec.RenewTime.After(renewed.Time)).To(BeTrue(), "the lease must be renewed during the read")

		close(release)
		Eventually(done).Should(BeClosed())
		lease = getLease(ctx)
		Expect(lease.Spec.HolderIdentity).To(HaveValue(Equal(thisPod)))
		Expect(position(ctx)).To(Equal(&utils.LeasePosition{
			LSN:      "0/7000000",
			Timeline: 1,
			State:    utils.PgDataStateShutDown,
			Pod:      thisPod,
		}))

		// Release then publishes the same position, without reading pg_control again
		stopRun()
		r.readControldata = func() (string, error) { return "", errors.New("must not be read again") }
		Expect(r.Release(ctx)).To(Succeed())
		Expect(getLease(ctx).Spec.HolderIdentity).To(HaveValue(BeEmpty()))
		Expect(position(ctx)).To(HaveField("State", utils.PgDataStateShutDown))
	})

	It("stops the step-down monitor once pg_control says PostgreSQL stopped cleanly", func(ctx context.Context) {
		pgStopped.Store(true)
		var hardStops atomic.Int32
		r.hardStop = func() { hardStops.Add(1) }
		// Any stale lease is a step-down from now on
		r.checkStepDown = func(*apiv1.Cluster, string) (bool, error) { return true, nil }
		r.readControldata = func() (string, error) {
			return controldata(string(utils.PgDataStateShutDown)), nil
		}

		r.PublishFinalPosition(ctx)
		// The renewals stop, as when the instance manager exits: the lease gets
		// stale, and only a running monitor would stop the process
		stopRun()

		Consistently(hardStops.Load, 3*r.config.LeaseDuration).Should(BeZero())
	})

	It("tries again a read of pg_control that fails", func(ctx context.Context) {
		pgStopped.Store(true)
		var reads atomic.Int32
		r.readControldata = func() (string, error) {
			if reads.Add(1) == 1 {
				return "", errors.New("exit status 1")
			}
			return controldata(string(utils.PgDataStateShutDown)), nil
		}

		r.PublishFinalPosition(ctx)

		Expect(reads.Load()).To(BeNumerically(">=", 2))
		Expect(position(ctx)).To(HaveField("State", utils.PgDataStateShutDown))
	})

	It("leaves the lease to the release when pg_control hangs for twice the lease duration", func(ctx context.Context) {
		pgStopped.Store(true)
		hang := make(chan struct{})
		DeferCleanup(func() { close(hang) })
		r.readControldata = func() (string, error) {
			<-hang
			return controldata(string(utils.PgDataStateShutDown)), nil
		}

		start := time.Now()
		r.PublishFinalPosition(ctx)

		Expect(time.Since(start)).To(BeNumerically("<", 4*r.config.LeaseDuration))
		Expect(r.finalPosition.Load()).To(BeNil())
		Expect(position(ctx)).To(HaveField("State", utils.PgDataStateInProduction))
	})

	It("waits until a write of the lease returns the final position", func(ctx context.Context) {
		pgStopped.Store(true)
		r.readControldata = func() (string, error) {
			return controldata(string(utils.PgDataStateShutDown)), nil
		}
		// Hold back the writes that carry the final position
		hold := make(chan struct{})
		var held atomic.Bool
		hook := func(lease *coordinationv1.Lease) {
			if strings.Contains(lease.Annotations[utils.LeasePositionAnnotationName], "shut down") {
				held.Store(true)
				<-hold
			}
		}
		onUpdate.Store(&hook)

		done := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(done)
			r.PublishFinalPosition(ctx)
		}()

		Eventually(held.Load).Should(BeTrue())
		Consistently(done, r.config.LeaseDuration/2).ShouldNot(BeClosed())
		// The acknowledgement ends the wait at once: the publication timeout,
		// a lease duration after the read, is still at least half of it away
		close(hold)
		Eventually(done, r.config.LeaseDuration/4).Should(BeClosed())
		Expect(position(ctx)).To(HaveField("State", utils.PgDataStateShutDown))
	})

	It("does nothing during a failover", func(ctx context.Context) {
		instance.SetCluster(&apiv1.Cluster{Status: apiv1.ClusterStatus{
			Phase:         apiv1.PhaseFailOver,
			TargetPrimary: "test-cluster-2",
		}})
		r.readControldata = func() (string, error) {
			return "", errors.New("must not be read during a failover")
		}

		r.PublishFinalPosition(ctx)

		Expect(r.finalPosition.Load()).To(BeNil())
	})

	It("does nothing once the lease was yielded", func(ctx context.Context) {
		r.Yield(ctx)
		r.readControldata = func() (string, error) {
			return "", errors.New("must not be read after a yield")
		}

		r.PublishFinalPosition(ctx)

		Expect(r.finalPosition.Load()).To(BeNil())
	})

	It("leaves the position to Release when PostgreSQL did not stop cleanly", func(ctx context.Context) {
		r.readControldata = func() (string, error) {
			return controldata(string(utils.PgDataStateInProduction)), nil
		}

		r.PublishFinalPosition(ctx)

		Expect(r.finalPosition.Load()).To(BeNil())
		Expect(position(ctx)).To(HaveField("State", utils.PgDataStateInProduction))
	})

	It("does nothing while the instance manager is upgrading in place", func(ctx context.Context) {
		instance.InstanceManagerIsUpgrading.Store(true)
		DeferCleanup(func() { instance.InstanceManagerIsUpgrading.Store(false) })
		r.readControldata = func() (string, error) {
			return "", errors.New("must not be read during an upgrade")
		}

		r.PublishFinalPosition(ctx)

		Expect(r.finalPosition.Load()).To(BeNil())
	})
})

var _ = Describe("Runnable.finalPositionWait", func() {
	const thisPod = "test-cluster-1"

	DescribeTable("waits for the final position as long as the transition allows",
		func(target string, maxSwitchoverDelay int32, expected time.Duration) {
			instance := postgres.NewInstance().WithPodName(thisPod)
			instance.SetCluster(&apiv1.Cluster{
				Spec:   apiv1.ClusterSpec{MaxSwitchoverDelay: maxSwitchoverDelay},
				Status: apiv1.ClusterStatus{TargetPrimary: target},
			})
			r := New(fake.NewClientset(), instance)
			r.config.LeaseDuration = 15 * time.Second

			Expect(r.finalPositionWait()).To(Equal(expected))
		},
		Entry("this pod is the target", thisPod, int32(3600), 30*time.Second),
		Entry("a failover is pending", apiv1.PendingFailoverMarker, int32(3600), 30*time.Second),
		Entry("a switchover to another pod", "test-cluster-2", int32(3600), time.Hour),
		Entry("a switchover shorter than twice the lease", "test-cluster-2", int32(10), 30*time.Second),
	)
})
