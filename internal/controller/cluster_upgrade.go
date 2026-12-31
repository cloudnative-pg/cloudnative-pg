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
	"errors"
	"fmt"
	"reflect"

	"github.com/cloudnative-pg/machinery/pkg/log"
	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/client/remote"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/persistentvolumeclaim"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// errLogShippingReplicaElected is raised when the pod update process needs
// to select a new primary before upgrading the old primary, but the chosen
// instance is not connected via streaming replication
var errLogShippingReplicaElected = errors.New("log shipping replica elected as a new post-switchover primary")

// errRolloutDelayed is raised when a pod rollout has been delayed because
// of the operator configuration
var errRolloutDelayed = errors.New("pod rollout delayed")

type rolloutReason = string

// rolloutRequiredInstances rolls out the instances needing it and, when the
// approval of the rollouts is required, reports in the PendingRestart condition
// the restarts waiting for the user authorization
func (r *ClusterReconciler) rolloutRequiredInstances(
	ctx context.Context,
	cluster *apiv1.Cluster,
	podList *postgres.PostgresqlStatusList,
) (bool, error) {
	pending := newPendingRestarts()

	done, err := r.rolloutInstances(ctx, cluster, podList, pending)
	if done || err != nil {
		// A rollout has been started, the condition is left as it is:
		// the rollout itself will change what is pending
		return done, err
	}

	return false, r.reconcilePendingRestartCondition(ctx, cluster, podList, pending)
}

// rolloutInstances rolls out the first instance needing it, replicas first and
// the primary last, unless the approval is missing: in that case the
// instance is recorded in the passed pending restarts and the next one is
// considered. It returns true when a rollout has been started.
func (r *ClusterReconciler) rolloutInstances(
	ctx context.Context,
	cluster *apiv1.Cluster,
	podList *postgres.PostgresqlStatusList,
	pending *pendingRestarts,
) (bool, error) {
	// The following code works under the assumption that podList.Items list is ordered
	// by lag (primary first)

	// upgrade all the replicas starting from the more lagged
	var primaryPostgresqlStatus *postgres.PostgresqlStatus
	for i := len(podList.Items) - 1; i >= 0; i-- {
		postgresqlStatus := podList.Items[i]

		// If this pod is the current primary, we upgrade it in the last step
		if cluster.Status.CurrentPrimary == postgresqlStatus.Pod.Name {
			primaryPostgresqlStatus = &podList.Items[i]
			continue
		}

		if cluster.IsInstanceFenced(postgresqlStatus.Pod.Name) {
			continue
		}

		podRollout := isInstanceNeedingRollout(ctx, postgresqlStatus, cluster)
		if !podRollout.required {
			continue
		}

		// A resized pod takes no rollout slot. A rejected resize is tried
		// again at every pass until the pod is rolled out.
		resized, err := r.resizeInstanceInPlace(ctx, cluster, postgresqlStatus.Pod, podRollout.resizedPod)
		if err != nil {
			return false, err
		}
		if resized {
			continue
		}

		if pending.holdUntilAuthorized(cluster, postgresqlStatus.Pod, podRollout, roleReplica) {
			continue
		}

		managerResult := r.rolloutManager.CoordinateRollout(client.ObjectKeyFromObject(cluster), postgresqlStatus.Pod.Name)
		if !managerResult.RolloutAllowed {
			r.Recorder.Eventf(
				cluster,
				"Normal",
				"RolloutDelayed",
				"Rollout of pod %s have been delayed for %s",
				postgresqlStatus.Pod.Name,
				managerResult.TimeToWait.String(),
			)
			return false, errRolloutDelayed
		}

		restartMessage := fmt.Sprintf("Restarting instance %s, because: %s",
			postgresqlStatus.Pod.Name, podRollout.reason)
		if err := r.RegisterPhase(ctx, cluster, apiv1.PhaseUpgrade, restartMessage); err != nil {
			return false, fmt.Errorf("postgresqlStatus pod name: %s, %w", postgresqlStatus.Pod.Name, err)
		}

		return true, r.upgradePod(ctx, cluster, postgresqlStatus.Pod, restartMessage)
	}

	// report an error if there is no primary. This condition should never happen because
	// `reconcileTargetPrimaryFromPods()` is executed before this function
	if primaryPostgresqlStatus == nil {
		return false, fmt.Errorf("expected 1 primary PostgreSQL but none found")
	}

	// from now on we know we have a primary instance

	if cluster.IsInstanceFenced(primaryPostgresqlStatus.Pod.Name) {
		return false, nil
	}

	// we first check whether a restart is needed given the provided condition
	podRollout := isInstanceNeedingRollout(ctx, *primaryPostgresqlStatus, cluster)
	if !podRollout.required {
		return false, nil
	}

	// if the primary instance is marked for restart due to hot standby sensitive parameter decrease,
	// it should be restarted by the instance manager itself.
	//
	// This takes precedence over any other rollout of the primary, a Pod spec
	// change included: the lower value has to reach the primary with an
	// in-place restart before anything else, otherwise a switchover or a
	// recreated primary would run with a value lower than the one of its
	// replicas and replication would break. The other rollout happens on a
	// following pass, once the primary has been restarted.
	if primaryPostgresqlStatus.PendingRestartForDecrease {
		return r.handlePrimaryRestartForDecrease(ctx, cluster, *primaryPostgresqlStatus.Pod, pending)
	}

	// Nothing restarts, so a resized primary needs no switchover.
	resized, err := r.resizeInstanceInPlace(ctx, cluster, primaryPostgresqlStatus.Pod, podRollout.resizedPod)
	if resized || err != nil {
		return false, err
	}

	// If the rollouts require approval, the primary waits for the user
	// authorization and no rollout slot is consumed.
	if pending.holdUntilAuthorized(cluster, primaryPostgresqlStatus.Pod, podRollout, rolePrimary) {
		return false, nil
	}

	// If the primary update strategy is supervised, we should not consume a rollout slot.
	// The user must issue a switchover manually.
	if cluster.GetPrimaryUpdateStrategy() == apiv1.PrimaryUpdateStrategySupervised {
		contextLogger := log.FromContext(ctx)
		contextLogger.Info("Waiting for the user to request a switchover to complete the rolling update",
			"primaryPod", primaryPostgresqlStatus.Pod.Name,
			"reason", podRollout.reason)
		if err := r.RegisterPhase(ctx, cluster, apiv1.PhaseWaitingForUser,
			"User must issue a supervised switchover"); err != nil {
			return false, err
		}
		return true, nil
	}

	managerResult := r.rolloutManager.CoordinateRollout(
		client.ObjectKeyFromObject(cluster),
		primaryPostgresqlStatus.Pod.Name)
	if !managerResult.RolloutAllowed {
		r.Recorder.Eventf(
			cluster,
			"Normal",
			"RolloutDelayed",
			"Rollout of pod %s have been delayed for %s",
			primaryPostgresqlStatus.Pod.Name,
			managerResult.TimeToWait.String(),
		)
		return false, errRolloutDelayed
	}

	return r.updatePrimaryPod(ctx, cluster, podList, *primaryPostgresqlStatus.Pod,
		podRollout.canBeInPlace, podRollout.reason)
}

