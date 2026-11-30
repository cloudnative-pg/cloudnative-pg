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

package status

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Status transactions", func() {
	Describe("SetClusterReadyCondition", func() {
		It("sets ready condition to true when phase is healthy", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Generation: 3,
				},
				Status: apiv1.ClusterStatus{
					Phase: apiv1.PhaseHealthy,
				},
			}

			SetClusterReadyCondition(cluster)

			Expect(cluster.Status.Conditions).To(HaveLen(1))
			condition := cluster.Status.Conditions[0]
			Expect(condition.Type).To(Equal(string(apiv1.ConditionClusterReady)))
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.Reason).To(Equal(string(apiv1.ClusterReady)))
			Expect(condition.Message).To(Equal("Cluster is Ready"))
			Expect(condition.ObservedGeneration).To(Equal(int64(3)))
		})

		It("sets ready condition to false when phase is not healthy", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Generation: 5,
				},
				Status: apiv1.ClusterStatus{
					Phase: apiv1.PhaseMajorUpgrade,
				},
			}

			SetClusterReadyCondition(cluster)

			Expect(cluster.Status.Conditions).To(HaveLen(1))
			condition := cluster.Status.Conditions[0]
			Expect(condition.Type).To(Equal(string(apiv1.ConditionClusterReady)))
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(string(apiv1.ClusterIsNotReady)))
			Expect(condition.Message).To(Equal("Cluster Is Not Ready"))
			Expect(condition.ObservedGeneration).To(Equal(int64(5)))
		})

		DescribeTable("mirrors the Ready condition's observed generation in the status",
			func(phase string, generation int64, readyStatus metav1.ConditionStatus) {
				cluster := &apiv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{
						Generation: generation,
					},
					Status: apiv1.ClusterStatus{
						Phase: phase,
					},
				}

				SetClusterReadyCondition(cluster)

				Expect(cluster.Status.Conditions).To(HaveLen(1))
				condition := cluster.Status.Conditions[0]
				Expect(condition.Status).To(Equal(readyStatus))
				Expect(condition.ObservedGeneration).To(Equal(generation))
				Expect(cluster.Status.ObservedGeneration).To(Equal(condition.ObservedGeneration))
			},
			Entry("when the cluster is ready", apiv1.PhaseHealthy, int64(3), metav1.ConditionTrue),
			Entry("when the cluster is not ready", apiv1.PhaseMajorUpgrade, int64(5), metav1.ConditionFalse),
		)

		It("refreshes the observed generation when the status does not change", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Generation: 1,
				},
				Status: apiv1.ClusterStatus{
					Phase: apiv1.PhaseHealthy,
				},
			}

			SetClusterReadyCondition(cluster)
			Expect(cluster.Status.Conditions).To(HaveLen(1))
			Expect(cluster.Status.Conditions[0].Status).To(Equal(metav1.ConditionTrue))
			Expect(cluster.Status.Conditions[0].ObservedGeneration).To(Equal(int64(1)))

			cluster.Generation = 2
			SetClusterReadyCondition(cluster)

			Expect(cluster.Status.Conditions).To(HaveLen(1))
			condition := cluster.Status.Conditions[0]
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
			Expect(condition.ObservedGeneration).To(Equal(int64(2)))
			Expect(cluster.Status.ObservedGeneration).To(Equal(condition.ObservedGeneration))
		})

		It("updates the condition's observed generation when the generation changes", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Generation: 1,
				},
				Status: apiv1.ClusterStatus{
					Phase: apiv1.PhaseHealthy,
				},
			}

			SetClusterReadyCondition(cluster)
			Expect(cluster.Status.Conditions[0].ObservedGeneration).To(Equal(int64(1)))

			cluster.Generation = 2
			cluster.Status.Phase = apiv1.PhaseMajorUpgrade
			SetClusterReadyCondition(cluster)

			Expect(cluster.Status.Conditions).To(HaveLen(1))
			condition := cluster.Status.Conditions[0]
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.ObservedGeneration).To(Equal(int64(2)))
		})

		It("initializes conditions slice if nil", func() {
			cluster := &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					Phase:      apiv1.PhaseHealthy,
					Conditions: nil,
				},
			}

			SetClusterReadyCondition(cluster)

			Expect(cluster.Status.Conditions).ToNot(BeNil())
			Expect(cluster.Status.Conditions).To(HaveLen(1))
		})
	})

	Describe("SetPhase", func() {
		It("sets the cluster phase and reason", func() {
			cluster := &apiv1.Cluster{}

			SetPhase(apiv1.PhaseMajorUpgrade, "Upgrading to version 17")(cluster)

			Expect(cluster.Status.Phase).To(Equal(apiv1.PhaseMajorUpgrade))
			Expect(cluster.Status.PhaseReason).To(Equal("Upgrading to version 17"))
		})
	})

	Describe("SetImage", func() {
		It("sets the cluster image", func() {
			cluster := &apiv1.Cluster{}

			SetImage("ghcr.io/cloudnative-pg/postgresql:17.2")(cluster)

			Expect(cluster.Status.Image).To(Equal("ghcr.io/cloudnative-pg/postgresql:17.2"))
		})
	})

	Describe("SetPGDataImageInfo", func() {
		It("sets the PGData image info", func() {
			cluster := &apiv1.Cluster{}
			imageInfo := &apiv1.ImageInfo{
				Image:        "ghcr.io/cloudnative-pg/postgresql:17.2",
				MajorVersion: 17,
			}

			SetPGDataImageInfo(imageInfo)(cluster)

			Expect(cluster.Status.PGDataImageInfo).ToNot(BeNil())
			Expect(cluster.Status.PGDataImageInfo.Image).To(Equal("ghcr.io/cloudnative-pg/postgresql:17.2"))
			Expect(cluster.Status.PGDataImageInfo.MajorVersion).To(Equal(17))
		})
	})

	Describe("SetTargetPGDataImageInfo", func() {
		It("sets the target image info during an upgrade", func() {
			cluster := &apiv1.Cluster{}
			imageInfo := &apiv1.ImageInfo{
				Image:        "ghcr.io/cloudnative-pg/postgresql:17.2",
				MajorVersion: 17,
			}

			SetTargetPGDataImageInfo(imageInfo)(cluster)

			Expect(cluster.Status.TargetPGDataImageInfo).ToNot(BeNil())
			Expect(cluster.Status.TargetPGDataImageInfo.Image).To(Equal("ghcr.io/cloudnative-pg/postgresql:17.2"))
			Expect(cluster.Status.TargetPGDataImageInfo.MajorVersion).To(Equal(17))
		})

		It("clears the target image info when passed nil", func() {
			cluster := &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					TargetPGDataImageInfo: &apiv1.ImageInfo{
						Image:        "ghcr.io/cloudnative-pg/postgresql:17.2",
						MajorVersion: 17,
					},
				},
			}

			SetTargetPGDataImageInfo(nil)(cluster)

			Expect(cluster.Status.TargetPGDataImageInfo).To(BeNil())
		})
	})

	Describe("SetTimelineID", func() {
		It("sets the cluster timeline ID", func() {
			cluster := &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					TimelineID: 5,
				},
			}

			SetTimelineID(10)(cluster)
			Expect(cluster.Status.TimelineID).To(Equal(10))
		})
	})
})
