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
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"
	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// pluginImagesSettleTime is the time that a plugin sidecar has to be running,
// after the kubelet restarted it with the new image, before the operator goes on
// with the next pod.
//
// The first status that the kubelet writes after the restart has the new
// container ID, and still says that the container is ready and started, which
// is what the old container was. The honest values come a few writes later. As
// that first write wakes the operator up, going by the status alone would let
// it start on the next pod while this one is not done, and with a startup probe
// of the sidecar, down all the instances together. This plays the role of
// `minReadySeconds`. The time of start has a precision of a second.
const pluginImagesSettleTime = 5 * time.Second

// replacePluginImagesInPlace brings a running pod to the given version, with
// the images of its plugin sidecars replaced, if any, and reports whether it
// did. The kubelet restarts only the containers whose image changed. When the
// API server rejects the change, the pod is left untouched for the caller to
// recreate it.
func (r *ClusterReconciler) replacePluginImagesInPlace(
	ctx context.Context,
	cluster *apiv1.Cluster,
	pod *corev1.Pod,
	replacedPod *corev1.Pod,
) (_ bool, err error) {
	if replacedPod == nil {
		return false, nil
	}

	contextLogger := log.FromContext(ctx)

	// A conflict on the pod means it changed after our read. That change
	// starts a new reconciliation, which decides on the fresh pod. Other
	// conflicts, like one on a resource quota, come with no such event.
	defer func() {
		var status apierrs.APIStatus
		if apierrs.IsConflict(err) && errors.As(err, &status) &&
			status.Status().Details != nil && status.Status().Details.Kind == "pods" {
			contextLogger.Debug("Conflict while replacing the plugin images in place",
				"pod", pod.Name, "error", err.Error())
			err = ErrNextLoop
		}
	}()

	// The images and the annotation recording them go in a single patch, so
	// the pod never claims images it does not have. The lock makes a stale
	// read fail with a conflict.
	patched := pod.DeepCopy()
	patched.Spec = replacedPod.Spec
	patched.Annotations[utils.PodSpecAnnotationName] = replacedPod.Annotations[utils.PodSpecAnnotationName]
	// Record the containers the kubelet has to restart: that is how the next
	// reconciliations tell that it did, see isInstanceSettled.
	if restart := containersToRestart(pod, replacedPod); len(restart) > 0 {
		// A map of strings always marshals
		marshaled, _ := json.Marshal(restart)
		patched.Annotations[utils.PluginImagesRestartAnnotationName] = string(marshaled)
	}

	err = r.Patch(ctx, patched, client.StrategicMergeFrom(pod, client.MergeFromWithOptimisticLock{}))
	if apierrs.IsInvalid(err) || apierrs.IsBadRequest(err) || apierrs.IsForbidden(err) {
		r.pluginImagesRejections.Store(pod.UID, struct{}{})
		contextLogger.Info("In-place replacement of the plugin images rejected, falling back to a rolling update",
			"podName", pod.Name, "error", err.Error())
		r.Recorder.Eventf(cluster, "Warning", "InPlacePluginImagesFailed",
			"In-place replacement of the plugin images of pod %s rejected, falling back to a rolling update: %v",
			pod.Name, err)
		return false, nil
	}
	if err != nil {
		return false, err
	}

	contextLogger.Info("Replaced the plugin images of the instance pod in place", "podName", pod.Name)
	r.Recorder.Eventf(cluster, "Normal", "InPlacePluginImages",
		"Replaced the plugin images of instance pod %s in place", pod.Name)
	*pod = *patched

	return true, nil
}

// isHandledInPlace tells whether the rollout of a pod is left to
// reconcilePluginImages, which replaces the images of the plugin sidecars in
// place. It is not, once the API server has rejected that for the pod.
func (r *ClusterReconciler) isHandledInPlace(podRollout rollout, pod *corev1.Pod) bool {
	return podRollout.replacedImagesPod != nil && !r.isPluginImagesReplacementRejected(pod)
}

// isPluginImagesReplacementRejected tells whether the API server rejected the
// replacement of the plugin images in place for the pod
func (r *ClusterReconciler) isPluginImagesReplacementRejected(pod *corev1.Pod) bool {
	_, rejected := r.pluginImagesRejections.Load(pod.UID)
	return rejected
}

