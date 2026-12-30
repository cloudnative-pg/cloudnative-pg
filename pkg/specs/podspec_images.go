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

package specs

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// ReplaceSidecarImages returns the pod with the image of the native sidecars
// (init containers with `restartPolicy: Always`) that changed between the
// stored and the target pod spec applied, and recorded in its pod spec
// annotation, together with the pod spec recorded in that annotation. The
// kubelet restarts only the containers whose image changed.
//
// Only native sidecars qualify. A regular container, such as PostgreSQL, is
// left alone, and so is a run-once init container, which has already
// terminated and would not run again with the new image. A container must
// be a native sidecar in both specs, otherwise a change of its restart policy
// would be hidden by this replacement.
//
// The function does not tell whether the images are the only change: it
// returns nil, nil when no sidecar image has to be replaced, and otherwise
// the caller has to check that the recorded pod spec, possibly after
// ResizePod, matches the target one, as a pod spec that differs in anything
// else needs a new pod.
func ReplaceSidecarImages(pod *corev1.Pod, stored, target *corev1.PodSpec) (*corev1.Pod, *corev1.PodSpec) {
	replaced, recorded := pod.DeepCopy(), stored.DeepCopy()
	changed := false

	for i := range recorded.InitContainers {
		recordedContainer := &recorded.InitContainers[i]
		if !isNativeSidecar(recordedContainer) {
			continue
		}

		wanted := findContainer(target.InitContainers, recordedContainer.Name)
		if wanted == nil || !isNativeSidecar(wanted) || wanted.Image == recordedContainer.Image {
			continue
		}

		live := findContainer(replaced.Spec.InitContainers, recordedContainer.Name)
		if live == nil || !isNativeSidecar(live) {
			// The pod is not what the annotation says, which only a new pod can fix
			return nil, nil
		}

		recordedContainer.Image = wanted.Image
		live.Image = wanted.Image
		changed = true
	}

	if !changed {
		return nil, nil
	}

	// A pod spec always marshals
	podSpecMarshaled, _ := json.Marshal(recorded)
	if replaced.Annotations == nil {
		replaced.Annotations = make(map[string]string)
	}
	replaced.Annotations[utils.PodSpecAnnotationName] = string(podSpecMarshaled)

	return replaced, recorded
}

// isNativeSidecar tells whether an init container is a native sidecar, which
// keeps running for the whole life of the pod
func isNativeSidecar(container *corev1.Container) bool {
	return container.RestartPolicy != nil && *container.RestartPolicy == corev1.ContainerRestartPolicyAlways
}
