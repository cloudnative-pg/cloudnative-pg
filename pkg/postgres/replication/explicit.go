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
	"slices"
	"sort"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
)

// placeholderInstanceNameSuffix is the name of the suffix to be added to the
// cluster name in order to create a fake instance name to be used in
// `synchronous_stanby_names` when the replica list would be empty.
const placeholderInstanceNameSuffix = "-placeholder"

func explicitSynchronousStandbyNames(cluster *apiv1.Cluster) postgres.SynchronousStandbyNamesConfig {
	switch cluster.Spec.PostgresConfiguration.Synchronous.DataDurability {
	case apiv1.DataDurabilityLevelPreferred:
		return explicitSynchronousStandbyNamesDataDurabilityPreferred(cluster)

	default:
		return explicitSynchronousStandbyNamesDataDurabilityRequired(cluster)
	}
}

func explicitSynchronousStandbyNamesDataDurabilityRequired(
	cluster *apiv1.Cluster,
) postgres.SynchronousStandbyNamesConfig {
	config := cluster.Spec.PostgresConfiguration.Synchronous

	// Create the list of pod names, filtering to cross-domain instances first
	clusterInstancesList := filterCrossDomainInstances(cluster, getSortedInstanceNames(cluster))

	// Cap the number of standby names using the configuration on the cluster
	if config.MaxStandbyNamesFromCluster != nil && len(clusterInstancesList) > *config.MaxStandbyNamesFromCluster {
		clusterInstancesList = clusterInstancesList[:*config.MaxStandbyNamesFromCluster]
	}
	clusterInstancesList = stableOrderForAny(config.Method, clusterInstancesList)

	// Add prefix and suffix
	instancesList := make([]string, 0,
		len(clusterInstancesList)+len(config.StandbyNamesPre)+len(config.StandbyNamesPost))
	instancesList = append(instancesList, config.StandbyNamesPre...)
	instancesList = append(instancesList, clusterInstancesList...)
	instancesList = append(instancesList, config.StandbyNamesPost...)

	// An empty instances list would generate a PostgreSQL syntax error
	// because configuring synchronous replication with an empty replica
	// list is not allowed.
	// Adding this as a safeguard, but this should never get into a postgres configuration.
	if len(instancesList) == 0 {
		instancesList = []string{
			cluster.Name + placeholderInstanceNameSuffix,
		}
	}

	return postgres.SynchronousStandbyNamesConfig{
		Method:       config.Method.ToPostgreSQLConfigurationKeyword(),
		NumSync:      config.Number,
		StandbyNames: instancesList,
	}
}

func explicitSynchronousStandbyNamesDataDurabilityPreferred(
	cluster *apiv1.Cluster,
) postgres.SynchronousStandbyNamesConfig {
	config := cluster.Spec.PostgresConfiguration.Synchronous

	// Create the list of healthy replicas, filtering to cross-domain instances first
	instancesList := filterCrossDomainInstances(cluster, getSortedNonPrimaryHealthyInstanceNames(cluster))

	// Cap the number of standby names using the configuration on the cluster
	if config.MaxStandbyNamesFromCluster != nil && len(instancesList) > *config.MaxStandbyNamesFromCluster {
		instancesList = instancesList[:*config.MaxStandbyNamesFromCluster]
	}
	instancesList = stableOrderForAny(config.Method, instancesList)

	// If data durability is not enforced, we cap the number of synchronous
	// replicas to be required to the number or available replicas.
	syncReplicaNumber := config.Number
	if syncReplicaNumber > len(instancesList) {
		syncReplicaNumber = len(instancesList)
	}

	// An empty instances list is not allowed in synchronous_standby_names
	if len(instancesList) == 0 {
		return postgres.SynchronousStandbyNamesConfig{
			Method:       "",
			NumSync:      0,
			StandbyNames: []string{},
		}
	}

	return postgres.SynchronousStandbyNamesConfig{
		Method:       config.Method.ToPostgreSQLConfigurationKeyword(),
		NumSync:      syncReplicaNumber,
		StandbyNames: instancesList,
	}
}

// stableOrderForAny sorts the names when the method is ANY. All the standbys
// have the same priority there, so the order carries no meaning, while a
// readiness flip that reorders the list rewrites the configuration and
// reloads the primary. It must run after the cap, which selects by readiness.
func stableOrderForAny(
	method apiv1.SynchronousReplicaConfigurationMethod,
	names []string,
) []string {
	if method != apiv1.SynchronousReplicaConfigurationMethodAny {
		return names
	}
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	return sorted
}