func (r *ClusterReconciler) switchPrimary(
	ctx context.Context,
	cluster *apiv1.Cluster,
	currentPrimaryName string,
	targetPrimaryName string,
	reason rolloutReason,
) (bool, error) {
	r.Recorder.Eventf(cluster, "Normal", "Switchover",
		"Initiating switchover to %s to upgrade %s", targetPrimaryName, currentPrimaryName)
	if err := r.RegisterPhase(ctx, cluster, apiv1.PhaseUpgrade, reason); err != nil {
		return false, err
	}
	if err := r.setPrimaryInstance(ctx, cluster, targetPrimaryName); err != nil {
		return false, err
	}
	return true, nil
}

func (r *ClusterReconciler) updatePrimaryPod(
	ctx context.Context,
	cluster *apiv1.Cluster,
	podList *postgres.PostgresqlStatusList,
	primaryPod corev1.Pod,
	inPlacePossible bool,
	reason rolloutReason,
) (bool, error) {
	contextLogger := log.FromContext(ctx)
	contextLogger = contextLogger.WithValues("primaryPod", primaryPod.Name)

	if cluster.GetPrimaryUpdateMethod() == apiv1.PrimaryUpdateMethodRestart {
		if inPlacePossible {
			// In-place restart is possible
			return r.restartPrimaryInPlace(ctx, cluster, primaryPod, reason)
		}
		// The pod needs to be deleted and recreated for the change to be applied
		contextLogger.Info("Restarting primary instance without a switchover first",
			"reason", reason)
		err := r.RegisterPhase(ctx, cluster, apiv1.PhaseInplaceDeletePrimaryRestart, reason)
		if err != nil {
			return false, err
		}
		err = r.upgradePod(ctx, cluster, &primaryPod, reason)
		return err == nil, err
	}

	// if the cluster has more than one instance, we should trigger a switchover before upgrading
	if cluster.Status.Instances > 1 && len(podList.Items) > 1 {
		// A WAL-archiver plugin was enabled on a cluster whose primary Pod predates
		// it, so the primary lacks the injected sidecar and cannot archive WAL. A
		// switchover cannot roll it out: demoting the primary runs ArchiveAllReadyWALs
		// before pg_rewind (see instance_startup.go), and that archiving needs the
		// sidecar that is still missing, so the demotion would never complete.
		// Recreate the Pod in place instead: it comes back as primary with the
		// sidecar, archiving resumes, and no demotion or rewind is involved.
		sidecarMissing, err := archiverSidecarMissingOnPrimary(ctx, &primaryPod, cluster)
		if err != nil {
			return false, err
		}
		if sidecarMissing {
			return r.recreatePrimaryInPlace(ctx, cluster, &primaryPod, reason)
		}

		// If this is not a replica cluster, podList.Items[1] is the first replica,
		// as the pod list is sorted in the same order we use for switchover / failover.
		// This may not be true for replica clusters, where every instance is a replica
		// from the PostgreSQL point-of-view.
		targetInstance := podList.Items[1]

		// If this is a replica cluster, the target primary we chose may be
		// the one we're trying to upgrade, as the list isn't sorted. In
		// this case, we promote the first instance of the list
		if targetInstance.Pod.Name == primaryPod.Name {
			targetInstance = podList.Items[0]
		}

		// Before promoting a replica, the instance manager will wait for the WAL receiver
		// process to be down. We're doing that to avoid losing data written on the primary.
		// This protection can work only when the streaming connection is active.
		// Given that, we refuse to promote a replica when the streaming connection
		// is not active.
		if !targetInstance.IsWalReceiverActive {
			contextLogger.Info(
				"chosen new primary is still not connected via streaming replication. "+
					"Delaying the switchover",
				"updateReason", reason,
				"currentPrimary", primaryPod.Name,
				"targetPrimary", targetInstance.Pod.Name,
			)
			return false, errLogShippingReplicaElected
		}

		contextLogger.Info("The primary needs to be restarted, we'll trigger a switchover to do that",
			"reason", reason,
			"currentPrimary", primaryPod.Name,
			"targetPrimary", targetInstance.Pod.Name)
		podList.LogStatus(ctx)

		return r.switchPrimary(ctx, cluster, primaryPod.Name, targetInstance.Pod.Name, reason)
	}

	// if there is only one instance in the cluster, we should upgrade it even if it's a primary
	if err := r.RegisterPhase(ctx, cluster, apiv1.PhaseUpgrade,
		fmt.Sprintf("The primary instance needs to be restarted: %s, reason: %s",
			primaryPod.Name, reason),
	); err != nil {
		return false, fmt.Errorf("postgresqlStatus for pod %s: %w", primaryPod.Name, err)
	}

	return true, r.upgradePod(ctx, cluster, &primaryPod, reason)
}

