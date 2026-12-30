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
	"errors"
	"fmt"

	"github.com/cloudnative-pg/machinery/pkg/types"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// promotionVerdict is what the promotion gate decides for a replica that is
// about to promote
type promotionVerdict string

const (
	// promotionProceed means that the replica can promote
	promotionProceed promotionVerdict = "proceed"

	// promotionWait means that the replica must not promote yet, and is
	// evaluated again later, as it may catch up
	promotionWait promotionVerdict = "wait"

	// promotionBlocked means that the replica must not promote, and
	// evaluating it again will not change that. A person has to decide.
	promotionBlocked promotionVerdict = "blocked"
)

// promotionLogLevel is the level at which a decision of the gate is logged
type promotionLogLevel string

const (
	promotionLogInfo    promotionLogLevel = "info"
	promotionLogWarning promotionLogLevel = "warning"
	promotionLogError   promotionLogLevel = "error"
)

// replicaPosition is how far a replica is in the WAL of its timeline
type replicaPosition struct {
	// LSN is the end of the WAL that the replica has, received or replayed
	LSN types.LSN

	// Timeline is the timeline the replica is on. Zero if not known.
	Timeline int
}

// promotionGateInput is what the promotion gate decides on
type promotionGateInput struct {
	// Annotation is the value of the position annotation of the primary lease.
	// Empty when the lease does not have it, or has it empty: both mean that no
	// position was published, which is also how a person accepts a loss.
	Annotation string

	// PodName is the pod that is about to promote
	PodName string

	// Replica is the position of the pod that is about to promote
	Replica replicaPosition

	// ReplicaClusterPromotion tells that the pod is promoted to end the replica
	// cluster mode. The caller sets it from the promotion that is happening,
	// not from the replica cluster configuration, which stays after it.
	ReplicaClusterPromotion bool

	// Failover tells that the operator is failing over to this pod, because
	// the previous primary is not working
	Failover bool
}

// promotionDecision is the result of the promotion gate, with what to log
// about it
type promotionDecision struct {
	Verdict promotionVerdict
	Level   promotionLogLevel
	Message string

	// Details are the key/value pairs to log with the message
	Details []any

	// Unblock tells that waiting may not be enough: the event then says how a
	// person can go on
	Unblock bool
}

