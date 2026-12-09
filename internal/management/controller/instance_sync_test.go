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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	pgpostgres "github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("updateFailoverQuorumObject", func() {
	It("keeps the status empty on the designated primary of a replica cluster", func(ctx context.Context) {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "origin",
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Method:         apiv1.SynchronousReplicaConfigurationMethodAny,
						Number:         1,
						FailoverQuorum: true,
					},
				},
			},
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "cluster-1",
				TargetPrimary:  "cluster-1",
			},
		}

		// The status left by this instance when the cluster was not a replica
		failoverQuorum := &apiv1.FailoverQuorum{
			ObjectMeta: metav1.ObjectMeta{Name: cluster.Name, Namespace: cluster.Namespace},
			Status: apiv1.FailoverQuorumStatus{
				Method:        "ANY",
				Primary:       "cluster-1",
				StandbyNumber: 1,
				StandbyNames:  []string{"cluster-2", "cluster-3"},
			},
		}

		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(failoverQuorum).
			WithStatusSubresource(&apiv1.FailoverQuorum{}).
			Build()

		// There is no PostgreSQL behind this instance: the WAL position
		// can't be read on an instance in recovery, and must not be asked
		r := &InstanceReconciler{
			client:                fakeClient,
			instance:              postgres.NewInstance().WithPodName("cluster-1"),
			syncStandbysEffective: true,
		}

		waiting, err := r.updateFailoverQuorumObject(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(waiting).To(BeFalse())
		Expect(r.syncStandbysEffective).To(BeFalse())

		var updated apiv1.FailoverQuorum
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(failoverQuorum), &updated)).To(Succeed())
		Expect(updated.Status).To(Equal(apiv1.FailoverQuorumStatus{}))
	})
})

var _ = Describe("resetFailoverQuorumObject", func() {
	It("resets the status when it can't tell if the reload changes the standbys", func(ctx context.Context) {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Method:         apiv1.SynchronousReplicaConfigurationMethodAny,
						Number:         1,
						FailoverQuorum: true,
					},
				},
			},
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "cluster-1",
				TargetPrimary:  "cluster-1",
			},
		}

		failoverQuorum := &apiv1.FailoverQuorum{
			ObjectMeta: metav1.ObjectMeta{Name: cluster.Name, Namespace: cluster.Namespace},
			Status: apiv1.FailoverQuorumStatus{
				Method:        "ANY",
				Primary:       "cluster-1",
				StandbyNumber: 1,
				StandbyNames:  []string{"cluster-2", "cluster-3"},
			},
		}

		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(failoverQuorum).
			WithStatusSubresource(&apiv1.FailoverQuorum{}).
			Build()

		// There is no PostgreSQL behind this instance: reading the
		// synchronous replication configuration fails
		r := &InstanceReconciler{
			client:   fakeClient,
			instance: postgres.NewInstance().WithPodName("cluster-1"),
		}
		_, err := r.reloadKeepsFailoverQuorumStatus(ctx, cluster)
		Expect(err).To(HaveOccurred())

		Expect(r.resetFailoverQuorumObject(ctx, cluster)).To(Succeed())

		var updated apiv1.FailoverQuorum
		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(failoverQuorum), &updated)).To(Succeed())
		Expect(updated.Status).To(Equal(apiv1.FailoverQuorumStatus{}))
	})
})

