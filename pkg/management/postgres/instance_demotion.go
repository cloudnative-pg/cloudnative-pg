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

package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/fileutils/wals"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// demotionRestartPoll is how often RequestAndWaitDemotion looks for the
// instance running again. It is short, because the instance reports that it
// might be unavailable until then, and the operator skips such an instance
// when it looks for the Pods to roll out.
var demotionRestartPoll = wait.Backoff{
	Duration: 250 * time.Millisecond,
	Steps:    math.MaxInt32,
}

// ErrNotCleanlyShutDown is returned when a former primary stopped, but not in
// a way that allows it to follow the new primary without further work
var ErrNotCleanlyShutDown = errors.New("the instance did not shut down cleanly")

// SetPrimaryLeaseReleaser sets how the primary lease is released while a former
// primary is being demoted in place. It must be called before the instance runs.
func (instance *Instance) SetPrimaryLeaseReleaser(release func(ctx context.Context) error) {
	instance.releasePrimaryLease = release
}

// IsDemoting tells whether a former primary is being demoted in place
func (instance *Instance) IsDemoting() bool {
	return instance.demoting.Load()
}

// RequestAndWaitDemotion asks the lifecycle manager to demote this instance, a
// former primary, in place, and waits until PostgreSQL runs again, as a
// replica.
//
// The alternative is to stop PostgreSQL and the instance manager, and let the
// kubelet restart the container, which demotes the instance when it starts.
// That is what is still done whenever the demotion cannot be completed in
// place: when this returns because the instance manager is exiting, the error
// is the context's.
//
// While waiting, the instance is expected to be down, and the postmaster
// exiting makes the instance manager exit, so that a replica that cannot start
// is not left without a postmaster.
func (instance *Instance) RequestAndWaitDemotion(ctx context.Context, timeout time.Duration) error {
	instance.SetMightBeUnavailable(true)
	instance.demoting.Store(true)
	defer func() {
		instance.demoting.Store(false)
		instance.SetMightBeUnavailable(false)
	}()

	waitCtx, cancel := context.WithTimeoutCause(
		ctx,
		timeout,
		fmt.Errorf("timeout while demoting PostgreSQL"))
	defer cancel()

	now := time.Now()
	instance.instanceCommandChan <- demote
	if err := instance.waitForInstanceRestartedWithBackoff(waitCtx, now, demotionRestartPoll); err != nil {
		return fmt.Errorf("while waiting for the instance to restart as a replica: %w", err)
	}

	return nil
}

// handleDemotion stops this instance, a former primary, and turns it into a
// replica. It reports whether the lifecycle manager has to start PostgreSQL
// again.
//
// It does that only when PostgreSQL stopped cleanly: the control file says so
// and every WAL file was archived. In that case the primary lease can be
// released with a final position, the new primary only promotes once it has
// all the data up to that position, so this instance is a prefix of the new
// timeline and needs no pg_rewind, and the archive has no gap that a replica,
// which does not archive, would leave.
//
// In any other case this returns false, and the lifecycle manager exits as soon
// as the postmaster is gone: the kubelet restarts the container and the startup
// of the instance manager completes the demotion, archiving the WAL files that
// are left and running pg_rewind, if needed.
//
// The signal files are the last thing written, because they make the PGDATA a
// replica one. Until then, an exit takes the path above.
func (instance *Instance) handleDemotion(ctx context.Context) (restartNeeded bool, err error) {
	contextLogger := log.FromContext(ctx)

	giveUp := func(reason error) (bool, error) {
		contextLogger.Error(reason, "Cannot demote the instance in place, "+
			"the instance manager will exit and the demotion will be completed when it restarts")
		// Let the lifecycle manager exit when the postmaster is gone
		instance.SetMightBeUnavailable(false)
		return false, reason
	}

	if err := instance.TryShuttingDownFastImmediate(ctx); err != nil {
		return giveUp(fmt.Errorf("while shutting down the instance: %w", err))
	}

	if err := instance.checkCleanShutdown(ctx); err != nil {
		return giveUp(err)
	}

	if instance.releasePrimaryLease != nil {
		if err := instance.releasePrimaryLease(ctx); err != nil {
			return giveUp(fmt.Errorf("while releasing the primary lease: %w", err))
		}
	}

	if err := instance.Demote(ctx, instance.GetClusterOrDefault()); err != nil {
		return giveUp(fmt.Errorf("while demoting the instance: %w", err))
	}

	return true, nil
}

// checkCleanShutdown checks that the instance stopped in a state that lets it
// be demoted in place, see handleDemotion
func (instance *Instance) checkCleanShutdown(ctx context.Context) error {
	output, err := instance.GetPgControldata()
	if err != nil {
		return err
	}

	return instance.checkCleanShutdownOf(ctx, output)
}

// checkCleanShutdownOf is checkCleanShutdown, given the output of pg_controldata
func (instance *Instance) checkCleanShutdownOf(ctx context.Context, controlData string) error {
	readyWALs := wals.GatherReadyWALFiles(ctx, wals.GatherReadyWALFilesConfig{
		MaxResults: 1,
		PgDataPath: instance.PgData,
	})

	return verifyCleanShutdown(controlData, len(readyWALs.Ready))
}

// verifyCleanShutdown is the decision of checkCleanShutdown, given the output
// of pg_controldata and the number of WAL files waiting to be archived
func verifyCleanShutdown(controlData string, readyWALs int) error {
	state := utils.PgDataState(utils.ParsePgControldataOutput(controlData).GetDatabaseClusterState())
	if state != utils.PgDataStateShutDown {
		return fmt.Errorf("%w: the cluster state is %q", ErrNotCleanlyShutDown, state)
	}

	if readyWALs > 0 {
		return fmt.Errorf("%w: there are WAL files that have not been archived", ErrNotCleanlyShutDown)
	}

	return nil
}
