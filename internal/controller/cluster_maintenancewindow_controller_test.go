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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// rejectingValidator is a cluster validator rejecting everything
type rejectingValidator struct{}

func (rejectingValidator) ValidateCreate(context.Context, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, errors.New("not valid")
}

func (rejectingValidator) ValidateUpdate(context.Context, *apiv1.Cluster, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, errors.New("not valid")
}

func (rejectingValidator) ValidateDelete(context.Context, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, errors.New("not valid")
}

var _ = Describe("MaintenanceWindowReconciler", func() {
	const (
		namespace   = "maintenance-window-test"
		clusterName = "test-cluster"
	)

	var (
		k8sClient k8client.Client
		recorder  *record.FakeRecorder
		cluster   *apiv1.Cluster
		now       time.Time
	)

	// 2026-12-19 is a Saturday: its window of 02:00-08:00 reserves 3 hours
	weekend := apiv1.MaintenanceWindow{DaysOfWeek: []int{0, 6}, StartAt: "02:00", EndAt: "08:00"}
	pendingSince := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)

	at := func(value string) time.Time {
		GinkgoHelper()
		result, err := time.Parse(time.RFC3339, value)
		Expect(err).ToNot(HaveOccurred())
		return result
	}

	newCluster := func() *apiv1.Cluster {
		return &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
			Spec: apiv1.ClusterSpec{
				RolloutStrategy:    &apiv1.RolloutStrategy{Approval: apiv1.RolloutApprovalBeforeRollout},
				MaintenanceWindows: []apiv1.MaintenanceWindow{weekend},
			},
			Status: apiv1.ClusterStatus{
				Conditions: []metav1.Condition{{
					Type:               string(apiv1.ConditionPendingRestart),
					Status:             metav1.ConditionTrue,
					Reason:             string(apiv1.ConditionReasonPostgresRestartRequired),
					Message:            "a parameter changed",
					LastTransitionTime: metav1.NewTime(pendingSince),
				}},
			},
		}
	}

	// reconcile runs the reconciler on the cluster, as stored in the client,
	// at the passed moment
	reconcile := func(admission *guard.Admission[*apiv1.Cluster]) (ctrl.Result, error) {
		reconciler := &MaintenanceWindowReconciler{
			Client:    k8sClient,
			Scheme:    k8sClient.Scheme(),
			Recorder:  recorder,
			Admission: admission,
			now:       func() time.Time { return now },
		}
		return reconciler.Reconcile(context.Background(), ctrl.Request{
			NamespacedName: types.NamespacedName{Namespace: namespace, Name: clusterName},
		})
	}

	// stored returns the cluster as the client has it
	stored := func() *apiv1.Cluster {
		GinkgoHelper()
		var result apiv1.Cluster
		Expect(k8sClient.Get(context.Background(), k8client.ObjectKeyFromObject(cluster), &result)).To(Succeed())
		return &result
	}

	// start stores the cluster in the client
	start := func() {
		GinkgoHelper()
		k8sClient = fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			WithStatusSubresource(cluster).
			Build()
	}

	BeforeEach(func() {
		recorder = record.NewFakeRecorder(10)
		cluster = newCluster()
		now = at("2026-12-19T03:00:00Z")
	})

	When("a window is open", func() {
		JustBeforeEach(func() {
			start()
		})

		It("approves the pending restart, and tells it", func() {
			result, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))

			authorizedAt := stored().Status.RestartAuthorizedAt
			Expect(authorizedAt).ToNot(BeNil())
			Expect(authorizedAt.Time).To(BeTemporally("==", pendingSince))
			Expect(stored().IsRestartAuthorized()).To(BeTrue())

			Expect(recorder.Events).To(Receive(ContainSubstring("MaintenanceWindowApproval")))
		})

		It("approves the same restart once", func() {
			_, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(recorder.Events).To(HaveLen(1))

			_, err = reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(recorder.Events).To(HaveLen(1))
		})

		It("does not touch the annotation of the user", func() {
			_, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored().Annotations).ToNot(HaveKey(utils.RestartAuthorizedAtAnnotationName))
		})

		It("approves the following restart too, as it is another transition", func() {
			_, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())

			later := metav1.NewTime(pendingSince.Add(30 * time.Minute))
			current := stored()
			current.Status.Conditions[0].LastTransitionTime = later
			Expect(k8sClient.Status().Update(context.Background(), current)).To(Succeed())
			Expect(stored().IsRestartAuthorized()).To(BeFalse())

			_, err = reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored().Status.RestartAuthorizedAt.Time).To(BeTemporally("==", later.Time))
			Expect(stored().IsRestartAuthorized()).To(BeTrue())
		})

		It("leaves alone a cluster whose restart the user already approved", func() {
			current := stored()
			current.Annotations = map[string]string{
				utils.RestartAuthorizedAtAnnotationName: pendingSince.Format(time.RFC3339),
			}
			Expect(k8sClient.Update(context.Background(), current)).To(Succeed())

			_, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stored().Status.RestartAuthorizedAt).To(BeNil())
			Expect(recorder.Events).To(BeEmpty())
		})

		It("leaves alone a cluster that the validation rejects", func() {
			result, err := reconcile(&guard.Admission[*apiv1.Cluster]{Validator: rejectingValidator{}})
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(stored().Status.RestartAuthorizedAt).To(BeNil())
			Expect(recorder.Events).To(BeEmpty())
		})
	})

	DescribeTable("approves nothing, and waits for the next window",
		func(moment string, expectedWait time.Duration) {
			now = at(moment)
			start()

			result, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(expectedWait))
			Expect(stored().Status.RestartAuthorizedAt).To(BeNil())
			Expect(stored().IsRestartAuthorized()).To(BeFalse())
			Expect(recorder.Events).To(BeEmpty())
		},
		Entry("before the window", "2026-12-19T00:30:00Z", 90*time.Minute),
		Entry("during the reserved time of the window", "2026-12-19T05:00:00Z", 21*time.Hour),
		Entry("after the window", "2026-12-19T09:00:00Z", 17*time.Hour),
		Entry("on a day with no window", "2026-12-17T02:30:00Z", 48*time.Hour-30*time.Minute),
	)

	DescribeTable("has nothing to do",
		func(change func(*apiv1.Cluster)) {
			change(cluster)
			start()

			result, err := reconcile(nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
			Expect(stored().Status.RestartAuthorizedAt).To(BeNil())
			Expect(recorder.Events).To(BeEmpty())
		},
		Entry("when nothing is pending", func(c *apiv1.Cluster) {
			c.Status.Conditions[0].Status = metav1.ConditionFalse
		}),
		Entry("when the condition is missing", func(c *apiv1.Cluster) {
			c.Status.Conditions = nil
		}),
		Entry("without maintenance windows", func(c *apiv1.Cluster) {
			c.Spec.MaintenanceWindows = nil
		}),
		Entry("when approval is not required", func(c *apiv1.Cluster) {
			c.Spec.RolloutStrategy.Approval = apiv1.RolloutApprovalNotRequired
		}),
		Entry("when the cluster is being deleted", func(c *apiv1.Cluster) {
			c.DeletionTimestamp = ptr.To(metav1.Now())
			c.Finalizers = []string{"test"}
		}),
		Entry("when the reserved time takes the whole window", func(c *apiv1.Cluster) {
			c.Spec.MaintenanceWindows[0].ReservedHours = ptr.To(int32(6))
		}),
	)

	It("does nothing for a cluster that does not exist", func() {
		start()
		Expect(k8sClient.Delete(context.Background(), cluster)).To(Succeed())

		result, err := reconcile(nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))
	})
})

