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
	"encoding/json"
	"fmt"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// MaintenanceWindowReconciler approves, on behalf of the user, the restarts
// of PostgreSQL and the rollouts of the instances of the clusters that
// are waiting for an approval, when one of their maintenance windows is open.
//
// It only writes `status.restartAuthorizedAt`: the cluster reconciler
// does the rest, as it does when the user approves by hand.
type MaintenanceWindowReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// Admission is used to leave alone a cluster that is not valid, as the
	// cluster reconciler does
	Admission *guard.Admission[*apiv1.Cluster]

	// now returns the current time. It is time.Now unless set by the tests.
	now func() time.Time
}

// NewMaintenanceWindowReconciler properly initializes the MaintenanceWindowReconciler
func NewMaintenanceWindowReconciler(
	mgr manager.Manager,
	admission *guard.Admission[*apiv1.Cluster],
) *MaintenanceWindowReconciler {
	return &MaintenanceWindowReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Recorder:  mgr.GetEventRecorderFor("cloudnative-pg-maintenancewindow"), //nolint:staticcheck
		Admission: admission,
	}
}

// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=clusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile approves the restart that a cluster is waiting for, when one of
// its maintenance windows is open, and arranges to be called again when the
// next window opens, as no event tells it
func (r *MaintenanceWindowReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	contextLogger := log.FromContext(ctx).WithValues("cluster", req.NamespacedName)

	var cluster apiv1.Cluster
	if err := r.Get(ctx, req.NamespacedName, &cluster); err != nil {
		if apierrs.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !cluster.DeletionTimestamp.IsZero() ||
		len(cluster.Spec.MaintenanceWindows) == 0 ||
		!cluster.IsRolloutApprovalRequired() {
		return ctrl.Result{}, nil
	}

	// A cluster that is not valid is left alone, as it is by the cluster
	// reconciler, which is the one recording the reason in its status. The
	// maintenance windows are among the things checked.
	if result, err := r.Admission.EnsureResourceIsAdmitted(
		ctx,
		guard.AdmissionParams[*apiv1.Cluster]{
			Object:       &cluster,
			Client:       r.Client,
			ApplyChanges: false,
		},
	); !result.IsZero() || err != nil {
		return result, err
	}

	// Nothing to approve when no restart is waiting, or when it is already
	// authorized, by the user or by a previous run of this reconciler.
	// The condition changing triggers a new reconciliation.
	pending := cluster.GetPendingRestartCondition()
	if pending == nil || pending.Status != metav1.ConditionTrue || cluster.IsRestartAuthorized() {
		return ctrl.Result{}, nil
	}

	now := r.currentTime()
	next := cluster.GetNextApprovalTime(now)
	switch {
	case next == nil:
		// A change of the windows triggers a new reconciliation
		contextLogger.Info("The maintenance windows leave no time to approve a restart, nothing is approved")
		return ctrl.Result{}, nil

	case next.After(now):
		contextLogger.Debug("The restart waits for the next maintenance window",
			"nextWindow", next.Format(time.RFC3339))
		return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
	}

	// The patch overwrites the cluster with the response of the API server
	reason := pending.Message
	if err := r.approve(ctx, &cluster, pending); err != nil {
		return ctrl.Result{}, err
	}

	contextLogger.Info("Restart approved by the maintenance windows", "reason", reason)
	r.Recorder.Eventf(&cluster, "Normal", "MaintenanceWindowApproval",
		"A maintenance window is open: the pending restart is approved (%s)", reason)

	return ctrl.Result{}, nil
}

// approve records in the status of the cluster that the restart pending since
// the transition of the passed condition is approved. Only that field is
// patched, and without an optimistic lock: it is the only one written here,
// and it must not conflict with the status updates of the cluster reconciler.
// Should the condition change in the meantime, the value no longer matches,
// and nothing is authorized: the next reconciliation approves the new restart.
func (r *MaintenanceWindowReconciler) approve(
	ctx context.Context,
	cluster *apiv1.Cluster,
	pending *metav1.Condition,
) error {
	patch, err := json.Marshal(map[string]any{
		"status": map[string]any{
			"restartAuthorizedAt": pending.LastTransitionTime,
		},
	})
	if err != nil {
		return fmt.Errorf("cannot build the approval of the restart: %w", err)
	}

	return r.Status().Patch(ctx, cluster, client.RawPatch(types.MergePatchType, patch))
}

func (r *MaintenanceWindowReconciler) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// maintenanceWindowPredicate selects the changes of a cluster that can make
// the reconciler approve a restart. Most updates of a cluster are status
// changes that don't, so they are filtered out.
var maintenanceWindowPredicate = predicate.Funcs{
	CreateFunc: func(e event.CreateEvent) bool {
		return isRelevantToMaintenanceWindows(e.Object)
	},
	DeleteFunc: func(_ event.DeleteEvent) bool {
		return false
	},
	GenericFunc: func(e event.GenericEvent) bool {
		return isRelevantToMaintenanceWindows(e.Object)
	},
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldCluster, oldOk := e.ObjectOld.(*apiv1.Cluster)
		newCluster, newOk := e.ObjectNew.(*apiv1.Cluster)
		if !oldOk || !newOk || !isRelevantToMaintenanceWindows(newCluster) {
			return false
		}

		return oldCluster.Generation != newCluster.Generation ||
			pendingRestartSince(oldCluster) != pendingRestartSince(newCluster) ||
			oldCluster.Annotations[utils.RestartAuthorizedAtAnnotationName] !=
				newCluster.Annotations[utils.RestartAuthorizedAtAnnotationName] ||
			!oldCluster.Status.RestartAuthorizedAt.Equal(newCluster.Status.RestartAuthorizedAt)
	},
}

// isRelevantToMaintenanceWindows tells whether the passed object is a cluster
// with maintenance windows
func isRelevantToMaintenanceWindows(object client.Object) bool {
	cluster, ok := object.(*apiv1.Cluster)
	return ok && len(cluster.Spec.MaintenanceWindows) > 0
}

// pendingRestartSince returns the moment the cluster started to wait for a
// restart, and the zero time when it doesn't wait for any
func pendingRestartSince(cluster *apiv1.Cluster) time.Time {
	if condition := cluster.GetPendingRestartCondition(); condition != nil &&
		condition.Status == metav1.ConditionTrue {
		return condition.LastTransitionTime.Time
	}
	return time.Time{}
}

// SetupWithManager sets up this reconciler with the manager
func (r *MaintenanceWindowReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("maintenancewindow").
		For(&apiv1.Cluster{}, builder.WithPredicates(maintenanceWindowPredicate)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Complete(r)
}