// decidePromotion tells whether a replica can promote, given the position that
// the previous primary published on the primary lease.
//
// Only a clean shutdown publishes a position that is final, so it is the only
// case that can hold a replica back: the data is known to exist, and the
// replica is either missing some of it or is on a timeline that is not the one
// the previous primary stopped on. A negative timeline on a final position
// also blocks a switchover, as the replica cannot verify its history.
//
// A failover is not held back, also when the previous primary stopped
// cleanly, as when its pod is deleted: the operator is waiting for this
// promotion, and does not bring the previous primary back before it.
func decidePromotion(input promotionGateInput) promotionDecision {
	// The annotation was left by the primary of this cluster before it was
	// demoted, and the pod has followed another cluster since, on other
	// timelines: it says nothing about the data to be promoted.
	if input.ReplicaClusterPromotion {
		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogInfo,
			Message: "The cluster is leaving the replica cluster mode, ignoring the position on the primary " +
				"lease and proceeding with the promotion",
			Details: []any{"annotation", input.Annotation},
		}
	}

	if input.Annotation == "" {
		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogInfo,
			Message: "The primary lease has no position of the previous primary, proceeding with the promotion",
		}
	}

	leasePosition, err := utils.ParseLeasePosition(input.Annotation)
	if err != nil {
		var invalid *utils.InvalidLeaseTimelineError
		if !input.Failover && errors.As(err, &invalid) && invalid.State == utils.PgDataStateShutDown {
			return promotionDecision{
				Verdict: promotionBlocked,
				Level:   promotionLogError,
				Message: "The previous primary published a negative timeline after a clean shutdown, " +
					"not promoting this replica",
				Details: []any{"leaseTimeline", invalid.Timeline},
				Unblock: true,
			}
		}

		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogWarning,
			Message: "The position of the previous primary on the primary lease cannot be understood, " +
				"proceeding with the promotion",
			Details: []any{"value", input.Annotation, "err", err.Error()},
		}
	}

	switch leasePosition.State {
	case utils.LeasePositionStateUnknown:
		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogWarning,
			Message: "The position of the previous primary is not known, " +
				"proceeding with the promotion without being able to check it",
			Details: []any{"writer", leasePosition.Pod},
		}

	case utils.LeasePositionStatePromoting:
		if leasePosition.Pod == input.PodName {
			return promotionDecision{
				Verdict: promotionProceed,
				Level:   promotionLogInfo,
				Message: "This pod already passed the promotion gate, proceeding with the promotion",
			}
		}

		// The pod that started to promote may have left the final position of
		// the previous primary. It is checked on the timeline it was written
		// on, as a pod on a later one has followed a promotion that happened.
		if !input.Failover && leasePosition.Timeline != 0 && leasePosition.Timeline == input.Replica.Timeline {
			return decideAfterCleanShutdown(input, leasePosition)
		}

		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogWarning,
			Message: "Another pod started to promote and did not complete it, proceeding with the promotion",
			Details: []any{
				"writer", leasePosition.Pod,
				"leaseLSN", leasePosition.LSN,
				"leaseTimeline", leasePosition.Timeline,
			},
		}

	case utils.PgDataStateShutDown:
		if !input.Failover {
			return decideAfterCleanShutdown(input, leasePosition)
		}
	}

	return decideAfterFailover(input, leasePosition)
}

// timelineNeedsRefresh tells whether to request a checkpoint before deciding.
// The timeline of the replica comes from the control file and lags the replay:
// a refresh is needed when it is earlier than the one on the lease and
// decidePromotion decides on it.
//
// A failover only reports, and must not wait for a checkpoint. A replica that
// is missing WAL after a clean shutdown waits whatever its timeline. Not every
// other case that ignores the timeline is skipped: an unneeded refresh only
// costs a checkpoint.
func timelineNeedsRefresh(input promotionGateInput) bool {
	if input.ReplicaClusterPromotion || input.Failover || input.Annotation == "" {
		return false
	}

	leasePosition, err := utils.ParseLeasePosition(input.Annotation)
	if err != nil || input.Replica.Timeline >= leasePosition.Timeline {
		return false
	}

	switch leasePosition.State {
	case utils.LeasePositionStatePromoting:
		return leasePosition.Pod != input.PodName

	case utils.PgDataStateShutDown:
		leaseLSN, leaseErr := types.LSN(leasePosition.LSN).Parse()
		replicaLSN, replicaErr := input.Replica.LSN.Parse()
		return leaseErr == nil && replicaErr == nil && leaseLSN <= replicaLSN
	}

	return false
}