// filterCrossDomainInstances returns only those instances that are in a different
// failure domain than the primary, as defined by podFailureDomainKeys or
// nodeFailureDomainKeys. If neither is set, topology extraction failed, the
// primary has no topology entry, or there are not enough cross-domain
// instances to satisfy the configured number of synchronous standbys, the
// original list is returned unchanged: the keys express a placement
// preference, and with required data durability a filtered list shorter than
// the configured number would leave transactions waiting for acknowledgments
// that can never arrive. With preferred data durability the filtering can
// still lower the number of required acknowledgments, down to the number of
// cross-domain standbys available.
func filterCrossDomainInstances(cluster *apiv1.Cluster, instances []string) []string {
	crossDomain, ok := crossDomainInstances(cluster, instances)
	if !ok || len(crossDomain) < minimumCrossDomainStandbys(cluster) {
		return instances
	}
	return crossDomain
}

// minimumCrossDomainStandbys returns how many cross-domain standbys are
// needed for the failure domain constraint to be applied. With preferred
// data durability one standby is enough, since the number of required
// acknowledgments is capped to the available standbys; with required data
// durability the whole configured number must be available.
func minimumCrossDomainStandbys(cluster *apiv1.Cluster) int {
	sync := cluster.Spec.PostgresConfiguration.Synchronous
	if sync.DataDurability == apiv1.DataDurabilityLevelPreferred {
		return 1
	}
	return sync.Number
}

// crossDomainInstances returns the instances that are in a failure domain
// different from the primary's, as defined by podFailureDomainKeys or
// nodeFailureDomainKeys. The second return value is false when the failure
// domain keys are not configured or the topology cannot be used (extraction
// failed, or the primary has no topology entry).
func crossDomainInstances(cluster *apiv1.Cluster, instances []string) ([]string, bool) {
	sync := cluster.Spec.PostgresConfiguration.Synchronous
	if sync == nil || len(sync.FailureDomainKeys()) == 0 {
		return nil, false
	}

	topology := cluster.Status.Topology
	if !topology.SuccessfullyExtracted {
		return nil, false
	}

	primary := apiv1.PodName(cluster.Status.CurrentPrimary)
	primaryDomain, ok := topology.Instances[primary]
	if !ok {
		return nil, false
	}

	result := make([]string, 0, len(instances))
	for _, instance := range instances {
		if instance == cluster.Status.CurrentPrimary {
			continue
		}
		instanceDomain, ok := topology.Instances[apiv1.PodName(instance)]
		if !ok {
			continue
		}
		if !primaryDomain.MatchesTopology(instanceDomain) {
			result = append(result, instance)
		}
	}
	return result, true
}

// CrossDomainConstraintSatisfied reports whether enough electable standbys
// are in a failure domain different from the primary's for the failure
// domain constraint to be applied to synchronous_standby_names, using the
// same candidates and threshold as the replication path. The second return
// value is false when the failure domain keys are not configured or the
// topology cannot be used.
func CrossDomainConstraintSatisfied(cluster *apiv1.Cluster) (satisfied bool, topologyUsable bool) {
	sync := cluster.Spec.PostgresConfiguration.Synchronous
	if sync == nil {
		return false, false
	}

	var candidates []string
	switch sync.DataDurability {
	case apiv1.DataDurabilityLevelPreferred:
		candidates = getSortedNonPrimaryHealthyInstanceNames(cluster)
	default:
		candidates = getSortedInstanceNames(cluster)
	}
	crossDomain, ok := crossDomainInstances(cluster, candidates)
	if !ok {
		return false, false
	}
	return len(crossDomain) >= minimumCrossDomainStandbys(cluster), true
}

// getSortedInstanceNames gets a list of all the known PostgreSQL instances in a
// order that would be meaningful to be used by `synchronous_standby_names`.
//
// The result is composed by:
//
//   - the list of non-primary ready instances - these are most likely the
//     instances to be used as a potential synchronous replicas
//   - the list of non-primary non-ready instances
//   - the name of the primary instance
//
// This algorithm have been designed to produce an order that would be
// meaningful to be used with priority-based synchronous replication (using the
// `first` method), while using the `maxStandbyNamesFromCluster` parameter.
func getSortedInstanceNames(cluster *apiv1.Cluster) []string {
	nonPrimaryReadyInstances := make([]string, 0, cluster.Spec.Instances)
	otherInstances := make([]string, 0, cluster.Spec.Instances)
	primaryInstance := ""

	for state, instanceList := range cluster.Status.InstancesStatus {
		for _, instance := range instanceList {
			switch {
			case cluster.Status.CurrentPrimary == instance:
				primaryInstance = instance

			case state == apiv1.PodHealthy:
				nonPrimaryReadyInstances = append(nonPrimaryReadyInstances, instance)
			}
		}
	}

	for _, instance := range cluster.Status.InstanceNames {
		if instance == primaryInstance {
			continue
		}

		if !slices.Contains(nonPrimaryReadyInstances, instance) {
			otherInstances = append(otherInstances, instance)
		}
	}

	sort.Strings(nonPrimaryReadyInstances)
	sort.Strings(otherInstances)
	result := make([]string, 0, cluster.Spec.Instances)
	result = append(result, nonPrimaryReadyInstances...)
	result = append(result, otherInstances...)
	if len(primaryInstance) > 0 {
		result = append(result, primaryInstance)
	}

	return result
}
