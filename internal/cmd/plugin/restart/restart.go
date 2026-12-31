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

// Package restart implements a command to rollout restart a cluster or restart a single instance
package restart

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cmd/plugin"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/resources/status"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// restart marks the cluster as needing to restart. When the cluster requires
// approval of the rollouts and a restart is pending, the pending restart is
// authorized instead, unless force is true
func restart(ctx context.Context, clusterName string, force bool) error {
	var cluster apiv1.Cluster

	// Get the Cluster object
	err := plugin.Client.Get(ctx, client.ObjectKey{Namespace: plugin.Namespace, Name: clusterName}, &cluster)
	if err != nil {
		return fmt.Errorf("while trying to get cluster %v: %w", clusterName, err)
	}

	// A cluster requiring approval of the rollouts and with a pending restart is
	// not restarted: the pending restart is authorized instead
	if pending := pendingRestart(&cluster); pending != nil && !force {
		return authorizePendingRestart(ctx, &cluster, pending)
	}

	clusterRestarted := cluster.DeepCopy()
	if clusterRestarted.Annotations == nil {
		clusterRestarted.Annotations = make(map[string]string)
	}
	clusterRestarted.Annotations[utils.ClusterRestartAnnotationName] = time.Now().Format(time.RFC3339)
	clusterRestarted.ManagedFields = nil

	err = plugin.Client.Patch(ctx, clusterRestarted, client.MergeFrom(&cluster))
	if err != nil {
		return fmt.Errorf("while patching cluster %v: %w", clusterName, err)
	}

	fmt.Printf("%s restarted\n", clusterRestarted.Name)
	return nil
}

// instanceRestart restarts a given instance, in-place if a primary, deleting the pod if it's a replica
func instanceRestart(ctx context.Context, clusterName, node string) error {
	var cluster apiv1.Cluster

	// Get the Cluster object
	err := plugin.Client.Get(ctx, client.ObjectKey{Namespace: plugin.Namespace, Name: clusterName}, &cluster)
	if err != nil {
		return err
	}

	if cluster.Status.CurrentPrimary == node {
		if err := status.PatchWithOptimisticLock(
			status.KeepReconciledGeneration(ctx, &cluster),
			plugin.Client,
			&cluster,
			status.SetPhase(apiv1.PhaseInplacePrimaryRestart, "Requested by the user"),
			status.SetClusterReadyCondition,
		); err != nil {
			return fmt.Errorf("while requesting restart on primary POD for cluster %v: %w", clusterName, err)
		}
	} else {
		var pod corev1.Pod
		err := plugin.Client.Get(ctx, client.ObjectKey{Namespace: plugin.Namespace, Name: node}, &pod)
		if err != nil {
			return fmt.Errorf("while getting POD %v: %w", node, err)
		}
		if err := plugin.Client.Delete(ctx, &pod); err != nil {
			return fmt.Errorf("while deleting POD %v: %w", node, err)
		}
	}
	fmt.Printf("instance %s restarted\n", node)
	return nil
}

// pendingRestart returns the PendingRestart condition of a cluster that has the
// rollout approval, if a restart is waiting to be authorized
func pendingRestart(cluster *apiv1.Cluster) *metav1.Condition {
	if !cluster.IsRolloutApprovalRequired() {
		return nil
	}

	pending := cluster.GetPendingRestartCondition()
	if pending == nil || pending.Status != metav1.ConditionTrue {
		return nil
	}

	return pending
}

// authorizePendingRestart authorizes the restart that is pending on a cluster.
//
// The authorization is the time the restart became pending, as recorded in the
// condition, and not the current time: this way it doesn't depend on the clock
// of the machine running the plugin being aligned with the one of the operator.
func authorizePendingRestart(ctx context.Context, cluster *apiv1.Cluster, pending *metav1.Condition) error {
	clusterAuthorized := cluster.DeepCopy()
	if clusterAuthorized.Annotations == nil {
		clusterAuthorized.Annotations = make(map[string]string)
	}
	authorizedAt := pending.LastTransitionTime.UTC().Format(time.RFC3339)
	clusterAuthorized.Annotations[utils.RestartAuthorizedAtAnnotationName] = authorizedAt
	clusterAuthorized.ManagedFields = nil

	if err := plugin.Client.Patch(ctx, clusterAuthorized, client.MergeFrom(cluster)); err != nil {
		return fmt.Errorf("while patching cluster %v: %w", cluster.Name, err)
	}

	fmt.Printf("%s: pending restart authorized (%s)\n", cluster.Name, pending.Message)
	return nil
}