// decideAfterCleanShutdown is the decision of the gate when the previous
// primary published a final position
func decideAfterCleanShutdown(input promotionGateInput, leasePosition *utils.LeasePosition) promotionDecision {
	details := []any{
		"writer", leasePosition.Pod,
		"leaseLSN", leasePosition.LSN,
		"leaseTimeline", leasePosition.Timeline,
		"replicaLSN", input.Replica.LSN,
		"replicaTimeline", input.Replica.Timeline,
	}

	leaseLSN, err := types.LSN(leasePosition.LSN).Parse()
	if err != nil || leasePosition.Timeline == 0 {
		return promotionDecision{
			Verdict: promotionProceed,
			Level:   promotionLogWarning,
			Message: "The position of the previous primary on the primary lease is incomplete, " +
				"proceeding with the promotion without being able to check it",
			Details: details,
		}
	}

	replicaLSN, err := input.Replica.LSN.Parse()
	if err != nil || input.Replica.Timeline == 0 {
		return promotionDecision{
			Verdict: promotionWait,
			Level:   promotionLogWarning,
			Message: "The position of this replica is not available, waiting before checking " +
				"that it has all the data of the previous primary",
			Details: details,
		}
	}

	// A later timeline blocks first. Then missing WAL is reported before an
	// earlier timeline: the replica waits for that WAL in both cases.
	switch {
	case input.Replica.Timeline > leasePosition.Timeline:
		return promotionDecision{
			Verdict: promotionBlocked,
			Level:   promotionLogError,
			Message: "This replica is on a later timeline than the one the previous primary stopped on, " +
				"it may have diverged, not promoting it",
			Details: details,
			Unblock: true,
		}

	case leaseLSN > replicaLSN:
		return promotionDecision{
			Verdict: promotionWait,
			Level:   promotionLogWarning,
			Message: "This replica does not have all the data of the previous primary, which exists only " +
				"there, waiting for the missing WAL to be delivered by the archive",
			Details: append(details, "missingBytes", leaseLSN-replicaLSN),
			Unblock: true,
		}

	case input.Replica.Timeline < leasePosition.Timeline:
		return promotionDecision{
			Verdict: promotionWait,
			Level:   promotionLogInfo,
			Message: "This replica is on an earlier timeline than the one the previous primary stopped on, " +
				"waiting for it to catch up",
			Details: details,
		}
	}

	return promotionDecision{
		Verdict: promotionProceed,
		Level:   promotionLogInfo,
		Message: "This replica has all the data of the previous primary, proceeding with the promotion",
		Details: details,
	}
}

// decideAfterFailover is the decision of the gate when the previous primary did
// not publish a final position, which is what a failover looks like, or when
// the operator is failing over. The replica promotes, and what is known about
// the data it may be missing is reported.
func decideAfterFailover(input promotionGateInput, leasePosition *utils.LeasePosition) promotionDecision {
	details := []any{
		"writer", leasePosition.Pod,
		"state", leasePosition.State,
		"leaseLSN", leasePosition.LSN,
		"leaseTimeline", leasePosition.Timeline,
		"replicaLSN", input.Replica.LSN,
		"replicaTimeline", input.Replica.Timeline,
	}

	message := "The previous primary did not leave a final position on the primary lease, " +
		"proceeding with the promotion"
	if leasePosition.State == utils.PgDataStateShutDown {
		message = "The previous primary stopped cleanly, but a failover is not held back, " +
			"proceeding with the promotion"
	}

	// The positions can be compared only on the same timeline. The difference
	// is a lower bound: the previous primary may have written for up to about
	// a renewal period after the position was published.
	leaseLSN, leaseErr := types.LSN(leasePosition.LSN).Parse()
	replicaLSN, replicaErr := input.Replica.LSN.Parse()
	if leaseErr == nil && replicaErr == nil &&
		leasePosition.Timeline != 0 && leasePosition.Timeline == input.Replica.Timeline {
		missing := uint64(0)
		if leaseLSN > replicaLSN {
			missing = leaseLSN - replicaLSN
		}
		details = append(details, "possiblyMissingBytes", missing)
		message = fmt.Sprintf("%s, at least %d bytes of WAL may not be on this replica", message, missing)
	}

	return promotionDecision{
		Verdict: promotionProceed,
		Level:   promotionLogWarning,
		Message: message,
		Details: details,
	}
}

// unblockPromotionHint is what a person can do when the gate blocks a promotion,
// or holds it back for WAL that may not come
const unblockPromotionHint = "To promote this replica anyway, accepting the loss of the data that only the " +
	"previous primary has, remove the annotation of the primary lease " +
	"(kubectl annotate lease <cluster> " + utils.LeasePositionAnnotationName + "-). " +
	"To avoid that loss, promote the previous primary back " +
	"(kubectl cnpg promote --force <cluster> <previous primary>)"
