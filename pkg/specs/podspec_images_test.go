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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ReplaceSidecarImages", func() {
	always := corev1.ContainerRestartPolicyAlways

	// makeSpec builds a pod spec with PostgreSQL, the bootstrap init container
	// and the given sidecar
	makeSpec := func(sidecar corev1.Container) *corev1.PodSpec {
		return &corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: PostgresContainerName, Image: "postgres:17"},
			},
			InitContainers: []corev1.Container{
				{Name: BootstrapControllerContainerName, Image: "operator:1"},
				sidecar,
			},
		}
	}
	withPostgresImage := func(spec *corev1.PodSpec, image string) *corev1.PodSpec {
		spec.Containers[0].Image = image
		return spec
	}
	withBootstrapImage := func(spec *corev1.PodSpec, image string) *corev1.PodSpec {
		spec.InitContainers[0].Image = image
		return spec
	}
	nativeSidecar := func(image string) corev1.Container {
		return corev1.Container{Name: "plugin", Image: image, RestartPolicy: &always}
	}
	makePod := func(spec *corev1.PodSpec) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"other": "annotation"}},
			Spec:       *spec.DeepCopy(),
		}
	}

	It("replaces the image of a native sidecar, on the pod and in the annotation", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		target := makeSpec(nativeSidecar("plugin:2"))
		pod := makePod(stored)

		replaced, recorded := ReplaceSidecarImages(pod, stored, target)
		Expect(replaced).ToNot(BeNil())

		Expect(replaced.Spec.InitContainers[1].Image).To(Equal("plugin:2"))
		Expect(recorded.InitContainers[1].Image).To(Equal("plugin:2"))

		fromAnnotation := &corev1.PodSpec{}
		Expect(json.Unmarshal([]byte(replaced.Annotations[utils.PodSpecAnnotationName]), fromAnnotation)).To(Succeed())
		Expect(fromAnnotation).To(BeComparableTo(recorded))
		Expect(replaced.Annotations).To(HaveKeyWithValue("other", "annotation"))

		// once replaced, nothing else is left to differ
		match, diff := ComparePodSpecs(*recorded, *target)
		Expect(diff).To(BeEmpty())
		Expect(match).To(BeTrue())
	})

	It("does not modify the given pod and specs", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		target := makeSpec(nativeSidecar("plugin:2"))
		pod := makePod(stored)

		replaced, _ := ReplaceSidecarImages(pod, stored, target)
		Expect(replaced).ToNot(BeNil())

		Expect(pod.Spec.InitContainers[1].Image).To(Equal("plugin:1"))
		Expect(pod.Annotations).ToNot(HaveKey(utils.PodSpecAnnotationName))
		Expect(stored.InitContainers[1].Image).To(Equal("plugin:1"))
	})

	It("creates the annotations of a pod that has none", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		target := makeSpec(nativeSidecar("plugin:2"))
		pod := &corev1.Pod{Spec: *stored.DeepCopy()}

		replaced, _ := ReplaceSidecarImages(pod, stored, target)
		Expect(replaced).ToNot(BeNil())
		Expect(replaced.Annotations).To(HaveKey(utils.PodSpecAnnotationName))
	})

	It("replaces only the sidecars whose image changed", func() {
		second := func(image string) corev1.Container {
			return corev1.Container{Name: "second", Image: image, RestartPolicy: &always}
		}
		stored := makeSpec(nativeSidecar("plugin:1"))
		stored.InitContainers = append(stored.InitContainers, second("second:1"))
		target := makeSpec(nativeSidecar("plugin:1"))
		target.InitContainers = append(target.InitContainers, second("second:2"))

		replaced, recorded := ReplaceSidecarImages(makePod(stored), stored, target)
		Expect(replaced).ToNot(BeNil())
		Expect(recorded.InitContainers[1].Image).To(Equal("plugin:1"))
		Expect(recorded.InitContainers[2].Image).To(Equal("second:2"))
		Expect(replaced.Spec.InitContainers[1].Image).To(Equal("plugin:1"))
		Expect(replaced.Spec.InitContainers[2].Image).To(Equal("second:2"))
	})

	It("keeps the other fields of the recorded sidecar, leaving them to the caller to check", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		target := makeSpec(nativeSidecar("plugin:2"))
		target.InitContainers[1].Env = []corev1.EnvVar{{Name: "CHANGED", Value: "true"}}

		replaced, recorded := ReplaceSidecarImages(makePod(stored), stored, target)
		Expect(replaced).ToNot(BeNil())
		Expect(recorded.InitContainers[1].Env).To(BeEmpty())

		match, _ := ComparePodSpecs(*recorded, *target)
		Expect(match).To(BeFalse())
	})

	DescribeTable("leaves the pod alone",
		func(stored, target *corev1.PodSpec) {
			replaced, recorded := ReplaceSidecarImages(makePod(stored), stored, target)
			Expect(replaced).To(BeNil())
			Expect(recorded).To(BeNil())
		},
		Entry("when no image changed",
			makeSpec(nativeSidecar("plugin:1")),
			makeSpec(nativeSidecar("plugin:1"))),
		Entry("when only the PostgreSQL image changed",
			makeSpec(nativeSidecar("plugin:1")),
			withPostgresImage(makeSpec(nativeSidecar("plugin:1")), "postgres:18")),
		Entry("when only the image of a run-once init container changed",
			makeSpec(nativeSidecar("plugin:1")),
			withBootstrapImage(makeSpec(nativeSidecar("plugin:1")), "operator:2")),
		Entry("when the sidecar is a regular container",
			&corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: PostgresContainerName, Image: "postgres:17"},
					{Name: "plugin", Image: "plugin:1"},
				},
			},
			&corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: PostgresContainerName, Image: "postgres:17"},
					{Name: "plugin", Image: "plugin:2"},
				},
			}),
		Entry("when the sidecar is a run-once init container",
			makeSpec(corev1.Container{Name: "plugin", Image: "plugin:1"}),
			makeSpec(corev1.Container{Name: "plugin", Image: "plugin:2"})),
		Entry("when the sidecar is no longer native in the target",
			makeSpec(nativeSidecar("plugin:1")),
			makeSpec(corev1.Container{Name: "plugin", Image: "plugin:2"})),
		Entry("when the sidecar was not native in the stored spec",
			makeSpec(corev1.Container{Name: "plugin", Image: "plugin:1"}),
			makeSpec(nativeSidecar("plugin:2"))),
		Entry("when the sidecar was removed",
			makeSpec(nativeSidecar("plugin:1")),
			&corev1.PodSpec{
				Containers:     []corev1.Container{{Name: PostgresContainerName, Image: "postgres:17"}},
				InitContainers: []corev1.Container{{Name: BootstrapControllerContainerName, Image: "operator:1"}},
			}),
	)

	It("leaves the pod alone when it does not have the recorded sidecar", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		target := makeSpec(nativeSidecar("plugin:2"))
		pod := makePod(stored)
		pod.Spec.InitContainers = pod.Spec.InitContainers[:1]

		replaced, recorded := ReplaceSidecarImages(pod, stored, target)
		Expect(replaced).To(BeNil())
		Expect(recorded).To(BeNil())
	})

	It("works together with ResizePod when the resources change too", func() {
		stored := makeSpec(nativeSidecar("plugin:1"))
		stored.InitContainers[1].Resources = makeResources("100m", "128Mi", "100m", "128Mi")
		target := makeSpec(nativeSidecar("plugin:2"))
		target.InitContainers[1].Resources = makeResources("200m", "128Mi", "200m", "128Mi")

		replaced, recorded := ReplaceSidecarImages(makePod(stored), stored, target)
		Expect(replaced).ToNot(BeNil())

		// ResizePod checks that nothing else differs
		resized, reason := ResizePod(replaced, recorded, target)
		Expect(reason).To(BeEmpty())
		Expect(resized).ToNot(BeNil())
		Expect(resized.Spec.InitContainers[1].Image).To(Equal("plugin:2"))
		Expect(resized.Spec.InitContainers[1].Resources).To(BeComparableTo(target.InitContainers[1].Resources))
	})
})
