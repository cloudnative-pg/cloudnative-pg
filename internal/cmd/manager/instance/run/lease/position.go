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

package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/types"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// liveQueryTimeout bounds the query of the live position. It sits on the path
// of the renewals of the lease, where a hung PostgreSQL must not eat the budget
// that monitorLeaseAge and RenewDeadline rely on.
const liveQueryTimeout = 1 * time.Second

// livePositionQuery returns the flush LSN of a primary and the name of the WAL
// file it falls in, which starts with the current timeline. Nothing is returned
// in recovery: the annotation belongs to the previous primary until this
// instance is one.
//
// The timeline is taken from the WAL file name, not from the control file: the
// latter keeps the old timeline until the checkpoint that follows a promotion
// completes, while the insertion timeline switches as soon as recovery ends.
const livePositionQuery = `SELECT pg_catalog.pg_current_wal_flush_lsn()::text,
	pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_flush_lsn())
 WHERE NOT pg_catalog.pg_is_in_recovery()`

// positionSource is what the client of the lock calls before writing the lease
// to know the position to publish: nil leaves the annotation as it is.
//
// The holder of the record being written decides the source, an empty holder
// meaning Release.
func (r *Runnable) positionSource(ctx context.Context, lease *coordinationv1.Lease) *utils.LeasePosition {
	if position := r.finalPosition.Load(); position != nil {
		return position
	}
	if holder := lease.Spec.HolderIdentity; holder != nil && *holder != "" {
		return r.livePosition(ctx)
	}

	return r.releasePosition(ctx)
}

// livePosition returns the position of this instance while it is running as a
// primary. It returns nil, and the lease is written all the same, when this
// instance is not a primary or when the position cannot be read in time.
func (r *Runnable) livePosition(ctx context.Context) *utils.LeasePosition {
	contextLogger := log.FromContext(ctx)

	ctx, cancel := context.WithTimeout(ctx, liveQueryTimeout)
	defer cancel()

	lsn, walFile, err := r.queryLivePosition(ctx)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			contextLogger.Debug("Cannot read the position of the primary, leaving it as it is on the lease", "err", err)
		}
		return nil
	}

	segment, err := postgres.SegmentFromName(walFile)
	if err != nil {
		contextLogger.Debug("Unexpected WAL file name, leaving the position as it is on the lease",
			"walFile", walFile, "err", err)
		return nil
	}

	return &utils.LeasePosition{
		LSN:      lsn,
		Timeline: int(segment.Tli),
		State:    utils.PgDataStateInProduction,
		Pod:      r.instance.GetPodName(),
	}
}

// queryInstanceLivePosition runs the query of the live position against the
// local instance. It returns sql.ErrNoRows when the instance is in recovery.
func (r *Runnable) queryInstanceLivePosition(ctx context.Context) (string, string, error) {
	db, err := r.instance.GetSuperUserDB()
	if err != nil {
		return "", "", err
	}

	var lsn, walFile string
	if err := db.QueryRowContext(ctx, livePositionQuery).Scan(&lsn, &walFile); err != nil {
		return "", "", err
	}

	return lsn, walFile, nil
}

// Position returns the position annotation of the primary lease, empty if
// there is none. It fails unless this pod holds the lease: only the holder
// writes the annotation, so the value is what the previous holder left.
func (r *Runnable) Position(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.config.RenewDeadline)
	defer cancel()

	podName := r.instance.GetPodName()
	lease, err := r.kubeClient.CoordinationV1().Leases(r.instance.GetNamespaceName()).
		Get(ctx, r.instance.GetClusterName(), metav1.GetOptions{})
	if err != nil {
		return "", err
	}

	if holder := lease.Spec.HolderIdentity; holder == nil || *holder != podName {
		return "", fmt.Errorf("the primary lease is not held by %s, its position is not final", podName)
	}

	return lease.Annotations[utils.LeasePositionAnnotationName], nil
}