// reconcilePluginImages replaces the images of the plugin sidecars on the
// instances that need it, one pod at a time. It does nothing unless the
// cluster asks for in-place updates of plugins. It returns ErrNextLoop when
// the reconciliation has to stop here: after it replaced the images of a pod,
// and, with the time to look again, while a restarted sidecar is settling.
//
// This runs before the reconciliation waits for all the instances to be
// ready, because a pod with a broken sidecar is not ready, and it must be
// possible to fix it. An instance is settled when it is ready and the kubelet
// has restarted the sidecars whose image was replaced, see isInstanceSettled.
// The rules are:
//
//   - an instance that is not settled is always replaced first, as the
//     replacement can only help it;
//   - a settled instance is replaced only when all the instances are settled,
//     so that the operator never starts on a healthy pod while another one is
//     degraded or still restarting, and a bad image stops at the first pod;
//   - among the settled instances, the replicas go first, the most lagged one
//     first, and the primary is the last.
//
// The primary is the most delicate. A sidecar contributes to the readiness of
// the pod only if the plugin gave it a readiness or a startup probe. If it did,
// the pod is not ready until the probes pass after the restart, and a primary
// that is not ready is out of the read-write Service, so it does not take
// writes in the meantime: the probes of the plugin decide for how long. If it
// did not, the pod stays ready. No switchover is involved.
func (r *ClusterReconciler) reconcilePluginImages(
	ctx context.Context,
	cluster *apiv1.Cluster,
	instancesStatus *postgres.PostgresqlStatusList,
) (ctrl.Result, error) {
	if cluster.Spec.PluginsUpdateStrategy != apiv1.PluginsUpdateStrategyInPlace {
		return ctrl.Result{}, nil
	}

	// The reconciliation that follows a replacement sees the sidecar restart
	replace := func(pod, replacedPod *corev1.Pod) (ctrl.Result, error) {
		replaced, err := r.replacePluginImagesInPlace(ctx, cluster, pod, replacedPod)
		if replaced {
			err = ErrNextLoop
		}
		return ctrl.Result{}, err
	}

	now := time.Now()
	allSettled := len(instancesStatus.Items) == cluster.Status.Instances
	var unsettled []string
	for i := range instancesStatus.Items {
		status := &instancesStatus.Items[i]
		if !isInstanceSettled(status, now) {
			allSettled = false
			if status.Pod != nil {
				unsettled = append(unsettled, status.Pod.Name)
			}
		}
	}

	// The list is ordered by lag, so the instances that need it are visited
	// from the most lagged one
	type candidate struct {
		pod         *corev1.Pod
		replacedPod *corev1.Pod
	}
	var nextReplica, primary *candidate
	var needing []string
	for i := len(instancesStatus.Items) - 1; i >= 0; i-- {
		status := &instancesStatus.Items[i]
		pod := status.Pod
		if pod == nil || pod.DeletionTimestamp != nil || r.isPluginImagesReplacementRejected(pod) {
			continue
		}

		replacedPod := isPodNeedingRollout(ctx, pod, cluster).replacedImagesPod
		if replacedPod == nil {
			continue
		}

		needing = append(needing, pod.Name)

		if !isInstanceSettled(status, now) {
			return replace(pod, replacedPod)
		}

		switch {
		case pod.Name == cluster.Status.CurrentPrimary:
			primary = &candidate{pod: pod, replacedPod: replacedPod}
		case nextReplica == nil:
			nextReplica = &candidate{pod: pod, replacedPod: replacedPod}
		}
	}

	if nextReplica == nil {
		nextReplica = primary
	}
	if nextReplica == nil {
		return ctrl.Result{}, nil
	}

	if !allSettled {
		// A change of an instance wakes the operator up, but time that passes
		// does not
		wait := settleWait(instancesStatus, now)
		log.FromContext(ctx).Debug("Not replacing the plugin images yet, waiting for the instances to settle",
			"needingReplacement", needing, "notSettled", unsettled, "recheckAfter", wait)
		if wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, ErrNextLoop
		}
		return ctrl.Result{}, nil
	}

	return replace(nextReplica.pod, nextReplica.replacedPod)
}

