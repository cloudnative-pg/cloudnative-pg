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

package specs

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("The version label while a major version upgrade waits", func() {
	// The requested image belongs to PostgreSQL 18, the data to PostgreSQL 17
	cluster := apiv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "thistest", Namespace: "default"},
		Spec: apiv1.ClusterSpec{
			Instances: 3,
			ImageName: "postgres:18.0",
		},
		Status: apiv1.ClusterStatus{
			Image: "postgres:17.5",
			PGDataImageInfo: &apiv1.ImageInfo{
				Image:        "postgres:17.5",
				MajorVersion: 17,
			},
		},
	}

	DescribeTable("is the major version of the data",
		func(labels func() map[string]string) {
			Expect(labels()).To(HaveKeyWithValue(utils.KubernetesAppVersionLabelName, "17"))
		},
		Entry("on the any service", func() map[string]string {
			return CreateClusterAnyService(cluster).Labels
		}),
		Entry("on the read service", func() map[string]string {
			return CreateClusterReadService(cluster).Labels
		}),
		Entry("on the read-only service", func() map[string]string {
			return CreateClusterReadOnlyService(cluster).Labels
		}),
		Entry("on the read-write service", func() map[string]string {
			return CreateClusterReadWriteService(cluster).Labels
		}),
		Entry("on the PodDisruptionBudget of the replicas", func() map[string]string {
			return BuildReplicasPodDisruptionBudget(&cluster).Labels
		}),
		Entry("on the PodDisruptionBudget of the primary", func() map[string]string {
			return BuildPrimaryPodDisruptionBudget(&cluster).Labels
		}),
		Entry("on the PodMonitor", func() map[string]string {
			return NewClusterPodMonitorManager(&cluster).BuildPodMonitor().Labels
		}),
		Entry("on an instance", func() map[string]string {
			pod, err := NewInstance(context.Background(), cluster, 1)
			Expect(err).ToNot(HaveOccurred())
			return pod.Labels
		}),
	)
})