// MarkPromoting marks on the primary lease, before this instance promotes,
// that it is about to. It must run before pg_ctl promote.
//
// Until the first renewal after the promotion, the annotation is the one of the
// previous primary: a final position on a timeline that this instance is about
// to leave behind. If this instance is lost in that window, the next replica
// would find a clean shutdown that never happened. The renewals leave the
// marker alone while the instance is in recovery, and replace it as soon as it
// is a primary.
//
// The marker keeps the final position it replaces, if any, so that the next
// replica can still check that it has all the data of that primary.
//
// This is a write of its own, not one of the elector: there is no renewal to
// wait for, and the lock is not safe to share between goroutines. A renewal
// that conflicts with this write reads the lease again and retries.
func (r *Runnable) MarkPromoting(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.config.RenewDeadline)
	defer cancel()

	podName := r.instance.GetPodName()
	leases := r.kubeClient.CoordinationV1().Leases(r.instance.GetNamespaceName())

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		lease, err := leases.Get(ctx, r.instance.GetClusterName(), metav1.GetOptions{})
		if err != nil {
			return err
		}

		if holder := lease.Spec.HolderIdentity; holder == nil || *holder != podName {
			return fmt.Errorf("the primary lease is not held by %s, not marking the promotion", podName)
		}

		marker := utils.LeasePosition{State: utils.LeasePositionStatePromoting, Pod: podName}
		previous, err := utils.ParseLeasePosition(lease.Annotations[utils.LeasePositionAnnotationName])
		if err == nil && (previous.State == utils.PgDataStateShutDown ||
			previous.State == utils.LeasePositionStatePromoting) {
			marker.LSN, marker.Timeline = previous.LSN, previous.Timeline
		}

		value, err := marker.Marshal()
		if err != nil {
			return err
		}
		if lease.Annotations == nil {
			lease.Annotations = make(map[string]string, 1)
		}
		lease.Annotations[utils.LeasePositionAnnotationName] = value

		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		return err
	})
}

// PublishFinalPosition publishes the final position of this instance with a
// renewal of the primary lease, and returns once the API server has it. It is
// called when the postmaster session ended for good, before the instance
// manager stops renewing the lease. A replica that takes the lease over after its TTL, when
// the release does not come in time, then finds the final position of a clean
// shutdown, not the last one of the running primary: the promotion gate checks
// it as for a released lease.
//
// The lease is renewed while pg_control is read, and a read that fails is
// tried again, for at most finalPositionWait: past it, as when this
// instance does not hold the lease, has yielded it, is upgrading in place, is
// failing over, or when PostgreSQL did not stop cleanly, Release publishes
// what it finds, as before.
func (r *Runnable) PublishFinalPosition(ctx context.Context) {
	contextLogger := log.FromContext(ctx)

	if r.instance.InstanceManagerIsUpgrading.Load() {
		return
	}
	r.mu.Lock()
	heldCh := r.heldCh
	yielded := r.yielded.Load()
	r.mu.Unlock()
	if yielded {
		return
	}
	select {
	case <-heldCh:
	default:
		return
	}

	// A failover promotes the target whatever the final position is: holding
	// the lease for it would only delay the failover
	if r.instance.GetClusterOrDefault().Status.Phase == apiv1.PhaseFailOver {
		return
	}
	// The postmaster session ended: the step-down monitor has no PostgreSQL
	// left to stop, and must not end the process before the position is
	// published
	r.mu.Lock()
	if r.cancelMonitor != nil {
		r.cancelMonitor()
	}
	r.mu.Unlock()

	readCtx, cancelRead := context.WithTimeout(ctx, r.finalPositionWait())
	defer cancelRead()

	position := r.readFinalPosition(readCtx)
	if position == nil {
		return
	}
	r.finalPosition.Store(position)
	contextLogger.Info("Publishing the final position of this instance with the primary lease",
		"lsn", position.LSN, "timeline", position.Timeline)

	// The next renewal writes it: give it a lease duration from now, however
	// long the read took
	publishCtx, cancelPublish := context.WithTimeout(ctx, r.config.LeaseDuration)
	defer cancelPublish()
	select {
	case <-r.finalPublished:
	case <-publishCtx.Done():
		contextLogger.Info("The final position was not published with the primary lease in time, " +
			"leaving it to the release")
	}
}

// finalPositionWait is how long the lease is renewed for the final position to
// be published: twice the lease duration, or the time PostgreSQL has to stop
// during a switchover to another instance when it is longer, as the cluster
// already waits that long without a primary.
func (r *Runnable) finalPositionWait() time.Duration {
	wait := 2 * r.config.LeaseDuration
	cluster := r.instance.GetClusterOrDefault()
	target := cluster.Status.TargetPrimary
	if target == "" || target == r.instance.GetPodName() || target == apiv1.PendingFailoverMarker {
		return wait
	}
	if switchover := time.Duration(cluster.GetMaxSwitchoverDelay()) * time.Second; switchover > wait {
		return switchover
	}
	return wait
}

// readFinalPosition reads the position of a clean shutdown from pg_control,
// trying again a read that fails until ctx ends. It returns nil when
// PostgreSQL did not stop cleanly, or when ctx ended first.
func (r *Runnable) readFinalPosition(ctx context.Context) *utils.LeasePosition {
	for {
		// shortcut: a read hung in the kernel keeps its goroutine, at most one per
		// call, as there is no way to stop it
		result := make(chan *utils.LeasePosition, 1)
		go func() { result <- r.releasePosition(ctx) }()

		select {
		case position := <-result:
			switch {
			case position == nil:
				return nil
			case position.State == utils.PgDataStateShutDown:
				return position
			case position.State != utils.LeasePositionStateUnknown:
				return nil
			}
		case <-ctx.Done():
			return nil
		}

		select {
		case <-time.After(r.config.RetryPeriod):
		case <-ctx.Done():
			return nil
		}
	}
}