var _ = Describe("failoverQuorumStatusSurvivesReload", func() {
	r := &InstanceReconciler{instance: postgres.NewInstance().WithPodName("cluster-1")}

	// The primary is listed in the configuration and left out of the status
	config := func(method string, number int, names ...string) *pgpostgres.SynchronousStandbyNamesConfig {
		return &pgpostgres.SynchronousStandbyNamesConfig{Method: method, NumSync: number, StandbyNames: names}
	}
	published := apiv1.FailoverQuorumStatus{
		Method:        "FIRST",
		Primary:       "cluster-1",
		StandbyNumber: 1,
		StandbyNames:  []string{"cluster-2", "cluster-3"},
	}
	inForce := config("FIRST", 1, "cluster-2", "cluster-3", "cluster-1")
	empty := apiv1.FailoverQuorumStatus{}
	oldPrimary := published
	oldPrimary.Primary = "cluster-0"

	DescribeTable("decisions",
		func(
			published apiv1.FailoverQuorumStatus,
			inForce *pgpostgres.SynchronousStandbyNamesConfig,
			inFiles *pgpostgres.SynchronousStandbyNamesConfig,
			expected bool,
		) {
			Expect(r.failoverQuorumStatusSurvivesReload(published, inForce, inFiles)).To(Equal(expected))
		},
		Entry("keeps the status when the files only reorder the standbys",
			published, inForce, config("FIRST", 1, "cluster-3", "cluster-2", "cluster-1"), true),
		Entry("keeps the status when the files don't change synchronous replication",
			published, inForce, config("FIRST", 1, "cluster-2", "cluster-3", "cluster-1"), true),
		Entry("keeps an empty status when synchronous replication is not configured",
			empty, nil, nil, true),
		Entry("resets the status when the files drop a standby",
			published, inForce, config("FIRST", 1, "cluster-3", "cluster-1"), false),
		Entry("resets the status when the files add a standby",
			published, inForce, config("FIRST", 1, "cluster-2", "cluster-3", "cluster-4", "cluster-1"), false),
		Entry("resets the status when the files change the number",
			published, inForce, config("FIRST", 2, "cluster-2", "cluster-3", "cluster-1"), false),
		Entry("resets the status when the files change the method",
			published, inForce, config("ANY", 1, "cluster-2", "cluster-3", "cluster-1"), false),
		Entry("resets the status when the files disable synchronous replication",
			published, inForce, nil, false),
		// The files went back to the published standbys, but PostgreSQL has
		// been running with different ones
		Entry("resets the status when the configuration in force is not the published one",
			published, config("FIRST", 1, "cluster-3", "cluster-1"), inForce, false),
		Entry("resets the status when it was left behind without synchronous replication in force",
			published, nil, inForce, false),
		Entry("resets an empty status when the files enable synchronous replication",
			empty, nil, inForce, false),
		// The same standbys, published by the previous primary
		Entry("resets the status published by another primary",
			oldPrimary, inForce, inForce, false),
	)
})