// isInstanceSettled tells whether an instance is ready, and the kubelet has
// restarted the plugin sidecars whose image was replaced in place, and they
// are done starting. Being ready is not enough: after the replacement the pod
// stays ready until the kubelet notices the new image and restarts the
// sidecar, then it looks ready for a moment, and if the sidecar has no
// readiness or startup probe, the pod stays ready after the restart too. The
// readiness of a pod does not tell whether the kubelet did anything.
func isInstanceSettled(status *postgres.PostgresqlStatus, now time.Time) bool {
	return status.IsPodReady && !isPluginImagesRestartPending(status.Pod, now)
}

// settleWait returns the time to wait for the instances to be settled, when
// that is only a matter of time, and zero otherwise
func settleWait(instancesStatus *postgres.PostgresqlStatusList, now time.Time) time.Duration {
	var wait time.Duration
	for i := range instancesStatus.Items {
		status := &instancesStatus.Items[i]
		if status.IsPodReady {
			wait = max(wait, remainingSettleTime(status.Pod, now))
		}
	}

	return wait
}

// containersToRestart returns the ID that the sidecars whose image changes
// between the pod and its replacement have now. The kubelet restarts these
// containers, which then get a new ID. A sidecar that never started has none
// to wait for.
func containersToRestart(pod, replacedPod *corev1.Pod) map[string]string {
	restart := make(map[string]string)
	for i := range replacedPod.Spec.InitContainers {
		wanted := &replacedPod.Spec.InitContainers[i]
		var current *corev1.Container
		for j := range pod.Spec.InitContainers {
			if pod.Spec.InitContainers[j].Name == wanted.Name {
				current = &pod.Spec.InitContainers[j]
			}
		}
		if current == nil || current.Image == wanted.Image {
			continue
		}

		for _, status := range pod.Status.InitContainerStatuses {
			if status.Name == wanted.Name && status.ContainerID != "" {
				restart[wanted.Name] = status.ContainerID
			}
		}
	}

	return restart
}

// isPluginImagesRestartPending tells whether the pod has plugin sidecars whose
// image was replaced in place, and that the kubelet has not restarted yet, or
// that are not done starting. The restarted containers are the ones that do not
// have the container ID that replacePluginImagesInPlace recorded.
func isPluginImagesRestartPending(pod *corev1.Pod, now time.Time) bool {
	restarted, found := replacedSidecarStatuses(pod)
	if !found {
		return false
	}

	for _, status := range restarted {
		if !status.restarted || !status.status.Ready || status.status.State.Running == nil {
			return true
		}
	}

	return remainingSettleTime(pod, now) > 0
}

// remainingSettleTime returns the time that the plugin sidecars of the pod,
// restarted after their image was replaced in place, still have to run before
// they are settled. It is zero when they are not restarted yet, as it is then
// a matter of the kubelet, and when they are not running.
func remainingSettleTime(pod *corev1.Pod, now time.Time) time.Duration {
	restarted, found := replacedSidecarStatuses(pod)
	if !found {
		return 0
	}

	var remaining time.Duration
	for _, status := range restarted {
		if !status.restarted || !status.status.Ready || status.status.State.Running == nil {
			continue
		}

		running := now.Sub(status.status.State.Running.StartedAt.Time)
		remaining = max(remaining, pluginImagesSettleTime-running)
	}

	return max(remaining, 0)
}

// replacedSidecar is the status of a plugin sidecar whose image was replaced in
// place, and whether the kubelet restarted it
type replacedSidecar struct {
	status    corev1.ContainerStatus
	restarted bool
}

// replacedSidecarStatuses returns the status of the sidecars that the pod
// records as replaced in place, and whether it records any
func replacedSidecarStatuses(pod *corev1.Pod) ([]replacedSidecar, bool) {
	if pod == nil {
		return nil, false
	}

	recorded, ok := pod.Annotations[utils.PluginImagesRestartAnnotationName]
	if !ok {
		return nil, false
	}

	var ids map[string]string
	if err := json.Unmarshal([]byte(recorded), &ids); err != nil {
		// Nothing can be waited for
		return nil, false
	}

	var sidecars []replacedSidecar
	for _, status := range pod.Status.InitContainerStatuses {
		if id, found := ids[status.Name]; found {
			sidecars = append(sidecars, replacedSidecar{status: status, restarted: status.ContainerID != id})
		}
	}

	return sidecars, len(sidecars) > 0
}