var _ = Describe("maintenanceWindowPredicate", func() {
	pendingSince := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)

	newCluster := func() *apiv1.Cluster {
		return &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Generation: 1},
			Spec: apiv1.ClusterSpec{
				MaintenanceWindows: []apiv1.MaintenanceWindow{
					{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "08:00"},
				},
			},
			Status: apiv1.ClusterStatus{
				Conditions: []metav1.Condition{{
					Type:               string(apiv1.ConditionPendingRestart),
					Status:             metav1.ConditionTrue,
					LastTransitionTime: metav1.NewTime(pendingSince),
				}},
			},
		}
	}

	DescribeTable("on update",
		func(change func(*apiv1.Cluster), expected bool) {
			oldCluster := newCluster()
			newerCluster := newCluster()
			change(newerCluster)
			Expect(maintenanceWindowPredicate.Update(event.UpdateEvent{
				ObjectOld: oldCluster,
				ObjectNew: newerCluster,
			})).To(Equal(expected))
		},
		Entry("ignores a change of the status that doesn't matter",
			func(c *apiv1.Cluster) { c.Status.Phase = "something" }, false),
		Entry("ignores a change of the message of the condition",
			func(c *apiv1.Cluster) { c.Status.Conditions[0].Message = "another message" }, false),
		Entry("follows a change of the spec",
			func(c *apiv1.Cluster) { c.Generation = 2 }, true),
		Entry("follows a restart becoming pending",
			func(c *apiv1.Cluster) {
				c.Status.Conditions[0].LastTransitionTime = metav1.NewTime(pendingSince.Add(time.Hour))
			}, true),
		Entry("follows the restart no longer being pending",
			func(c *apiv1.Cluster) { c.Status.Conditions[0].Status = metav1.ConditionFalse }, true),
		Entry("follows the approval of the user",
			func(c *apiv1.Cluster) {
				c.Annotations = map[string]string{utils.RestartAuthorizedAtAnnotationName: "2026-12-19T01:00:00Z"}
			}, true),
		Entry("follows the approval of the operator",
			func(c *apiv1.Cluster) { c.Status.RestartAuthorizedAt = ptr.To(metav1.NewTime(pendingSince)) }, true),
		Entry("ignores a cluster without windows, whatever changes",
			func(c *apiv1.Cluster) {
				c.Spec.MaintenanceWindows = nil
				c.Generation = 2
			}, false),
	)

	It("follows the creation of a cluster with windows only", func() {
		Expect(maintenanceWindowPredicate.Create(event.CreateEvent{Object: newCluster()})).To(BeTrue())
		Expect(maintenanceWindowPredicate.Create(event.CreateEvent{Object: &apiv1.Cluster{}})).To(BeFalse())
	})

	It("ignores the deletion of a cluster", func() {
		Expect(maintenanceWindowPredicate.Delete(event.DeleteEvent{Object: newCluster()})).To(BeFalse())
	})
})