// handlePrimaryRestartForDecrease handles a primary that needs a restart
// after a decrease of the hot standby sensitive parameters.
//
// The instance manager restarts it by itself, unless the rollouts require
// approval: in that case it is up to us, once the user authorizes it.
func (r *ClusterReconciler) handlePrimaryRestartForDecrease(
	ctx context.Context,
	cluster *apiv1.Cluster,
	primaryPod corev1.Pod,
	pending *pendingRestarts,
) (bool, error) {
	if !cluster.IsRolloutApprovalRequired() {
		return false, nil
	}

	// A restart explicitly requested by the user is never held back
	if !isRestartRequestedByUser(&primaryPod, cluster) {
		pending.addDecreaseOfSensitiveParameters()
		if !cluster.IsRestartAuthorized() {
			return false, nil
		}
	}

	return r.restartPrimaryInPlace(ctx, cluster, primaryPod, "decrease of hot standby sensitive parameters")
}

// restartPrimaryInPlace asks the instance manager of the primary to restart
// PostgreSQL in-place
func (r *ClusterReconciler) restartPrimaryInPlace(
	ctx context.Context,
	cluster *apiv1.Cluster,
	primaryPod corev1.Pod,
	reason rolloutReason,
) (bool, error) {
	if err := r.updateRestartAnnotation(ctx, cluster, primaryPod); err != nil {
		return false, err
	}
	log.FromContext(ctx).Info(
		"Restarting primary instance in-place",
		"primaryPod", primaryPod.Name,
		"reason", reason,
	)
	err := r.RegisterPhase(ctx, cluster, apiv1.PhaseInplacePrimaryRestart, reason)
	return err == nil, err
}

func (r *ClusterReconciler) updateRestartAnnotation(
	ctx context.Context,
	cluster *apiv1.Cluster,
	primaryPod corev1.Pod,
) error {
	contextLogger := log.FromContext(ctx)
	if clusterRestart, ok := cluster.Annotations[utils.ClusterRestartAnnotationName]; ok &&
		(primaryPod.Annotations == nil || primaryPod.Annotations[utils.ClusterRestartAnnotationName] != clusterRestart) {
		contextLogger.Info(
			"Setting restart annotation on primary pod as needed",
			"label", utils.ClusterRestartAnnotationName)
		original := primaryPod.DeepCopy()
		if primaryPod.Annotations == nil {
			primaryPod.Annotations = make(map[string]string)
		}
		primaryPod.Annotations[utils.ClusterRestartAnnotationName] = clusterRestart
		if err := r.Patch(ctx, &primaryPod, client.MergeFrom(original)); err != nil {
			return err
		}
	}
	return nil
}

// rollout describes whether a rollout should happen, and if so whether it can
// be done in-place, and what the reason for the rollout is
type rollout struct {
	required     bool
	canBeInPlace bool

	needsToChangeOperatorImage bool
	needsToChangeOperandImage  bool

	// resizedPod is set when the rollout can be avoided by resizing the pod
	// in place. It is the pod with the new container resources, and with
	// the pod spec annotation recording them. Ignoring it recreates the pod.
	resizedPod *corev1.Pod

	reason string
}

