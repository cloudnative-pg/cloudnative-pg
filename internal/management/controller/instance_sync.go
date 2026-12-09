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
	"errors"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/stringset"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
)

// resetFailoverQuorumObject resets the content of the sync quorum object
// to prevent unsafe failovers when we are changing the configuration.
// The object is left as it is when the reload does not change what it
// promises (see reloadKeepsFailoverQuorumStatus).
func (r *InstanceReconciler) resetFailoverQuorumObject(ctx context.Context, cluster *apiv1.Cluster) error {
	if !r.shouldManageFailoverQuorumObject(cluster) {
		return nil
	}

	// Keeping the status is an optimization: if we can't tell, reset it, as
	// we always did, so that the reload is never blocked by this check.
	keep, err := r.reloadKeepsFailoverQuorumStatus(ctx, cluster)
	if err != nil {
		log.FromContext(ctx).Error(err, "cannot tell if the reload changes the synchronous standbys, "+
			"resetting the FailoverQuorum status")
	} else if keep {
		return nil
	}

	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var livingQuorumStatus apiv1.FailoverQuorum

		err := r.client.Get(ctx, client.ObjectKeyFromObject(cluster), &livingQuorumStatus)
		if err != nil {
			return err
		}

		livingQuorumStatus.Status = apiv1.FailoverQuorumStatus{}
		return r.client.Status().Update(ctx, &livingQuorumStatus)
	})
}

// reloadKeepsFailoverQuorumStatus tells if the published status stays true
// across the reload of the configuration files. It does when the
// configuration in force and the one in the files both promise what is
// published: the same method, number and set of standbys. The reload then
// changes at most their order, as with the FIRST method when a standby goes
// down and up again, or something unrelated to synchronous replication.
//
// The configuration in the files is read from PostgreSQL and not computed
// from the cluster, because a plugin can change it.
//
// The configuration in force is compared too: the published status may not
// describe it. The files are written at every loop, also the ones that end
// before the reload because PostgreSQL is down. If PostgreSQL starts on files
// listing a different set of standbys, and the files go back to the published
// set before a loop gets here, transactions have been acknowledged by
// standbys the status does not list.
func (r *InstanceReconciler) reloadKeepsFailoverQuorumStatus(
	ctx context.Context,
	cluster *apiv1.Cluster,
) (bool, error) {
	published, err := r.getFailoverQuorumStatus(ctx, cluster)
	if err != nil {
		return false, err
	}

	inForce, err := r.Instance().GetSynchronousReplicationMetadata(ctx)
	if err != nil {
		return false, err
	}

	inFiles, err := r.Instance().GetSynchronousReplicationMetadataInFiles(ctx)
	if err != nil {
		return false, err
	}

	return r.failoverQuorumStatusSurvivesReload(published, inForce, inFiles), nil
}

// failoverQuorumStatusSurvivesReload tells if a published status is promised
// both by the synchronous replication configuration in force and by the one
// in the files. A nil configuration means that synchronous replication is not
// configured.
func (r *InstanceReconciler) failoverQuorumStatusSurvivesReload(
	published apiv1.FailoverQuorumStatus,
	inForce *postgres.SynchronousStandbyNamesConfig,
	inFiles *postgres.SynchronousStandbyNamesConfig,
) bool {
	return sameFailoverQuorumStatus(published, r.failoverQuorumStatusOf(inForce)) &&
		sameFailoverQuorumStatus(published, r.failoverQuorumStatusOf(inFiles))
}

// failoverQuorumRequeueDelay is how long we wait before checking again if the
// standbys are aligned with the primary
const failoverQuorumRequeueDelay = time.Second

// failoverQuorumCheckpointTimeout is how long a reconciliation loop waits for
// the checkpoint requested to make the synchronous standbys effective. The
// checkpoint is not interrupted when the timeout expires: it is waited for in
// the following loops, without requesting it again. The checkpoint can take
// tens of seconds and the loop does nothing else while it waits, so the value
// is a compromise, not a measured one.
const failoverQuorumCheckpointTimeout = 15 * time.Second

