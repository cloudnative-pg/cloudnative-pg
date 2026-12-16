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

// Package controller contains the functions in PostgreSQL instance manager
// that reacts to changes to the Cluster resource.
package controller

import (
	"context"
	"fmt"

	"github.com/cloudnative-pg/machinery/pkg/stringset"
	"go.uber.org/atomic"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cmd/manager/instance/run/lease"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/repository"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/concurrency"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/metricserver"
	instancecertificate "github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/instance/certificate"
)

// PrimaryLeaseAcquirer is the interface the primary lease runnable exposes to the reconciler.
type PrimaryLeaseAcquirer interface {
	// Acquire blocks until this pod holds the primary lease, or ctx is done.
	// It also undoes a previous Yield.
	Acquire(ctx context.Context, config lease.Config) error

	// Yield stops renewing the primary lease, without stopping PostgreSQL and
	// without releasing the lease record, so that a new target primary can take
	// it over once it goes stale. The next Acquire takes the lease back.
	Yield(ctx context.Context)

	// Position returns the position annotation of the primary lease, empty if
	// there is none. It fails unless this pod holds the lease.
	Position(ctx context.Context) (string, error)

	// MarkPromoting records on the primary lease that this pod is about to
	// promote, replacing the position of the previous primary
	MarkPromoting(ctx context.Context) error
}

// InstanceReconciler reconciles the status of the Cluster resource with
// the one of this PostgreSQL instance. Also, the configuration in the
// ConfigMap is applied when needed.
type InstanceReconciler struct {
	client ctrl.Client
	// apiReader reads without the cache, for decisions that a stale cache
	// must not take. Nil means client.
	apiReader     ctrl.Reader
	instance      *postgres.Instance
	runningImages *stringset.Data

	secretVersions  map[string]string
	extensionStatus map[string]bool

	systemInitialization  *concurrency.Executed
	firstReconcileDone    atomic.Bool
	metricsServerExporter *metricserver.Exporter

	// pendingReload is set when the configuration files have been changed
	// and PostgreSQL has not been reloaded yet
	pendingReload bool

	// pendingFailoverQuorum is the FailoverQuorum status waiting for the
	// standbys to be aligned with the primary before being published.
	// Written and read only by Reconcile. Losing it is safe: a new one
	// is captured at a later WAL position.
	pendingFailoverQuorum *pendingFailoverQuorum

	// syncStandbysEffective is true when we know that backends wait for the
	// synchronous standbys. It is reset when synchronous replication is
	// disabled or when this instance doesn't manage the FailoverQuorum object.
	// Written and read only by Reconcile. It is cleared only when a loop sees
	// synchronous replication disabled: a reload that updateFailoverQuorumObject
	// does not see, for example because Reconcile fails after it, can disable
	// synchronous replication unnoticed.
	syncStandbysEffective bool

	// checkpointRequestedAtLSN is the WAL insert LSN read right before
	// requesting the checkpoint that makes the synchronous standbys effective.
	// It is empty when no such checkpoint is pending. Written and read only by
	// Reconcile.
	checkpointRequestedAtLSN string

	certificateReconciler *instancecertificate.Reconciler
	pluginRepository      repository.Interface
	primaryLeaseAcquirer  PrimaryLeaseAcquirer

	// availablePluginNames are the plugins whose sidecar this Pod has: their
	// sockets are registered once, when the instance manager starts
	availablePluginNames []string

	// promotionRequested is set before the first pg_ctl promote of this
	// process. Once set, this pod may be or become a primary whatever
	// standby.signal says, so the lease is never yielded. Written and read
	// only by Reconcile. Never reset: a stale true only means never yield.
	promotionRequested bool

	// promoteInstance is what handlePromotion runs to promote PostgreSQL. Nil
	// means instance.PromoteAndWait; tests set a stub.
	promoteInstance func(ctx context.Context) error

	// readReplicaPosition is how the promotion gate reads the position of this
	// replica. Nil means to query PostgreSQL, and is replaced by a stub in the
	// unit tests.
	readReplicaPosition func(ctx context.Context) (replicaPosition, error)

	// checkpoint requests a checkpoint for the promotion gate. Nil means
	// requestCheckpoint; tests set a stub.
	checkpoint func(ctx context.Context) error

	// waitWalReceiverDown is how handlePromotion waits for the WAL receiver of
	// this replica to stop. Nil means to query PostgreSQL, and is replaced by
	// a stub in the unit tests.
	waitWalReceiverDown func(ctx context.Context) error

	admission *guard.Admission[*apiv1.Cluster]

	// recorder is how the promotion gate reports on the Cluster that it holds
	// a promotion back. Nil means that no event is emitted.
	recorder record.EventRecorder
}

// NewInstanceReconciler creates a new instance reconciler
func NewInstanceReconciler(
	instance *postgres.Instance,
	client ctrl.Client,
	metricsExporter *metricserver.Exporter,
	pluginRepository repository.Interface,
	availablePluginNames []string,
	primaryLeaseAcquirer PrimaryLeaseAcquirer,
	admission *guard.Admission[*apiv1.Cluster],
	recorder record.EventRecorder,
) *InstanceReconciler {
	return &InstanceReconciler{
		instance:              instance,
		client:                client,
		secretVersions:        make(map[string]string),
		extensionStatus:       make(map[string]bool),
		systemInitialization:  concurrency.NewExecuted(),
		metricsServerExporter: metricsExporter,
		certificateReconciler: instancecertificate.NewReconciler(client, instance),
		pluginRepository:      pluginRepository,
		availablePluginNames:  availablePluginNames,
		primaryLeaseAcquirer:  primaryLeaseAcquirer,
		admission:             admission,
		recorder:              recorder,
	}
}

// SetAPIReader sets a reader without the cache, for the checks before a fence is lifted
func (r *InstanceReconciler) SetAPIReader(reader ctrl.Reader) {
	r.apiReader = reader
}

// uncachedReader returns the reader without the cache, or the client
func (r *InstanceReconciler) uncachedReader() ctrl.Reader {
	if r.apiReader != nil {
		return r.apiReader
	}
	return r.client
}

// GetInitializedCondition returns the condition that can be checked in order to
// be sure initialization has been done
func (r *InstanceReconciler) GetInitializedCondition() *concurrency.Executed {
	return r.systemInitialization
}

// GetClient returns the dynamic client that is being used for a certain reconciler
func (r *InstanceReconciler) GetClient() ctrl.Client {
	return r.client
}

// Instance get the PostgreSQL instance that this reconciler is working on
func (r *InstanceReconciler) Instance() *postgres.Instance {
	return r.instance
}

// GetCluster gets the managed cluster through the client
func (r *InstanceReconciler) GetCluster(ctx context.Context) (*apiv1.Cluster, error) {
	return getClusterFromInstance(ctx, r.client, r.instance)
}

// GetSecret will get a named secret in the instance namespace
func (r *InstanceReconciler) GetSecret(ctx context.Context, name string) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := r.GetClient().Get(ctx,
		types.NamespacedName{
			Name:      name,
			Namespace: r.instance.GetNamespaceName(),
		}, &secret)
	if err != nil {
		return nil, fmt.Errorf("while getting secret: %w", err)
	}
	return &secret, nil
}