type rolloutChecker func(
	ctx context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) (rollout, error)

func isInstanceNeedingRollout(
	ctx context.Context,
	status postgres.PostgresqlStatus,
	cluster *apiv1.Cluster,
) rollout {
	if !status.IsPodReady || status.MightBeUnavailable {
		return rollout{}
	}

	if status.ExecutableHash == "" {
		// This is an old instance manager.
		// We need to replace it with one supporting the online operator upgrade feature
		return rollout{
			required: true,
			reason: fmt.Sprintf("pod '%s' is not reporting the executable hash",
				status.Pod.Name),
			needsToChangeOperatorImage: true,
		}
	}

	if podRollout := isPodNeedingRollout(ctx, status.Pod, cluster); podRollout.required {
		return podRollout
	}

	if status.PendingRestart {
		return rollout{
			required:     true,
			reason:       "Postgres needs a restart to apply some configuration changes",
			canBeInPlace: true,
		}
	}

	return rollout{}
}

// isConfigNonUniformityFromUpgrade returns true when config hash differences
// across pods are caused by an operator upgrade (different hash algorithms)
// rather than config propagation. It groups pods by operator version (using
// both bootstrap image and executable hash) and checks whether each group
// is internally uniform.
func isConfigNonUniformityFromUpgrade(instancesStatus postgres.PostgresqlStatusList) bool {
	type versionKey struct {
		image          string
		executableHash string
	}
	hashByVersion := make(map[versionKey]string, len(instancesStatus.Items))
	for i := range instancesStatus.Items {
		pod := instancesStatus.Items[i].Pod
		if pod == nil {
			continue
		}
		// Rendered image: a webhook enabled after some Pods were created
		// would otherwise split one operator version in two.
		opImage, err := renderedImage(pod, specs.GetBootstrapControllerImageName)
		if err != nil {
			continue
		}
		configHash := instancesStatus.Items[i].LoadedConfigurationHash
		if configHash == "" {
			continue
		}
		key := versionKey{
			image:          opImage,
			executableHash: instancesStatus.Items[i].ExecutableHash,
		}
		if existing, ok := hashByVersion[key]; ok {
			if existing != configHash {
				// Same version, different hashes: config still propagating
				return false
			}
		} else {
			hashByVersion[key] = configHash
		}
	}

	return len(hashByVersion) > 1
}

// isPodNeedingRollout checks if a given cluster instance needs a rollout by comparing its current state
// with its expected state defined inside the cluster struct.
//
// Arguments:
//
// - The status of a postgres cluster instance.
//
// - The cluster struct containing the desired state.
//
// Returns:
//
// - a rollout object including whether a restart is required, and the reason
func isPodNeedingRollout(
	ctx context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) rollout {
	contextLogger := log.FromContext(ctx)
	applyCheckers := func(checkers map[string]rolloutChecker) rollout {
		for message, check := range checkers {
			podRollout, err := check(ctx, pod, cluster)
			if err != nil {
				contextLogger.Error(err, "while checking if pod needs rollout")
				continue
			}
			if podRollout.required {
				if podRollout.reason == "" {
					podRollout.reason = message
				}
				if podRollout.resizedPod != nil {
					contextLogger.Info("Pod in-place resize required", "podName", pod.Name, "reason", podRollout.reason)
				} else {
					contextLogger.Info("Pod rollout required", "podName", pod.Name, "reason", podRollout.reason)
				}
				return podRollout
			}
		}
		return rollout{}
	}

	checkers := map[string]rolloutChecker{
		"pod has missing PVCs":                     checkHasMissingPVCs,
		"pod projected volume is outdated":         checkProjectedVolumeIsOutdated,
		"pod image is outdated":                    checkPodImageIsOutdated,
		"cluster has different restart annotation": checkClusterHasDifferentRestartAnnotation,
	}

	podRollout := applyCheckers(checkers)
	if podRollout.required {
		return podRollout
	}

	// If the cluster is annotated with `cnpg.io/reconcilePodSpec: disabled`,
	// we avoid checking the PodSpec
	if utils.IsPodSpecReconciliationDisabled(&cluster.ObjectMeta) {
		return rollout{}
	}

	// If the pod has a valid PodSpec annotation, that's the final check.
	// If not, we should perform additional legacy checks
	if hasValidPodSpec(pod) {
		return applyCheckers(map[string]rolloutChecker{
			"PodSpec is outdated": checkPodSpecIsOutdated,
		})
	}

	// These checks are subsumed by the PodSpec checker
	checkers = map[string]rolloutChecker{
		"pod environment is outdated":         checkPodEnvironmentIsOutdated,
		"pod scheduler is outdated":           checkSchedulerIsOutdated,
		"pod needs updated topology":          checkPodNeedsUpdatedTopology,
		"pod bootstrap container is outdated": checkPodBootstrapImage,
	}
	podRollout = applyCheckers(checkers)
	if podRollout.required {
		return podRollout
	}

	return rollout{}
}