var _ = Describe("decideFailoverQuorumAction", func() {
	oldStatus := apiv1.FailoverQuorumStatus{
		Method:        "any",
		Primary:       "cluster-1",
		StandbyNumber: 1,
		StandbyNames:  []string{"cluster-2", "cluster-3"},
	}
	newStatus := apiv1.FailoverQuorumStatus{
		Method:        "any",
		Primary:       "cluster-1",
		StandbyNumber: 2,
		StandbyNames:  []string{"cluster-2", "cluster-3", "cluster-4"},
	}
	empty := apiv1.FailoverQuorumStatus{}
	reorderedStatus := apiv1.FailoverQuorumStatus{
		Method:        "ANY",
		Primary:       "cluster-1",
		StandbyNumber: 1,
		StandbyNames:  []string{"cluster-3", "cluster-2"},
	}
	anyStatus := reorderedStatus
	anyStatus.StandbyNames = []string{"cluster-2", "cluster-3"}
	firstStatus := apiv1.FailoverQuorumStatus{
		Method:        "FIRST",
		Primary:       "cluster-1",
		StandbyNumber: 1,
		StandbyNames:  []string{"cluster-3", "cluster-2"},
	}
	firstReordered := firstStatus
	firstReordered.StandbyNames = []string{"cluster-2", "cluster-3"}
	lowerCaseStatus := anyStatus
	lowerCaseStatus.Method = "any"
	nilNames := apiv1.FailoverQuorumStatus{Method: "ANY", Primary: "cluster-1", StandbyNumber: 1}
	emptyNames := nilNames
	emptyNames.StandbyNames = []string{}
	duplicated := anyStatus
	duplicated.StandbyNames = []string{"cluster-2", "cluster-3", "cluster-2"}
	duplicatedReordered := anyStatus
	duplicatedReordered.StandbyNames = []string{"cluster-2", "cluster-2", "cluster-3"}

	DescribeTable("decisions",
		func(
			desired, published apiv1.FailoverQuorumStatus,
			pending *pendingFailoverQuorum,
			aligned int,
			expected failoverQuorumAction,
		) {
			Expect(decideFailoverQuorumAction(desired, published, pending, aligned)).To(Equal(expected))
		},
		Entry("does nothing when the status is already published",
			newStatus, newStatus, nil, 0, failoverQuorumActionNone),
		Entry("does nothing when only nil and empty slices differ",
			apiv1.FailoverQuorumStatus{StandbyNames: []string{}}, empty, nil, 0, failoverQuorumActionNone),
		Entry("does nothing when the ANY standbys are reordered",
			reorderedStatus, anyStatus, nil, 0, failoverQuorumActionNone),
		Entry("does nothing when the FIRST standbys are reordered",
			firstReordered, firstStatus, nil, 0, failoverQuorumActionNone),
		Entry("captures the LSN when the method changes on the same standbys",
			firstStatus, reorderedStatus, nil, 0, failoverQuorumActionCapture),
		// The method is always written in upper case, so a different case is
		// not expected. It is read as a change, which is the safe side.
		Entry("captures the LSN when only the case of the method differs",
			lowerCaseStatus, anyStatus, nil, 0, failoverQuorumActionCapture),
		Entry("does nothing when only nil and empty standbys differ",
			nilNames, emptyNames, nil, 0, failoverQuorumActionNone),
		// PostgreSQL gives a walsender the priority of the first name matching
		// it, so a repeated name changes nothing.
		Entry("does nothing when duplicated standbys are reordered",
			duplicatedReordered, duplicated, nil, 0, failoverQuorumActionNone),
		Entry("does nothing when a duplicate is dropped",
			anyStatus, duplicated, nil, 0, failoverQuorumActionNone),
		Entry("keeps waiting when the ANY standbys are reordered while waiting",
			reorderedStatus, empty, &pendingFailoverQuorum{desired: anyStatus, lsn: "0/5000060"}, 0,
			failoverQuorumActionWait),
		Entry("publishes an empty status immediately",
			empty, oldStatus, nil, 0, failoverQuorumActionPublish),
		Entry("publishes an empty status immediately even with a stale pending state",
			empty, oldStatus, &pendingFailoverQuorum{desired: newStatus, lsn: "0/5000060"}, 0,
			failoverQuorumActionPublish),
		Entry("captures the LSN when a change is detected",
			newStatus, oldStatus, nil, 0, failoverQuorumActionCapture),
		Entry("captures the LSN when a change is detected on an empty published status",
			newStatus, empty, nil, 0, failoverQuorumActionCapture),
		Entry("captures again when the desired status changed while waiting",
			newStatus, empty, &pendingFailoverQuorum{desired: oldStatus, lsn: "0/5000060"}, 2,
			failoverQuorumActionCapture),
		Entry("waits when no standby is aligned",
			newStatus, empty, &pendingFailoverQuorum{desired: newStatus, lsn: "0/5000060"}, 0,
			failoverQuorumActionWait),
		Entry("waits when fewer than the required standbys are aligned",
			newStatus, empty, &pendingFailoverQuorum{desired: newStatus, lsn: "0/5000060"}, 1,
			failoverQuorumActionWait),
		Entry("publishes when exactly the required standbys are aligned",
			newStatus, empty, &pendingFailoverQuorum{desired: newStatus, lsn: "0/5000060"}, 2,
			failoverQuorumActionPublish),
		Entry("publishes when more than the required standbys are aligned",
			newStatus, empty, &pendingFailoverQuorum{desired: newStatus, lsn: "0/5000060"}, 3,
			failoverQuorumActionPublish),
	)
})
