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
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("buildCacheOptions", func() {
	findByObject := func(opts cache.Options, match func(any) bool) (cache.ByObject, bool) {
		for obj, byObj := range opts.ByObject {
			if match(obj) {
				return byObj, true
			}
		}
		return cache.ByObject{}, false
	}

	It("filters Jobs to those carrying the cluster label", func() {
		opts, err := buildCacheOptions(&configuration.Data{})
		Expect(err).ToNot(HaveOccurred())

		jobFilter, found := findByObject(opts, func(obj any) bool {
			_, ok := obj.(*batchv1.Job)
			return ok
		})
		Expect(found).To(BeTrue())
		Expect(jobFilter.Label).ToNot(BeNil())
		Expect(jobFilter.Label.Matches(labels.Set{utils.ClusterLabelName: "cluster-example"})).To(BeTrue())
		Expect(jobFilter.Label.Matches(labels.Set{"app": "batch-worker"})).To(BeFalse())
		Expect(jobFilter.Label.Matches(labels.Set{})).To(BeFalse())
	})

	It("configures a Pod transform", func() {
		opts, err := buildCacheOptions(&configuration.Data{})
		Expect(err).ToNot(HaveOccurred())

		podFilter, found := findByObject(opts, func(obj any) bool {
			_, ok := obj.(*corev1.Pod)
			return ok
		})
		Expect(found).To(BeTrue())
		Expect(podFilter.Transform).ToNot(BeNil())
	})

	It("scopes EndpointSlices to the operator namespace when set", func() {
		opts, err := buildCacheOptions(&configuration.Data{OperatorNamespace: "cnpg-system"})
		Expect(err).ToNot(HaveOccurred())

		epFilter, found := findByObject(opts, func(obj any) bool {
			_, ok := obj.(*discoveryv1.EndpointSlice)
			return ok
		})
		Expect(found).To(BeTrue())
		Expect(epFilter.Namespaces).To(HaveKey("cnpg-system"))

		optsWithoutNS, err := buildCacheOptions(&configuration.Data{})
		Expect(err).ToNot(HaveOccurred())
		_, found = findByObject(optsWithoutNS, func(obj any) bool {
			_, ok := obj.(*discoveryv1.EndpointSlice)
			return ok
		})
		Expect(found).To(BeFalse())
	})
})

var _ = Describe("trimExternalPod", func() {
	It("keeps CNPG-labeled Pods untouched", func() {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "cluster-example-1",
				Namespace:   "default",
				Labels:      map[string]string{utils.ClusterLabelName: "cluster-example"},
				Annotations: map[string]string{"example.com/annotation": "keep"},
			},
			Spec: corev1.PodSpec{
				NodeName:   "node-1",
				Containers: []corev1.Container{{Name: "postgres", Image: "postgres:17"}},
			},
			Status: corev1.PodStatus{
				Phase:  corev1.PodRunning,
				PodIPs: []corev1.PodIP{{IP: "10.0.0.1"}},
			},
		}

		res, err := trimExternalPod(pod)
		Expect(err).ToNot(HaveOccurred())
		Expect(res).To(BeIdenticalTo(pod))
	})

	It("keeps Cluster-owned Pods untouched even without the cluster label", func() {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example-1",
				Namespace: "default",
				OwnerReferences: []metav1.OwnerReference{
					{
						APIVersion: apiv1.SchemeGroupVersion.String(),
						Kind:       apiv1.ClusterKind,
						Name:       "cluster-example",
						Controller: ptr.To(true),
					},
				},
			},
			Spec: corev1.PodSpec{
				NodeName:   "node-1",
				Containers: []corev1.Container{{Name: "postgres", Image: "postgres:17"}},
			},
		}

		res, err := trimExternalPod(pod)
		Expect(err).ToNot(HaveOccurred())
		Expect(res).To(BeIdenticalTo(pod))
	})

	It("strips heavy fields from external Pods while retaining podSelectorRefs fields", func() {
		now := metav1.NewTime(time.Now().Truncate(time.Second))
		ownerRefs := []metav1.OwnerReference{
			{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "batch-job-1",
				Controller: ptr.To(true),
			},
		}
		pod := &corev1.Pod{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "v1",
				Kind:       "Pod",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:              "worker-abc",
				Namespace:         "batch",
				UID:               types.UID("uid-123"),
				ResourceVersion:   "42",
				Labels:            map[string]string{"app": "worker"},
				Annotations:       map[string]string{"large": "payload"},
				DeletionTimestamp: &now,
				OwnerReferences:   ownerRefs,
				ManagedFields:     []metav1.ManagedFieldsEntry{{Manager: "kube-controller-manager"}},
			},
			Spec: corev1.PodSpec{
				NodeName: "node-2",
				Containers: []corev1.Container{
					{
						Name:    "worker",
						Image:   "busybox",
						Command: []string{"sh", "-c", "echo large inline script"},
					},
				},
			},
			Status: corev1.PodStatus{
				Phase:  corev1.PodRunning,
				PodIP:  "10.0.0.2",
				PodIPs: []corev1.PodIP{{IP: "10.0.0.2"}, {IP: "fd00::2"}},
				Conditions: []corev1.PodCondition{
					{Type: corev1.PodReady, Status: corev1.ConditionTrue},
				},
			},
		}

		res, err := trimExternalPod(pod)
		Expect(err).ToNot(HaveOccurred())

		trimmed, ok := res.(*corev1.Pod)
		Expect(ok).To(BeTrue())
		Expect(trimmed.TypeMeta).To(Equal(pod.TypeMeta))
		Expect(trimmed.Name).To(Equal("worker-abc"))
		Expect(trimmed.Namespace).To(Equal("batch"))
		Expect(trimmed.UID).To(Equal(types.UID("uid-123")))
		Expect(trimmed.ResourceVersion).To(Equal("42"))
		Expect(trimmed.Labels).To(Equal(map[string]string{"app": "worker"}))
		Expect(trimmed.DeletionTimestamp).To(Equal(&now))
		Expect(trimmed.OwnerReferences).To(Equal(ownerRefs))
		Expect(trimmed.Status.PodIPs).To(Equal([]corev1.PodIP{{IP: "10.0.0.2"}, {IP: "fd00::2"}}))

		Expect(trimmed.Annotations).To(BeNil())
		Expect(trimmed.ManagedFields).To(BeNil())
		Expect(trimmed.Spec).To(Equal(corev1.PodSpec{}))
		Expect(trimmed.Status.Phase).To(BeEmpty())
		Expect(trimmed.Status.Conditions).To(BeNil())

		// Verify idempotency.
		res2, err := trimExternalPod(trimmed)
		Expect(err).ToNot(HaveOccurred())
		Expect(res2).To(Equal(trimmed))
	})

	It("passes non-Pod objects through untouched", func() {
		tombstone := toolscache.DeletedFinalStateUnknown{Key: "default/worker-abc"}
		res, err := trimExternalPod(tombstone)
		Expect(err).ToNot(HaveOccurred())
		Expect(res).To(Equal(tombstone))
	})
})