// recordedPodSpec returns the PodSpec the operator rendered for this Pod, as
// stored in the `cnpg.io/podSpec` annotation, and whether a valid record exists.
func recordedPodSpec(pod *corev1.Pod) (*corev1.PodSpec, bool) {
	podSpecAnnotation, hasStoredPodSpec := pod.Annotations[utils.PodSpecAnnotationName]
	if !hasStoredPodSpec {
		return nil, false
	}

	var storedPodSpec corev1.PodSpec
	if err := json.Unmarshal([]byte(podSpecAnnotation), &storedPodSpec); err != nil {
		return nil, false
	}

	return &storedPodSpec, true
}

// check if the pod has a valid podSpec
func hasValidPodSpec(pod *corev1.Pod) bool {
	_, ok := recordedPodSpec(pod)
	return ok
}

// renderedImage extracts a container image from the PodSpec the operator
// rendered for this Pod. A mutating admission webhook (a registry mirror, for
// instance) can rewrite the live image, which would then never match the
// target and make the operator replace the Pod forever. It falls back to the
// live Pod when there is no valid record.
func renderedImage(pod *corev1.Pod, extract func(corev1.Pod) (string, error)) (string, error) {
	if storedPodSpec, ok := recordedPodSpec(pod); ok {
		return extract(corev1.Pod{Spec: *storedPodSpec})
	}

	return extract(*pod)
}

func checkPodNeedsUpdatedTopology(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	if reflect.DeepEqual(cluster.Spec.TopologySpreadConstraints, pod.Spec.TopologySpreadConstraints) {
		return rollout{}, nil
	}

	return rollout{
		required: true,
		reason: fmt.Sprintf(
			"pod '%s' does not have up-to-date TopologySpreadConstraints. It needs to match the cluster's constraints.",
			pod.Name,
		),
	}, nil
}

func checkSchedulerIsOutdated(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	if cluster.Spec.SchedulerName == "" || cluster.Spec.SchedulerName == pod.Spec.SchedulerName {
		return rollout{}, nil
	}

	return rollout{
		required: true,
		reason: fmt.Sprintf(
			"scheduler name changed from: '%s', to '%s'",
			pod.Spec.SchedulerName,
			cluster.Spec.SchedulerName,
		),
	}, nil
}

func checkProjectedVolumeIsOutdated(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	isNilOrZero := func(vs *corev1.ProjectedVolumeSource) bool {
		return vs == nil || len(vs.Sources) == 0
	}

	// Check if there is a change in the projected volume configuration
	currentProjectedVolumeConfiguration := getProjectedVolumeConfigurationFromPod(*pod)
	desiredProjectedVolumeConfiguration := cluster.Spec.ProjectedVolumeTemplate.DeepCopy()

	// we do not need to raise a rollout if the desired and current projected volume source equal to zero-length or nil
	if isNilOrZero(desiredProjectedVolumeConfiguration) && isNilOrZero(currentProjectedVolumeConfiguration) {
		return rollout{}, nil
	}

	if desiredProjectedVolumeConfiguration != nil && desiredProjectedVolumeConfiguration.DefaultMode == nil {
		defaultMode := corev1.ProjectedVolumeSourceDefaultMode
		desiredProjectedVolumeConfiguration.DefaultMode = &defaultMode
	}

	if reflect.DeepEqual(currentProjectedVolumeConfiguration, desiredProjectedVolumeConfiguration) {
		return rollout{}, nil
	}

	return rollout{
		required: true,
		reason: fmt.Sprintf("projected volume configuration changed, old: %+v, new: %+v",
			currentProjectedVolumeConfiguration,
			desiredProjectedVolumeConfiguration),
	}, nil
}

func getProjectedVolumeConfigurationFromPod(pod corev1.Pod) *corev1.ProjectedVolumeSource {
	for _, volume := range pod.Spec.Volumes {
		if volume.Name != "projected" {
			continue
		}

		return volume.Projected
	}

	return nil
}

func checkPodImageIsOutdated(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	targetImageName := cluster.Status.Image

	pgCurrentImageName, err := renderedImage(pod, specs.GetPostgresImageName)
	if err != nil {
		return rollout{}, err
	}

	if pgCurrentImageName == targetImageName {
		return rollout{}, nil
	}

	return rollout{
		required: true,
		reason: fmt.Sprintf("the instance is using a different image: %s -> %s",
			pgCurrentImageName, targetImageName),
		needsToChangeOperandImage: true,
	}, nil
}

