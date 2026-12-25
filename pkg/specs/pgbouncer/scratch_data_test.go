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

package pgbouncer

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Pooler scratch data", func() {
	var (
		pooler  *apiv1.Pooler
		cluster *apiv1.Cluster
	)

	BeforeEach(func() {
		pooler = &apiv1.Pooler{
			ObjectMeta: metav1.ObjectMeta{Name: "pooler", Namespace: "default"},
			Spec: apiv1.PoolerSpec{
				Cluster: apiv1.LocalObjectReference{Name: "cluster"},
			},
		}
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
		}
	})

	DescribeTable("generates one required scratch volume", func(source *corev1.VolumeSource, expected corev1.EmptyDirVolumeSource) {
		if source != nil {
			pooler.Spec.Template = &apiv1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Volumes: []corev1.Volume{{Name: "scratch-data", VolumeSource: *source}},
				},
			}
		}

		deployment, err := Deployment(pooler, cluster)
		Expect(err).NotTo(HaveOccurred())
		var scratchVolumes []corev1.Volume
		for _, volume := range deployment.Spec.Template.Spec.Volumes {
			if volume.Name == "scratch-data" {
				scratchVolumes = append(scratchVolumes, volume)
			}
		}
		Expect(scratchVolumes).To(HaveLen(1))
		Expect(scratchVolumes[0].VolumeSource).To(Equal(corev1.VolumeSource{EmptyDir: &expected}))
		Expect(deployment.Spec.Template.Spec.Containers[0].VolumeMounts).To(ContainElement(corev1.VolumeMount{
			Name: "scratch-data", MountPath: postgres.ScratchDataDirectory,
		}))
		Expect(deployment.Spec.Template.Spec.InitContainers[0].VolumeMounts).To(ContainElement(corev1.VolumeMount{
			Name: "scratch-data", MountPath: postgres.ScratchDataDirectory,
		}))
	},
		Entry("without a pod template", nil, corev1.EmptyDirVolumeSource{}),
		Entry("with the default emptyDir", &corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			corev1.EmptyDirVolumeSource{}),
		Entry("with bounded disk scratch", &corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			SizeLimit: resource.NewQuantity(128*1024*1024, resource.BinarySI),
		}}, corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(128*1024*1024, resource.BinarySI)}),
		Entry("with bounded memory scratch", &corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(128*1024*1024, resource.BinarySI),
		}}, corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(128*1024*1024, resource.BinarySI),
		}),
		Entry("with an unsupported persistent source", &corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "other"},
		}, corev1.EmptyDirVolumeSource{}),
	)

	It("preserves other template volumes", func() {
		volume := corev1.Volume{
			Name: "extra",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: "extra"},
			},
		}
		pooler.Spec.Template = &apiv1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: []corev1.Volume{volume}}}
		deployment, err := Deployment(pooler, cluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(deployment.Spec.Template.Spec.Volumes).To(ContainElement(volume))
	})

	It("changes the generated deployment when the scratch limit changes", func() {
		pooler.Spec.Template = &apiv1.PodTemplateSpec{
			Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
				Name: "scratch-data",
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: resource.NewQuantity(128*1024*1024, resource.BinarySI),
				}},
			}}},
		}
		first, err := Deployment(pooler, cluster)
		Expect(err).NotTo(HaveOccurred())
		updatedPooler := pooler.DeepCopy()
		updatedPooler.Spec.Template.Spec.Volumes[0].EmptyDir.SizeLimit = resource.NewQuantity(256*1024*1024, resource.BinarySI)
		second, err := Deployment(updatedPooler, cluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.Spec.Template).NotTo(Equal(first.Spec.Template))
		Expect(second.Annotations).NotTo(Equal(first.Annotations))
	})
})