// updateFailoverQuorumObject keeps the FailoverQuorum object in line with the
// synchronous replication configuration of the PostgreSQL instance. It runs in
// the primary, at every reconciliation loop, after the configuration has been
// loaded.
//
// A published status lists some standbys and a number k. It tells the operator
// that every acknowledged transaction is on at least k of the listed standbys,
// so a failover can't lose it. An empty status promises nothing, and the
// operator refuses any failover.
//
// The status is published only after these steps:
//
//  1. Reset. Reconcile empties the object (resetFailoverQuorumObject) before
//     it reloads the configuration, because while it is being applied we
//     can't tell which standbys the transactions wait for. It is left as it
//     is when the reload does not change them
//     (reloadKeepsFailoverQuorumStatus). It is emptied again when a change is
//     detected (captureFailoverQuorum), to not leave a status of the previous
//     configuration.
//  2. Reload. PostgreSQL loads the new configuration, and the loop waits for
//     that to happen.
//  3. Checkpoint. Committing backends may not wait for the standbys yet (see
//     ensureSyncStandbysEffective), so a checkpoint is requested. It is
//     skipped when we already know they wait (syncStandbysEffective), and it
//     is requested once even if it takes long (checkpointRequestedAtLSN).
//  4. Align. The WAL insert position is read, and we wait until at least
//     NumSync of the listed standbys have flushed it. Not all of them: k is
//     enough. While waiting, the object stays empty and the caller is asked
//     to run another loop.
//  5. Publish. The status is written.
//
// Steps 1 and 5 bracket the time in which we don't know if the promise holds.
//
// Step 4 is needed because the transactions acknowledged under the previous
// configuration were acknowledged by a different set of standbys. A standby
// that is catching up, for example with a newly promoted primary, lacks some
// of them. Once k standbys have the WAL up to a position, every transaction
// committed before it is on k of them, and the ones committed after it wait
// for the standbys. Step 4 needs no client writes: on an idle primary the
// standbys already have the position, or reach it by streaming (the check is
// capped to the flush position of the primary, see
// CountStandbysFlushedAtLeast).
//
// The position must be read after step 3. Before that, commits can return
// without waiting for the standbys, and they can be anywhere in the WAL before
// that moment: an earlier position would not cover them.
//
// The returned boolean is true when the caller should run another loop to
// check again.
func (r *InstanceReconciler) updateFailoverQuorumObject(
	ctx context.Context,
	cluster *apiv1.Cluster,
) (bool, error) {
	contextLogger := log.FromContext(ctx)

	if !r.shouldManageFailoverQuorumObject(cluster) {
		r.pendingFailoverQuorum = nil
		r.forgetSyncStandbysEffective()
		return false, nil
	}

	// The designated primary of a replica cluster is in recovery: it
	// acknowledges no transaction and has no WAL insert position to read.
	// The status stays empty, and the protocol runs when the cluster is
	// promoted.
	var desired apiv1.FailoverQuorumStatus
	if !cluster.IsReplica() {
		var err error
		if desired, err = r.getDesiredFailoverQuorumStatus(ctx); err != nil {
			return false, err
		}
	}

	if equality.Semantic.DeepEqual(desired, apiv1.FailoverQuorumStatus{}) {
		// Synchronous replication is not configured: when it will be, backends
		// may not wait for the standbys until the checkpointer notices.
		r.forgetSyncStandbysEffective()
	}

	published, err := r.getFailoverQuorumStatus(ctx, cluster)
	if err != nil {
		return false, err
	}

	// The loop runs a second time only after a Capture, which sets
	// a pending state matching the desired one.
	for {
		aligned := 0
		if r.pendingFailoverQuorum != nil &&
			sameFailoverQuorumStatus(r.pendingFailoverQuorum.desired, desired) {
			aligned, err = r.instance.CountStandbysFlushedAtLeast(
				ctx, desired.StandbyNames, r.pendingFailoverQuorum.lsn)
			if err != nil {
				return false, err
			}
		}

		switch decideFailoverQuorumAction(desired, published, r.pendingFailoverQuorum, aligned) {
		case failoverQuorumActionNone:
			r.pendingFailoverQuorum = nil
			return false, nil

		case failoverQuorumActionPublish:
			if err := r.setFailoverQuorumStatus(ctx, cluster, desired); err != nil {
				return false, err
			}
			contextLogger.Info(
				"Failover quorum status published",
				"status", desired,
				"aligned", aligned,
			)
			r.pendingFailoverQuorum = nil
			return false, nil

		case failoverQuorumActionWait:
			contextLogger.Debug(
				"Waiting for the standbys to be aligned before publishing the failover quorum status",
				"lsn", r.pendingFailoverQuorum.lsn,
				"aligned", aligned,
				"required", desired.StandbyNumber,
			)
			return true, nil

		case failoverQuorumActionCapture:
			waiting, err := r.captureFailoverQuorum(ctx, cluster, desired, published)
			if err != nil || waiting {
				return waiting, err
			}
			published = apiv1.FailoverQuorumStatus{}
		}
	}
}