// checkPodBootstrapImage is only reached for Pods without a valid podSpec
// annotation, so the live Pod is the only source for the image.
func checkPodBootstrapImage(_ context.Context, pod *corev1.Pod, _ *apiv1.Cluster) (rollout, error) {
	if configuration.Current.EnableInstanceManagerInplaceUpdates {
		return rollout{}, nil
	}

	opCurrentImageName, err := specs.GetBootstrapControllerImageName(*pod)
	if err != nil {
		return rollout{}, err
	}

	if opCurrentImageName == configuration.Current.OperatorImageName {
		return rollout{}, nil
	}

	// We need to apply a different version of the instance manager
	return rollout{
		required: true,
		reason: fmt.Sprintf("the instance is using an old bootstrap container image: %s -> %s",
			opCurrentImageName, configuration.Current.OperatorImageName),
		needsToChangeOperatorImage: true,
	}, nil
}

func checkHasMissingPVCs(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	if persistentvolumeclaim.InstanceHasMissingMounts(cluster, pod) {
		return rollout{
			required: true,
			reason:   "attaching a new PVC to the instance Pod",
		}, nil
	}
	return rollout{}, nil
}

func checkClusterHasDifferentRestartAnnotation(
	_ context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) (rollout, error) {
	// If the pod restart value doesn't match with the one contained in the cluster, restart the pod.
	if isRestartRequestedByUser(pod, cluster) {
		return rollout{
			required: true,
			reason:   "cluster has been explicitly restarted via annotation",
		}, nil
	}

	return rollout{}, nil
}

// isRestartRequestedByUser returns true when the user asked to restart the
// cluster, via the restart annotation, and the pod has not been restarted yet
func isRestartRequestedByUser(pod *corev1.Pod, cluster *apiv1.Cluster) bool {
	clusterRestart, ok := cluster.Annotations[utils.ClusterRestartAnnotationName]
	return ok && clusterRestart != pod.Annotations[utils.ClusterRestartAnnotationName]
}

// checkPodEnvironmentIsOutdated checks if the environment variables in the pod have changed.
//
// Deprecated: this function doesn't take into account plugin changes, use PodSpec annotation.
func checkPodEnvironmentIsOutdated(_ context.Context, pod *corev1.Pod, cluster *apiv1.Cluster) (rollout, error) {
	// Check if there is a change in the environment section
	envConfig := specs.CreatePodEnvConfig(*cluster, pod.Name)

	// Use the hash to detect if the environment needs a refresh
	// Deprecated: the PodEnvHashAnnotationName is marked deprecated. When it is
	// eliminated, the fallback code below can still be useful
	podEnvHash, hasPodEnvhash := pod.Annotations[utils.PodEnvHashAnnotationName]
	if hasPodEnvhash {
		if podEnvHash != envConfig.Hash {
			return rollout{
				required: true,
				reason:   "environment variable configuration hash changed",
			}, nil
		}

		return rollout{}, nil
	}

	// Fall back to comparing the container environment configuration
	for _, container := range pod.Spec.Containers {
		// we go to the next array element if it isn't the postgres container
		if container.Name != specs.PostgresContainerName {
			continue
		}

		if !envConfig.IsEnvEqual(container) {
			return rollout{
				required: true,
				reason: fmt.Sprintf("environment variable configuration changed, "+
					"oldEnv: %+v, oldEnvFrom: %+v, newEnv: %+v, newEnvFrom: %+v",
					container.Env,
					container.EnvFrom,
					envConfig.EnvVars,
					envConfig.EnvFrom,
				),
			}, nil
		}

		break
	}

	return rollout{}, nil
}

// newInstanceForRunningPod evaluates the instance specification that the given
// running Pod should currently match. It derives the node serial from the Pod,
// then calls specs.NewInstance, which runs the plugins'
// OperationVerbEvaluate lifecycle hook so the returned spec already includes any
// sidecars they inject.
func newInstanceForRunningPod(
	ctx context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) (*corev1.Pod, error) {
	serial, err := utils.GetClusterSerialValue(pod.Annotations)
	if err != nil {
		return nil, fmt.Errorf("while getting the pod serial value: %w", err)
	}

	targetPod, err := specs.NewInstance(ctx, *cluster, serial)
	if err != nil {
		return nil, fmt.Errorf("while creating a new instance pod: %w", err)
	}

	return targetPod, nil
}

