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

package replication

import (
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("synchronous replica configuration with the new API", func() {
	When("data durability is required", func() {
		It("creates configuration with the ANY clause", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodAny,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "ANY",
				NumSync:      2,
				StandbyNames: []string{"one", "three", "two"},
			}))
		})

		It("keeps the ANY order when a standby readiness changes", func() {
			anyConfig := func(healthy, failed []string) []string {
				cluster := createFakeCluster("example")
				cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
					Method: apiv1.SynchronousReplicaConfigurationMethodAny,
					Number: 1,
				}
				cluster.Status = apiv1.ClusterStatus{
					CurrentPrimary: "one",
					InstanceNames:  []string{"one", "two", "three"},
					InstancesStatus: map[apiv1.PodStatus][]string{
						apiv1.PodHealthy: healthy,
						apiv1.PodFailed:  failed,
					},
				}
				return explicitSynchronousStandbyNames(cluster).StandbyNames
			}

			// "three" is listed before "two" when both are ready, and after
			// it when only "two" is
			allReady := anyConfig([]string{"one", "two", "three"}, nil)
			threeDown := anyConfig([]string{"one", "two"}, []string{"three"})
			Expect(threeDown).To(Equal(allReady))
		})

		It("selects the ANY standbys by readiness when the names are capped", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodAny,
				Number:                     1,
				MaxStandbyNamesFromCluster: ptr.To(2),
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstanceNames:  []string{"one", "two", "three"},
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two"},
					apiv1.PodFailed:  {"three"},
				},
			}

			// The primary comes first by name, but it is the last to be selected
			Expect(explicitSynchronousStandbyNames(cluster).StandbyNames).To(Equal([]string{"three", "two"}))
		})

		It("creates configuration with the FIRST clause", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two", "one"},
			}))
		})

		It("considers the maximum number of standby names", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: ptr.To(1),
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three"},
			}))
		})

		It("prepends the prefix and append the suffix", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: ptr.To(1),
				StandbyNamesPre:            []string{"prefix", "here"},
				StandbyNamesPost:           []string{"suffix", "there"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"prefix", "here", "three", "suffix", "there"},
			}))
		})

		It("enforce synchronous replication even if there are no healthy replicas", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: ptr.To(1),
			}
			cluster.Status = apiv1.ClusterStatus{}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"example-placeholder"},
			}))
		})

		It("includes pods that do not report the status", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "three"},
				},
				InstanceNames: []string{"one", "two", "three"},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two", "one"},
			}))
		})

		It("keeps the full instance list when no replica is in a different failure domain", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                2,
				NodeFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
				Topology: apiv1.Topology{
					SuccessfullyExtracted: true,
					Instances: map[apiv1.PodName]apiv1.PodTopologyLabels{
						"one":   {"topology.kubernetes.io/zone": "az1"},
						"two":   {"topology.kubernetes.io/zone": "az1"},
						"three": {"topology.kubernetes.io/zone": "az1"},
					},
				},
			}

			// The failure domain keys express a placement preference: when it
			// cannot be honored, synchronous replication must not end up
			// pointing to the unreachable placeholder instance.
			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two", "one"},
			}))
		})

		It("keeps the full instance list when the cross-domain replicas are fewer than the requested number", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				Method:                apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                2,
				NodeFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
				Topology: apiv1.Topology{
					SuccessfullyExtracted: true,
					Instances: map[apiv1.PodName]apiv1.PodTopologyLabels{
						"one":   {"topology.kubernetes.io/zone": "az1"},
						"two":   {"topology.kubernetes.io/zone": "az1"},
						"three": {"topology.kubernetes.io/zone": "az2"},
					},
				},
			}

			// a filtered list with a single name and two required
			// acknowledgments would block every synchronous commit
			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two", "one"},
			}))
		})
	})

	When("Data durability is preferred", func() {
		It("creates configuration with the ANY clause", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:             apiv1.DataDurabilityLevelPreferred,
				Method:                     apiv1.SynchronousReplicaConfigurationMethodAny,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			// Important: the name of the primary is not included in the list
			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "ANY",
				NumSync:      2,
				StandbyNames: []string{"three", "two"},
			}))
		})

		It("creates configuration with the FIRST clause", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:             apiv1.DataDurabilityLevelPreferred,
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			// Important: the name of the primary is not included in the list
			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two"},
			}))
		})

		It("considers the maximum number of standby names", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:             apiv1.DataDurabilityLevelPreferred,
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: ptr.To(1),
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "a-primary",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"a-primary", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      1,
				StandbyNames: []string{"three"},
			}))
		})

		It("ignores the prefix and the suffix", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:   apiv1.DataDurabilityLevelPreferred,
				Method:           apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:           2,
				StandbyNamesPre:  []string{"prefix", "here"},
				StandbyNamesPost: []string{"suffix", "there"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two"},
			}))
		})

		It("disables synchronous replication when no instance is available", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:             apiv1.DataDurabilityLevelPreferred,
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: ptr.To(1),
			}
			cluster.Status = apiv1.ClusterStatus{}

			Expect(explicitSynchronousStandbyNames(cluster).IsZero()).To(BeTrue())
		})

		It("does not include pods that do not report the status", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:             apiv1.DataDurabilityLevelPreferred,
				Method:                     apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                     2,
				MaxStandbyNamesFromCluster: nil,
				StandbyNamesPre:            []string{},
				StandbyNamesPost:           []string{},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "three"},
				},
				InstanceNames: []string{"one", "two", "three"},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      1,
				StandbyNames: []string{"three"},
			}))
		})

		It("keeps synchronous replication when no replica is in a different failure domain", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:        apiv1.DataDurabilityLevelPreferred,
				Method:                apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                2,
				NodeFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
				Topology: apiv1.Topology{
					SuccessfullyExtracted: true,
					Instances: map[apiv1.PodName]apiv1.PodTopologyLabels{
						"one":   {"topology.kubernetes.io/zone": "az1"},
						"two":   {"topology.kubernetes.io/zone": "az1"},
						"three": {"topology.kubernetes.io/zone": "az1"},
					},
				},
			}

			// The failure domain keys express a placement preference: when it
			// cannot be honored, synchronous replication keeps using the
			// healthy replicas instead of being disabled.
			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      2,
				StandbyNames: []string{"three", "two"},
			}))
		})

		It("applies the constraint with a single cross-domain replica, capping the required number", func() {
			cluster := createFakeCluster("example")
			cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
				DataDurability:        apiv1.DataDurabilityLevelPreferred,
				Method:                apiv1.SynchronousReplicaConfigurationMethodFirst,
				Number:                2,
				NodeFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
			}
			cluster.Status = apiv1.ClusterStatus{
				CurrentPrimary: "one",
				InstancesStatus: map[apiv1.PodStatus][]string{
					apiv1.PodHealthy: {"one", "two", "three"},
				},
				Topology: apiv1.Topology{
					SuccessfullyExtracted: true,
					Instances: map[apiv1.PodName]apiv1.PodTopologyLabels{
						"one":   {"topology.kubernetes.io/zone": "az1"},
						"two":   {"topology.kubernetes.io/zone": "az1"},
						"three": {"topology.kubernetes.io/zone": "az2"},
					},
				},
			}

			Expect(explicitSynchronousStandbyNames(cluster)).To(Equal(postgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      1,
				StandbyNames: []string{"three"},
			}))
		})
	})
})