// captureFailoverQuorum empties the published status, which refers to a
// previous configuration and can't be trusted anymore, and records the
// WAL position the standbys have to reach before the desired status is
// published. It returns true when the caller should retry later.
func (r *InstanceReconciler) captureFailoverQuorum(
	ctx context.Context,
	cluster *apiv1.Cluster,
	desired apiv1.FailoverQuorumStatus,
	published apiv1.FailoverQuorumStatus,
) (bool, error) {
	contextLogger := log.FromContext(ctx)

	if !equality.Semantic.DeepEqual(published, apiv1.FailoverQuorumStatus{}) {
		if err := r.setFailoverQuorumStatus(ctx, cluster, apiv1.FailoverQuorumStatus{}); err != nil {
			return false, err
		}
	}

	// The LSN is taken only when the backends are known to wait
	// for the synchronous standbys.
	effective, err := r.ensureSyncStandbysEffective(ctx)
	if err != nil {
		return false, err
	}
	if !effective {
		return true, nil
	}

	lsn, err := r.instance.GetCurrentWALInsertLSN(ctx)
	if err != nil {
		return false, err
	}
	contextLogger.Info(
		"Failover quorum status changed, waiting for the standbys to reach the current WAL position",
		"lsn", lsn,
		"desired", desired,
	)
	r.pendingFailoverQuorum = &pendingFailoverQuorum{desired: desired, lsn: lsn}

	return false, nil
}

// ensureSyncStandbysEffective makes sure that, after a reload that defined the
// synchronous standbys, committing backends really wait for them. It returns
// false when this is not guaranteed yet and the caller should retry.
//
// Committing backends don't read synchronous_standby_names. SyncRepWaitForLSN
// returns immediately when the sync_standbys_status flag in shared memory has
// SYNC_STANDBY_INIT set and SYNC_STANDBY_DEFINED unset, whatever the setting
// says. Only the checkpointer updates the flag (UpdateSharedMemoryConfig,
// SyncRepUpdateSyncStandbysDefined): when it starts, after each checkpoint
// (ProcessCheckpointerInterrupts) and during one (CheckpointWriteDelay), but
// there only if the checkpoint is neither fast nor behind schedule. So a fast
// checkpoint, or one behind schedule, applies a pending reload only when it
// ends, which can take as long as a checkpoint. Until then commits return
// without waiting for the standbys, even if they are listed.
// Walsenders are not affected: they reload on their own
// (WalSndHandleConfigReload, SyncRepInitConfig) and decide which standbys
// count from their own copy of the setting. The flag is the only part that
// depends on the checkpointer. See the
// "sync_standbys_defined and pg_stat_replication" thread on pgsql-hackers
// (October 2025):
// https://www.postgresql.org/message-id/CANwKhkMTkckNSoz0kUYFvaMDA_6g2uuABcvhoowu64e9e%2Bop%3DA%40mail.gmail.com
//
// There is no way to observe the flag, so we request a checkpoint. It is
// fast, and the checkpointer applies a pending reload before starting one, so
// when it completes the flag is in force. The command returns only after a
// checkpoint that started after the request. The flag stays set until synchronous
// replication is disabled, so the checkpoint is requested only when we don't
// know the flag is set. After a PostgreSQL restart the checkpointer applies the
// configuration on disk when it starts, with no reload pending. What we know
// is kept in memory: after an instance manager restart the checkpoint is
// requested again.
//
// Requesting a checkpoint while another one runs makes PostgreSQL run yet
// another. So it is requested once: after a timeout, the next loops check if a
// checkpoint that started after the request has completed, looking at the redo
// location of the last checkpoint.
//
// # Limits
//
//   - A reload can reach the checkpointer after our checkpoint has been
//     requested, because the postmaster forwards it asynchronously. We wait
//     for the new configuration to be loaded before requesting the checkpoint,
//     which makes this very unlikely, but it is not excluded.
//   - Walsenders reload asynchronously too: one could use the previous
//     configuration for a few milliseconds after the reload. When a checkpoint
//     is requested, the position is read after it and covers this window.
//     When the checkpoint is skipped, nothing does.
//   - If the request fails with an error other than the timeout, we can't
//     know whether it was received. It is made again, and PostgreSQL may run
//     an extra checkpoint.
//   - Before PostgreSQL 17, the redo location of a checkpoint is the WAL
//     insert position at its start. A checkpoint that was already running
//     when we read the position has that same redo location if no WAL was
//     written in between, and after a timeout it is taken for the one we
//     requested. The checkpointer applies a reload that was pending during
//     that checkpoint only after it, so the standbys can be considered
//     effective slightly too early. From PostgreSQL 17 a checkpoint writes
//     a record at its start, and the two positions differ.
func (r *InstanceReconciler) ensureSyncStandbysEffective(ctx context.Context) (bool, error) {
	contextLogger := log.FromContext(ctx)

	if r.syncStandbysEffective {
		return true, nil
	}

	if r.checkpointRequestedAtLSN != "" {
		completed, err := r.instance.HasCheckpointCompletedWithRedoAtOrAfter(ctx, r.checkpointRequestedAtLSN)
		if err != nil {
			return false, err
		}
		if !completed {
			return false, nil
		}

		r.syncStandbysEffective = true
		r.checkpointRequestedAtLSN = ""
		return true, nil
	}

	lsn, err := r.instance.GetCurrentWALInsertLSN(ctx)
	if err != nil {
		return false, err
	}
	r.checkpointRequestedAtLSN = lsn

	contextLogger.Info("Requesting a checkpoint to ensure the synchronous standbys are effective", "lsn", lsn)

	checkpointCtx, cancel := context.WithTimeout(ctx, failoverQuorumCheckpointTimeout)
	defer cancel()

	if err := r.instance.RequestCheckpoint(checkpointCtx); err != nil {
		if errors.Is(checkpointCtx.Err(), context.DeadlineExceeded) {
			contextLogger.Info("The checkpoint is taking long, will wait for it",
				"timeout", failoverQuorumCheckpointTimeout)
			return false, nil
		}

		// We don't know if the request has been received
		r.checkpointRequestedAtLSN = ""
		return false, err
	}

	r.syncStandbysEffective = true
	r.checkpointRequestedAtLSN = ""
	return true, nil
}

