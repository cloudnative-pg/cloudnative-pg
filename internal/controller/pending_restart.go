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
	"slices"
	"strings"

	"github.com/cloudnative-pg/machinery/pkg/stringset"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/resources/status"
)

// pendingRestarts collects the restarts that are waiting for the user
// authorization, which is required when the rollout strategy asks for approval
type pendingRestarts struct {
	// reasons are the distinct reasons why a restart is pending
	reasons *stringset.Data

	// podRollout is true as soon as one of the pending restarts
	// is the rollout of a Pod
	podRollout bool
}

func newPendingRestarts() *pendingRestarts {
	return &pendingRestarts{reasons: stringset.New()}
}

func (p *pendingRestarts) add(reason string, podRollout bool) {
	p.reasons.Put(reason)
	p.podRollout = p.podRollout || podRollout
}

// instanceRole tells whether an instance is the primary or a replica
type instanceRole string

const (
	rolePrimary instanceRole = "primary"
	roleReplica instanceRole = "replica"
)

// holdUntilAuthorized tells if the passed rollout has to be held back until
// the user authorizes it. A rollout that is subject to approval is
// also recorded as pending, whether it is held back or not.
//
// With the `BeforePrimary` approval only the primary is held back: a replica
// is rolled out without waiting, and it is not recorded as pending.
//
// Approval never applies to a rollout caused by an operator upgrade
// replacing the instance manager, nor to a restart that the user explicitly
// asked for: in the latter case, the restart applies whatever is pending.
func (p *pendingRestarts) holdUntilAuthorized(
	cluster *apiv1.Cluster,
	pod *corev1.Pod,
	podRollout rollout,
	role instanceRole,
) bool {
	if !cluster.IsRolloutApprovalRequired() ||
		(role == roleReplica && !cluster.IsReplicaRolloutApprovalRequired()) ||
		podRollout.needsToChangeOperatorImage ||
		isRestartRequestedByUser(pod, cluster) {
		return false
	}

	// canBeInPlace is set only when the only thing to do is to restart PostgreSQL
	p.add(podRollout.reason, !podRollout.canBeInPlace)

	return !cluster.IsRestartAuthorized()
}

// addDecreaseOfSensitiveParameters records the restart of the primary that the
// instance manager would perform by itself after a decrease of the hot standby
// sensitive parameters, if the restart was not supervised
func (p *pendingRestarts) addDecreaseOfSensitiveParameters() {
	p.add("PostgreSQL needs a restart to apply a decrease of the hot standby sensitive parameters", false)
}

// condition builds the PendingRestart condition for the collected restarts
func (p *pendingRestarts) condition() metav1.Condition {
	if p.reasons.Len() == 0 {
		return metav1.Condition{
			Type:    string(apiv1.ConditionPendingRestart),
			Status:  metav1.ConditionFalse,
			Reason:  string(apiv1.ConditionReasonNoRestartPending),
			Message: "No restart is pending",
		}
	}

	reason := apiv1.ConditionReasonPostgresRestartRequired
	if p.podRollout {
		reason = apiv1.ConditionReasonPodRolloutRequired
	}

	return metav1.Condition{
		Type:    string(apiv1.ConditionPendingRestart),
		Status:  metav1.ConditionTrue,
		Reason:  string(reason),
		Message: strings.Join(p.reasons.ToSortedList(), "; "),
	}
}

// reconcilePendingRestartCondition updates the PendingRestart condition
// after a pass of the rollout loop that did not start any rollout.
//
// The condition is removed when approval is not required.
// Otherwise it is True when a restart is waiting to be authorized, and False
// when nothing is pending.
//
// While an instance is not ready we can not tell what it needs, so the
// condition is left alone unless something else is pending. This matters
// during an authorized rolling restart: setting the condition to False and
// then to True again would move its transition time after the authorization,
// revoking it for the instances still to be restarted.
func (r *ClusterReconciler) reconcilePendingRestartCondition(
	ctx context.Context,
	cluster *apiv1.Cluster,
	podList *postgres.PostgresqlStatusList,
	pending *pendingRestarts,
) error {
	existing := cluster.GetPendingRestartCondition()

	if !cluster.IsRolloutApprovalRequired() {
		if existing == nil {
			return nil
		}
		return status.PatchWithOptimisticLock(ctx, r.Client, cluster, func(cluster *apiv1.Cluster) {
			meta.RemoveStatusCondition(&cluster.Status.Conditions, string(apiv1.ConditionPendingRestart))
		})
	}

	if pending.reasons.Len() == 0 && !allInstancesSettled(cluster, podList) {
		return nil
	}

	desired := pending.condition()
	if existing != nil &&
		existing.Status == desired.Status &&
		existing.Reason == desired.Reason &&
		existing.Message == desired.Message {
		return nil
	}

	return status.PatchWithOptimisticLock(ctx, r.Client, cluster, func(cluster *apiv1.Cluster) {
		meta.SetStatusCondition(&cluster.Status.Conditions, desired)
	})
}

// allInstancesSettled returns true when every instance that is not fenced
// is ready, reports a state we can trust, and is not waiting for a restart
// that it can't ask for yet.
//
// The last one happens to the replicas after a decrease of the hot standby
// sensitive parameters: they ask for the restart only after the primary has
// restarted, and until then they just report the decrease.
func allInstancesSettled(cluster *apiv1.Cluster, podList *postgres.PostgresqlStatusList) bool {
	return !slices.ContainsFunc(podList.Items, func(item postgres.PostgresqlStatus) bool {
		if cluster.IsInstanceFenced(item.Pod.Name) {
			return false
		}
		return !item.IsPodReady || item.MightBeUnavailable || item.PendingRestartForDecrease
	})
}

// areReplicasWaitingForPrimaryRestart returns true when the primary has no
// restart pending for a decrease of the hot standby sensitive parameters,
// while a replica is still waiting for the lowered value to reach it.
//
// That is the replicas' state after the primary has restarted: they report
// the restart as pending only when the new value is replicated to them, and
// no event tells the operator when that happens, so it has to look again.
// It is not the case while the primary itself waits for an approval: the
// authorization is what triggers the next reconciliation then.
func areReplicasWaitingForPrimaryRestart(cluster *apiv1.Cluster, podList *postgres.PostgresqlStatusList) bool {
	if slices.ContainsFunc(podList.Items, func(item postgres.PostgresqlStatus) bool {
		return item.Pod.Name == cluster.Status.CurrentPrimary && item.PendingRestartForDecrease
	}) {
		return false
	}

	return slices.ContainsFunc(podList.Items, func(item postgres.PostgresqlStatus) bool {
		return item.Pod.Name != cluster.Status.CurrentPrimary &&
			!cluster.IsInstanceFenced(item.Pod.Name) &&
			item.PendingRestartForDecrease && !item.PendingRestart
	})
}