var _ = Describe("filterCrossDomainInstances", func() {
	const (
		zoneLabel = "topology.kubernetes.io/zone"
		primary   = "pod-1"
		replica1  = "pod-2"
		replica2  = "pod-3"
	)

	makeClusterWithTopology := func(
		instances map[apiv1.PodName]apiv1.PodTopologyLabels,
		failureDomainKeys []string,
	) *apiv1.Cluster {
		cluster := &apiv1.Cluster{}
		cluster.Status.CurrentPrimary = primary
		cluster.Status.Topology = apiv1.Topology{
			SuccessfullyExtracted: true,
			Instances:             instances,
		}
		cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
			Method:                apiv1.SynchronousReplicaConfigurationMethodAny,
			Number:                1,
			NodeFailureDomainKeys: failureDomainKeys,
		}
		return cluster
	}

	It("returns all instances when no failure domain keys are set", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az1"},
		}, nil)
		cluster.Spec.PostgresConfiguration.Synchronous.NodeFailureDomainKeys = nil

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica1, replica2))
	})

	It("returns all instances when topology extraction failed", func() {
		cluster := makeClusterWithTopology(nil, []string{zoneLabel})
		cluster.Status.Topology.SuccessfullyExtracted = false

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica1, replica2))
	})

	It("returns all instances when primary has no topology entry", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			replica1: {zoneLabel: "az2"},
		}, []string{zoneLabel})

		Expect(filterCrossDomainInstances(cluster, []string{replica1})).
			To(ConsistOf(replica1))
	})

	It("returns all instances when every replica shares the primary's failure domain", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az1"},
			replica2: {zoneLabel: "az1"},
		}, []string{zoneLabel})

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica1, replica2))
	})

	It("returns all instances when the cross-domain instances are fewer than the requested number", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az1"},
			replica2: {zoneLabel: "az2"},
		}, []string{zoneLabel})
		cluster.Spec.PostgresConfiguration.Synchronous.Number = 2

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica1, replica2))
	})

	It("returns only cross-domain instances", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az1"},
			replica2: {zoneLabel: "az2"},
		}, []string{zoneLabel})

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica2))
	})

	It("excludes the primary even if present in the list", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica1: {zoneLabel: "az2"},
		}, []string{zoneLabel})

		Expect(filterCrossDomainInstances(cluster, []string{primary, replica1})).
			To(ConsistOf(replica1))
	})

	It("excludes instances with no topology entry", func() {
		cluster := makeClusterWithTopology(map[apiv1.PodName]apiv1.PodTopologyLabels{
			primary:  {zoneLabel: "az1"},
			replica2: {zoneLabel: "az2"},
		}, []string{zoneLabel})

		Expect(filterCrossDomainInstances(cluster, []string{replica1, replica2})).
			To(ConsistOf(replica2))
	})
})