// leaseWritten closes finalPublished once a write of the lease returned the
// final position with this pod as the holder
func (r *Runnable) leaseWritten(lease *coordinationv1.Lease) {
	position := r.finalPosition.Load()
	if position == nil || lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != r.instance.GetPodName() {
		return
	}
	value, err := position.Marshal()
	if err != nil || lease.Annotations[utils.LeasePositionAnnotationName] != value {
		return
	}
	r.finalPublishedOnce.Do(func() { close(r.finalPublished) })
}

// releasePosition returns the final position of this instance, from the control
// file of PGDATA. PostgreSQL has exited by the time the lease is released, so
// the control file is what is left of it.
//
// It returns nil when the annotation has to stay as it is: this instance was
// never a primary since it took the lease, so the position of the previous
// holder is still the one that matters.
func (r *Runnable) releasePosition(ctx context.Context) *utils.LeasePosition {
	contextLogger := log.FromContext(ctx)
	podName := r.instance.GetPodName()

	unknown := func(err error) *utils.LeasePosition {
		contextLogger.Error(err, "Cannot determine the final position of this instance, "+
			"publishing it as unknown with the primary lease")
		return &utils.LeasePosition{State: utils.LeasePositionStateUnknown, Pod: podName}
	}

	output, err := r.readControldata()
	if err != nil {
		return unknown(err)
	}
	// pg_controldata prints the fields of a damaged control file too
	if strings.Contains(output, "Calculated CRC checksum does not match") {
		return unknown(errors.New("pg_control has a wrong CRC checksum"))
	}
	controlData := utils.ParsePgControldataOutput(output)

	state := utils.PgDataState(controlData.GetDatabaseClusterState())
	switch state {
	case utils.PgDataStateShutDown, utils.PgDataStateShuttingDown, utils.PgDataStateInProduction:
		// There is a position to publish, see below

	case utils.PgDataStateShutDownInRecovery,
		utils.PgDataStateInArchiveRecovery,
		utils.PgDataStateInCrashRecovery,
		utils.PgDataStateStartingUp:
		contextLogger.Warning("This instance was not a primary, leaving the position of the previous "+
			"primary on the primary lease", "state", state)
		return nil

	default:
		return unknown(fmt.Errorf("unexpected cluster state in pg_controldata: %q", state))
	}

	redo, err := types.LSN(controlData.GetLatestCheckpointREDOLocation()).Parse()
	if err != nil {
		return unknown(fmt.Errorf("invalid latest checkpoint's REDO location in pg_controldata: %w", err))
	}

	timelineText, _ := controlData.TryGetLatestCheckpointTimelineID()
	timeline, err := strconv.Atoi(timelineText)
	if err == nil && timeline < 1 {
		err = fmt.Errorf("timeline %d is not valid", timeline)
	}
	if err != nil {
		return unknown(fmt.Errorf("invalid latest checkpoint's TimeLineID in pg_controldata: %w", err))
	}

	position := &utils.LeasePosition{
		LSN:      string(types.Int64ToLSN(walEndBefore(controlData, redo))),
		Timeline: timeline,
		State:    state,
		Pod:      podName,
	}

	if state == utils.PgDataStateShutDown {
		contextLogger.Info("Publishing the final position with the primary lease", "position", position)
	} else {
		contextLogger.Warning("PostgreSQL did not stop cleanly, the position published with the "+
			"primary lease is only a lower bound", "position", position)
	}

	return position
}

// walEndBefore returns where the WAL before the record at lsn ends: lsn
// itself, or the start of its page when the record is the first one there,
// as only the page header is in between.
//
// With archiving enabled, a clean shutdown switches to a new segment and writes
// the shutdown checkpoint as its first record, and that segment is not
// archived. A replica that restored the WAL from the archive stops at the start
// of the segment and has all the data, but not the REDO location.
//
// The geometry of the WAL is the one of pg_controldata. When it is not there,
// lsn is returned, which can only make a replica wait.
func walEndBefore(controlData utils.PgControlData, lsn uint64) uint64 {
	blockSize, err := controlData.GetWALBlockSize()
	if err != nil || blockSize <= 0 {
		return lsn
	}
	segmentSize, err := controlData.GetBytesPerWALSegment()
	if err != nil || segmentSize <= 0 {
		return lsn
	}

	// SizeOfXLogLongPHD on the first page of a segment, SizeOfXLogShortPHD on the others
	header := uint64(24)
	if lsn%uint64(segmentSize) < uint64(blockSize) {
		header = 40
	}
	if lsn%uint64(blockSize) != header {
		return lsn
	}

	return lsn - header
}