// forgetSyncStandbysEffective forgets that the synchronous standbys are
// effective, and any checkpoint requested to make them so
func (r *InstanceReconciler) forgetSyncStandbysEffective() {
	r.syncStandbysEffective = false
	r.checkpointRequestedAtLSN = ""
}

// getDesiredFailoverQuorumStatus computes the FailoverQuorum status
// from the synchronous replication configuration of the PostgreSQL instance
func (r *InstanceReconciler) getDesiredFailoverQuorumStatus(
	ctx context.Context,
) (apiv1.FailoverQuorumStatus, error) {
	metadata, err := r.Instance().GetSynchronousReplicationMetadata(ctx)
	if err != nil {
		return apiv1.FailoverQuorumStatus{}, err
	}

	return r.failoverQuorumStatusOf(metadata), nil
}

// failoverQuorumStatusOf computes the FailoverQuorum status promised by a
// synchronous replication configuration of this instance, which is nil when
// synchronous replication is not configured
func (r *InstanceReconciler) failoverQuorumStatusOf(
	config *postgres.SynchronousStandbyNamesConfig,
) apiv1.FailoverQuorumStatus {
	status := apiv1.FailoverQuorumStatus{}
	if config == nil {
		return status
	}

	status.Method = config.Method
	// A new primary changes this field, which makes the status differ from
	// the published one and starts the protocol after a promotion.
	status.Primary = r.instance.GetPodName()
	status.StandbyNumber = config.NumSync

	// We ensure the primary is not included in the standby names
	status.StandbyNames = make([]string, 0, len(config.StandbyNames))
	for _, name := range config.StandbyNames {
		if name == status.Primary {
			continue
		}
		status.StandbyNames = append(status.StandbyNames, name)
	}

	return status
}

// getFailoverQuorumStatus reads the status of the FailoverQuorum object
func (r *InstanceReconciler) getFailoverQuorumStatus(
	ctx context.Context,
	cluster *apiv1.Cluster,
) (apiv1.FailoverQuorumStatus, error) {
	var livingQuorumStatus apiv1.FailoverQuorum
	if err := r.client.Get(ctx, client.ObjectKeyFromObject(cluster), &livingQuorumStatus); err != nil {
		return apiv1.FailoverQuorumStatus{}, err
	}

	return livingQuorumStatus.Status, nil
}

// setFailoverQuorumStatus sets the status of the FailoverQuorum object,
// if it differs from the passed one
func (r *InstanceReconciler) setFailoverQuorumStatus(
	ctx context.Context,
	cluster *apiv1.Cluster,
	status apiv1.FailoverQuorumStatus,
) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		var livingQuorumStatus apiv1.FailoverQuorum

		err := r.client.Get(ctx, client.ObjectKeyFromObject(cluster), &livingQuorumStatus)
		if err != nil {
			return err
		}

		if equality.Semantic.DeepEqual(livingQuorumStatus.Status, status) {
			return nil
		}

		updatedQuorumStatus := livingQuorumStatus.DeepCopy()
		updatedQuorumStatus.Status = status
		return r.client.Status().Update(ctx, updatedQuorumStatus)
	})
}

