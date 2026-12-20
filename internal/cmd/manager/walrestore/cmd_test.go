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

package walrestore

import (
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Function isStreamingAvailable", func() {
	It("returns false if cluster is nil", func() {
		Expect(isStreamingAvailable(nil, "testPod")).To(BeFalse())
	})

	It("returns true if current primary does not match the given pod name", func() {
		cluster := apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primaryPod",
			},
		}
		Expect(isStreamingAvailable(&cluster, "replicaPod")).To(BeTrue())
	})

	It("returns false if current primary matches the given pod name and this is not a replica cluster", func() {
		cluster := apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primaryPod",
			},
		}
		Expect(isStreamingAvailable(&cluster, "primaryPod")).To(BeFalse())
	})

	It("returns false if there are not connection parameters and this is a replica cluster", func() {
		cluster := apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primaryPod",
			},
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "clusterSource",
					},
				},
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "clusterSource",
				},
			},
		}
		Expect(isStreamingAvailable(&cluster, "primaryPod")).To(BeFalse())
	})

	It("returns false if this is a replica cluster, "+
		"but replica cluster source does not match external cluster name", func() {
		cluster := apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primaryPod",
			},
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "wrongNameClusterSource",
					},
				},
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "clusterSource",
				},
			},
		}
		Expect(isStreamingAvailable(&cluster, "primaryPod")).To(BeFalse())
	})

	It("returns true if the external cluster has streaming connection and this is a replica cluster", func() {
		cluster := apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primaryPod",
			},
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name:                 "clusterSource",
						ConnectionParameters: map[string]string{"dbname": "test"},
					},
				},
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "clusterSource",
				},
			},
		}
		Expect(isStreamingAvailable(&cluster, "primaryPod")).To(BeTrue())
	})
})

var _ = Describe("Function isNativeBarmanCloudRequested", func() {
	const (
		primaryPod = "cluster-example-1"
		replicaPod = "cluster-example-2"
	)

	objectStore := &apiv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://bucket/path"}

	newCluster := func(replicaCluster, inBackup, inSource, sourceHasPlugin bool) *apiv1.Cluster {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{{Name: "origin"}},
			},
			Status: apiv1.ClusterStatus{CurrentPrimary: primaryPod},
		}
		if replicaCluster {
			cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
				Enabled: ptr.To(true),
				Source:  "origin",
			}
		}
		if inBackup {
			cluster.Spec.Backup = &apiv1.BackupConfiguration{BarmanObjectStore: objectStore}
		}
		if inSource {
			cluster.Spec.ExternalClusters[0].BarmanObjectStore = objectStore
		}
		if sourceHasPlugin {
			cluster.Spec.ExternalClusters[0].PluginConfiguration = &apiv1.PluginConfiguration{
				Name: "barman-cloud.cloudnative-pg.io",
			}
		}
		return cluster
	}

	DescribeTable("tells if the WAL files should come from the native support",
		func(replicaCluster, inBackup, inSource, sourceHasPlugin bool, podName string, expected bool) {
			cluster := newCluster(replicaCluster, inBackup, inSource, sourceHasPlugin)
			Expect(isNativeBarmanCloudRequested(cluster, podName)).To(Equal(expected))
		},
		Entry("cluster without object stores", false, false, false, false, replicaPod, false),
		Entry("cluster archiving to an object store", false, true, false, false, replicaPod, true),
		Entry("cluster with an object store left by a past recovery", false, false, true, false, replicaPod, false),
		Entry("designated primary following an object store", true, false, true, false, primaryPod, true),
		Entry("designated primary following its source through a plugin", true, false, true, true, primaryPod, false),
		Entry("designated primary streaming from its source", true, false, false, false, primaryPod, false),
		Entry("replica of a replica cluster following an object store", true, false, true, false, replicaPod, false),
	)
})

var _ = Describe("validateTimelineHistoryFile", func() {
	It("should allow regular WAL files to pass through", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     5,
			},
		}

		err := validateTimelineHistoryFile(ctx, "000000010000000000000001", cluster, "replica-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow invalid history filenames to pass through", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     5,
			},
		}

		err := validateTimelineHistoryFile(ctx, "invalid.history", cluster, "replica-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow primary to download any timeline", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     5,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000064.history", cluster, "primary-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow target primary (being promoted) to download any timeline", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "old-primary",
				TargetPrimary:  "new-primary",
				TimelineID:     5,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000064.history", cluster, "new-primary")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow replica to download current timeline", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     33,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000021.history", cluster, "replica-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow replica to download past timeline", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     33,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000010.history", cluster, "replica-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should reject future timeline for replica", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     33,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000022.history", cluster, "replica-pod")
		Expect(err).To(Equal(ErrWALNotFound))
	})

	It("should reject future timeline for replica with large timeline difference", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     5,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000064.history", cluster, "replica-pod")
		Expect(err).To(Equal(ErrWALNotFound))
	})

	It("should reject a future timeline history file for an established replica",
		func(ctx SpecContext) {
			cluster := &apiv1.Cluster{
				Status: apiv1.ClusterStatus{
					CurrentPrimary: "primary-pod",
					TargetPrimary:  "primary-pod",
					TimelineID:     20,
				},
			}

			err := validateTimelineHistoryFile(ctx, "00000015.history", cluster, "replica-pod")
			Expect(err).To(Equal(ErrWALNotFound))
		})

	It("should allow any history file when cluster timeline is not yet established", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "primary-pod",
				TimelineID:     0,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000014.history", cluster, "replica-pod")
		Expect(err).ToNot(HaveOccurred())
	})

	It("should allow any history file when no primary has been elected yet (empty cluster status)", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			Status: apiv1.ClusterStatus{
				TimelineID: 0,
			},
		}

		err := validateTimelineHistoryFile(ctx, "00000014.history", cluster, "restore-pod")
		Expect(err).ToNot(HaveOccurred())
	})
})