func checkPodSpecIsOutdated(
	ctx context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) (rollout, error) {
	podSpecAnnotation, ok := pod.Annotations[utils.PodSpecAnnotationName]
	if !ok {
		return rollout{}, nil
	}

	var storedPodSpec corev1.PodSpec
	err := json.Unmarshal([]byte(podSpecAnnotation), &storedPodSpec)
	if err != nil {
		return rollout{}, fmt.Errorf("while unmarshaling the pod resources annotation: %w", err)
	}

	targetPod, err := newInstanceForRunningPod(ctx, pod, cluster)
	if err != nil {
		return rollout{}, fmt.Errorf("while building the target instance to check podSpec: %w", err)
	}

	// the bootstrap init-container could change image after an operator upgrade.
	// If in-place upgrades of the instance manager are enabled, we don't need rollout.
	opCurrentImageName, err := specs.GetBootstrapControllerImageName(corev1.Pod{Spec: storedPodSpec})
	if err != nil {
		return rollout{}, err
	}
	if opCurrentImageName != configuration.Current.OperatorImageName &&
		!configuration.Current.EnableInstanceManagerInplaceUpdates {
		return rollout{
			required: true,
			reason: fmt.Sprintf("the instance is using an old bootstrap container image: %s -> %s",
				opCurrentImageName, configuration.Current.OperatorImageName),
			needsToChangeOperatorImage: true,
		}, nil
	}

	inPlace := cluster.Spec.ResourcesUpdateStrategy == apiv1.ResourcesUpdateStrategyInPlace
	match, diff := specs.ComparePodSpecs(storedPodSpec, targetPod.Spec)
	if !match {
		podRollout := rollout{
			required: true,
			reason:   "original and target PodSpec differ in " + diff,
		}
		if inPlace {
			var blocker string
			if podRollout.resizedPod, blocker = specs.ResizePod(pod, &storedPodSpec, &targetPod.Spec); blocker != "" {
				podRollout.reason += ", not resizable in place: " + blocker
			}
		}
		return podRollout, nil
	}

	// The node can never satisfy an infeasible resize. A new pod lets the
	// scheduler choose another node. Since Kubernetes 1.36 the API server
	// rejects such a resize instead.
	if inPlace {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodResizePending && condition.Status == corev1.ConditionTrue &&
				condition.Reason == corev1.PodReasonInfeasible {
				return rollout{
					required: true,
					reason:   "the in-place resize is infeasible on the node: " + condition.Message,
				}, nil
			}
		}
	}

	return rollout{}, nil
}

// recreatePrimaryInPlace deletes the primary Pod so the operator recreates it
// with the up-to-date spec, without a switchover. Used when a switchover would
// dead-lock because the primary lacks the WAL-archiver sidecar it needs to
// demote (see updatePrimaryPod and issue #10981).
func (r *ClusterReconciler) recreatePrimaryInPlace(
	ctx context.Context,
	cluster *apiv1.Cluster,
	primaryPod *corev1.Pod,
	reason rolloutReason,
) (bool, error) {
	log.FromContext(ctx).Info(
		"Primary is missing the WAL-archiver sidecar; recreating it in place instead of switching over",
		"reason", reason,
		"primaryPod", primaryPod.Name)
	if err := r.RegisterPhase(ctx, cluster, apiv1.PhaseInplaceDeletePrimaryRestart, reason); err != nil {
		return false, err
	}
	err := r.upgradePod(ctx, cluster, primaryPod, reason)
	return err == nil, err
}

// archiverSidecarMissingOnPrimary reports whether the cluster has an enabled
// WAL-archiver plugin while the given primary Pod is missing one or more of the
// containers that the enabled plugins inject. Such a primary cannot archive WAL,
// so it must be recreated to gain the sidecar rather than demoted via a
// switchover, which would dead-lock on archiving (see issue #10981).
//
// Detection diffs the Pod's containers (regular and native-sidecar init
// containers) against a freshly evaluated instance spec: NewInstance runs the
// plugins' OperationVerbEvaluate lifecycle hook, so its containers already
// include any injected sidecars. The check is a
// deliberate over-approximation. We cannot map a sidecar back to the specific
// plugin that injected it, so when several sidecar-injecting plugins are enabled
// this may recreate the primary even if only a non-archiver sidecar is missing.
// Likewise any container the evaluated spec adds but the running primary lacks
// (for example one introduced by a newer operator version) triggers the same
// in-place restart. Both cases are safe: they trade a switchover for an in-place
// restart, never the other way around.
//
// An error stops the caller rather than degrading to a decision: evaluating the
// instance spec to false would route the primary into the very switchover that
// dead-locks here, so a transient failure must requeue and retry instead.
func archiverSidecarMissingOnPrimary(
	ctx context.Context,
	pod *corev1.Pod,
	cluster *apiv1.Cluster,
) (bool, error) {
	if cluster.GetEnabledWALArchivePluginName() == "" {
		return false, nil
	}

	targetPod, err := newInstanceForRunningPod(ctx, pod, cluster)
	if err != nil {
		return false, err
	}

	// Plugins inject their sidecars either as regular containers or, for native
	// sidecars, as init containers with RestartPolicy=Always. Compare both, so a
	// missing native sidecar is detected too. Run-once init containers (including
	// the bootstrap controller) are skipped: they are not long-running, so they
	// are never the archiver sidecar.
	collectContainerNames := func(target *corev1.Pod) map[string]struct{} {
		names := make(map[string]struct{}, len(target.Spec.Containers))
		for _, container := range target.Spec.Containers {
			names[container.Name] = struct{}{}
		}
		for _, container := range target.Spec.InitContainers {
			if container.RestartPolicy == nil ||
				*container.RestartPolicy != corev1.ContainerRestartPolicyAlways {
				continue
			}
			names[container.Name] = struct{}{}
		}
		return names
	}

	current := collectContainerNames(pod)
	for name := range collectContainerNames(targetPod) {
		if _, found := current[name]; !found {
			return true, nil
		}
	}

	return false, nil
}