// pendingFailoverQuorum tracks a FailoverQuorum status that has been computed
// from the PostgreSQL configuration but that has not been published yet,
// because we are still waiting for the standbys to be aligned with the primary.
type pendingFailoverQuorum struct {
	// desired is the status that will be published when the standbys are aligned
	desired apiv1.FailoverQuorumStatus

	// lsn is the WAL insert position of the primary, taken after the
	// configuration backing `desired` became effective (see
	// ensureSyncStandbysEffective). Every transaction acknowledged under a
	// previous configuration has its commit record before it.
	lsn string
}

// failoverQuorumAction is the decision taken by decideFailoverQuorumAction
type failoverQuorumAction int

const (
	// failoverQuorumActionNone means that the published status is already
	// the desired one
	failoverQuorumActionNone failoverQuorumAction = iota

	// failoverQuorumActionCapture means that a change has just been detected
	// (or the desired status changed while waiting): the caller must reset
	// the published status, record the WAL insert LSN as the new pending
	// state once the standbys are effective, and evaluate the decision again.
	failoverQuorumActionCapture

	// failoverQuorumActionWait means that not enough standbys reached the
	// pending LSN yet: the published status must be left untouched (empty)
	// and a new reconciliation loop requested.
	failoverQuorumActionWait

	// failoverQuorumActionPublish means that the desired status is safe to
	// be published
	failoverQuorumActionPublish
)

// sameFailoverQuorumStatus tells if two statuses promise the same, ignoring
// the order of the standbys. A standby that goes down and up again can
// reorder them. Reading that as a change would empty the published status
// until the standbys are aligned again, and without a status the operator
// denies any failover.
//
// The order is irrelevant with FIRST too. It decides which standbys
// PostgreSQL waits for, and so does which of them are connected, that the
// status never tracked. The promise is only that every acknowledged
// transaction is on StandbyNumber of the listed standbys, whichever they
// are, and the operator checks it on the set. It holds before, after and
// while the new order is loaded: a walsender releases a commit only when
// StandbyNumber listed standbys have flushed it.
//
// Repeated names are ignored too: PostgreSQL gives a walsender the priority
// of the first name matching it, so a duplicate changes nothing.
func sameFailoverQuorumStatus(a, b apiv1.FailoverQuorumStatus) bool {
	if !stringset.From(a.StandbyNames).Eq(stringset.From(b.StandbyNames)) {
		return false
	}

	// The standbys have been compared as sets, compare everything else
	a.StandbyNames, b.StandbyNames = nil, nil
	return equality.Semantic.DeepEqual(a, b)
}

// decideFailoverQuorumAction decides what to do with the FailoverQuorum
// status given the desired and the published ones.
//
// The status is published only when at least k of the desired standbys have
// flushed the WAL up to the pending position, taken once the new configuration
// is in force (see updateFailoverQuorumObject).
//
// The `aligned` parameter is the number of members of `desired.StandbyNames`
// that have flushed `pending.lsn`. It is ignored when there is no pending
// state matching the desired one.
func decideFailoverQuorumAction(
	desired apiv1.FailoverQuorumStatus,
	published apiv1.FailoverQuorumStatus,
	pending *pendingFailoverQuorum,
	aligned int,
) failoverQuorumAction {
	if sameFailoverQuorumStatus(desired, published) {
		return failoverQuorumActionNone
	}

	// Nothing is promised by an empty status, so there is nothing to wait for
	if equality.Semantic.DeepEqual(desired, apiv1.FailoverQuorumStatus{}) {
		return failoverQuorumActionPublish
	}

	if pending == nil || !sameFailoverQuorumStatus(pending.desired, desired) {
		return failoverQuorumActionCapture
	}

	if aligned >= desired.StandbyNumber {
		return failoverQuorumActionPublish
	}

	return failoverQuorumActionWait
}

func (r *InstanceReconciler) shouldManageFailoverQuorumObject(cluster *apiv1.Cluster) bool {
	if cluster.Status.TargetPrimary != r.instance.GetPodName() {
		return false
	}
	if cluster.Status.CurrentPrimary != cluster.Status.TargetPrimary {
		return false
	}
	if cluster.Spec.PostgresConfiguration.Synchronous == nil {
		return false
	}

	return cluster.IsFailoverQuorumActive()
}