// upgradePod deletes a Pod to let the operator recreate it using an
// updated definition
func (r *ClusterReconciler) upgradePod(
	ctx context.Context,
	cluster *apiv1.Cluster,
	pod *corev1.Pod,
	reason rolloutReason,
) error {
	log.FromContext(ctx).Info("Recreating instance pod",
		"pod", pod.Name,
		"to", cluster.Status.Image,
		"reason", reason,
	)

	r.Recorder.Eventf(cluster, "Normal", "UpgradingInstance",
		"Upgrading instance %v", pod.Name)

	// let's wait for this Pod to be recloned or recreated, using the same storage
	if err := r.Delete(ctx, pod); err != nil {
		// ignore if NotFound, otherwise report the error
		if !apierrs.IsNotFound(err) {
			return err
		}
	}

	return nil
}

// upgradeInstanceManager upgrades the instance managers of each Pod running in this cluster
func (r *ClusterReconciler) upgradeInstanceManager(
	ctx context.Context,
	cluster *apiv1.Cluster,
	podList *postgres.PostgresqlStatusList,
) error {
	contextLogger := log.FromContext(ctx)

	// If we have an instance manager which is not reporting its hash code
	// we could have:
	//
	// 1. an instance manager which doesn't support automatic update
	// 2. an instance manager which isn't working
	//
	// In both ways, we are skipping this automatic update and relying
	// on the rollout strategy
	for i := len(podList.Items) - 1; i >= 0; i-- {
		postgresqlStatus := podList.Items[i]
		instanceManagerHash := postgresqlStatus.ExecutableHash

		if instanceManagerHash == "" {
			contextLogger.Debug("Detected a non reporting instance manager, proceeding with rolling update",
				"pod", postgresqlStatus.Pod.Name)
			// We continue in the synchronization loop, leading
			// to a rollout of the new instance manager
			return nil
		}
	}

	// We start upgrading the instance managers we have
	for i := len(podList.Items) - 1; i >= 0; i-- {
		postgresqlStatus := podList.Items[i]
		instanceManagerHash := postgresqlStatus.ExecutableHash
		instanceManagerIsUpgrading := postgresqlStatus.IsInstanceManagerUpgrading

		// Gather the hash of the operator's manager using the current pod architecture.
		// If one of the pods is requesting an architecture that's not present in the
		// operator, that means we've upgraded to an image which doesn't support all
		// the architectures currently being used by this cluster.
		// In this case we force the reconciliation loop to stop, requiring manual
		// intervention.
		targetManager, err := utils.GetAvailableArchitecture(postgresqlStatus.InstanceArch)
		if err != nil {
			contextLogger.Error(err, "encountered an error while upgrading the instance manager")
			if regErr := r.RegisterPhase(
				ctx,
				cluster,
				apiv1.PhaseArchitectureBinaryMissing,
				fmt.Sprintf("encountered an error while upgrading the instance manager: %s", err.Error()),
			); regErr != nil {
				return regErr
			}

			return utils.ErrTerminateLoop
		}
		operatorHash := targetManager.GetHash()

		if instanceManagerIsUpgrading || instanceManagerHash == "" || instanceManagerHash == operatorHash {
			message := fmt.Sprintf("Instance manager will skip upgrade on %s (upgrading: %t) "+
				"(operator hash: %s — instance manager hash: %s)",
				postgresqlStatus.Pod.Name,
				instanceManagerIsUpgrading,
				operatorHash[:6],
				instanceManagerHash[:6])
			contextLogger.Trace(message)
			continue
		}

		// We need to upgrade this Pod
		contextLogger.Info("Upgrading instance manager",
			"pod", postgresqlStatus.Pod.Name,
			"oldHash", instanceManagerHash,
			"newHash", operatorHash)

		if cluster.Status.Phase != apiv1.PhaseOnlineUpgrading {
			err := r.RegisterPhase(ctx, cluster, apiv1.PhaseOnlineUpgrading, "")
			if err != nil {
				return err
			}
		}

		err = r.InstanceClient.UpgradeInstanceManager(ctx, postgresqlStatus.Pod, targetManager)
		if err != nil {
			enrichedError := fmt.Errorf("while upgrading instance manager on %s (hash: %s): %w",
				postgresqlStatus.Pod.Name,
				operatorHash[:6],
				err)

			// A transient rejection while the operator certificate fingerprint
			// propagates is not a real failure: skip the event and let the caller
			// requeue quietly.
			if remote.IsTransientAuthError(err) {
				return enrichedError
			}

			r.Recorder.Event(cluster, "Warning", "InstanceManagerUpgradeFailed",
				fmt.Sprintf("Error %s", enrichedError))
			return enrichedError
		}

		message := fmt.Sprintf("Instance manager has been upgraded on %s "+
			"(oldHash: %s — newHash: %s)",
			postgresqlStatus.Pod.Name,
			instanceManagerHash[:6],
			operatorHash[:6])

		r.Recorder.Event(cluster, "Normal", "InstanceManagerUpgraded", message)
		contextLogger.Info(message)
	}

	return nil
}
