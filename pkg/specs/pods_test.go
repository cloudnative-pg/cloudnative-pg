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
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/testutils/pgversions"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func pointerToBool(b bool) *bool {
	return &b
}

var (
	testAffinityTerm = corev1.PodAffinityTerm{
		LabelSelector: &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{
				{
					Key:      "test",
					Operator: metav1.LabelSelectorOpExists,
				},
			},
		},
	}
	testWeightedAffinityTerm = corev1.WeightedPodAffinityTerm{
		Weight:          100,
		PodAffinityTerm: testAffinityTerm,
	}
	testNodeSelectorTerm = corev1.NodeSelectorTerm{
		MatchExpressions: []corev1.NodeSelectorRequirement{
			{
				Key:      "test",
				Operator: corev1.NodeSelectorOpExists,
			},
		},
	}
)

var _ = Describe("GetPodSecurityContext", func() {
	It("returns defaults when Spec.PodSecurityContext is nil", func() {
		cluster := apiv1.Cluster{}
		sc := GetPodSecurityContext(&cluster)

		Expect(sc).ToNot(BeNil())
		Expect(sc.SeccompProfile).ToNot(BeNil())
		Expect(sc.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
		Expect(sc.RunAsUser).ToNot(BeNil())
		Expect(*sc.RunAsUser).To(Equal(int64(apiv1.DefaultPostgresUID)))
		Expect(sc.RunAsGroup).ToNot(BeNil())
		Expect(*sc.RunAsGroup).To(Equal(int64(apiv1.DefaultPostgresGID)))
		Expect(sc.FSGroup).ToNot(BeNil())
		Expect(*sc.FSGroup).To(Equal(int64(apiv1.DefaultPostgresGID)))
		Expect(sc.RunAsNonRoot).ToNot(BeNil())
		Expect(*sc.RunAsNonRoot).To(BeTrue())
	})

	It("merges only selected fields when user provides a partial PodSecurityContext", func() {
		cluster := apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSecurityContext: &corev1.PodSecurityContext{
					RunAsUser: ptr.To(int64(1000)),
				},
			},
		}

		sc := GetPodSecurityContext(&cluster)
		// Provided RunAsUser is preserved
		Expect(sc.RunAsUser).ToNot(BeNil())
		Expect(*sc.RunAsUser).To(Equal(int64(1000)))
		// RunAsGroup is merged from defaults
		Expect(sc.RunAsGroup).ToNot(BeNil())
		Expect(*sc.RunAsGroup).To(Equal(int64(apiv1.DefaultPostgresGID)))
		// SeccompProfile is filled from defaults
		Expect(sc.SeccompProfile).ToNot(BeNil())
		Expect(sc.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
		// Fields not merged remain as provided (nil)
		Expect(sc.FSGroup).To(BeNil())
		Expect(sc.RunAsNonRoot).To(BeNil())
	})

	It("honors Cluster.Spec.SeccompProfile when PodSecurityContext.SeccompProfile is nil", func() {
		profilePath := "/path/to/profile"
		localhostProfile := &corev1.SeccompProfile{
			Type:             corev1.SeccompProfileTypeLocalhost,
			LocalhostProfile: &profilePath,
		}
		cluster := apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				SeccompProfile:     localhostProfile,
				PodSecurityContext: &corev1.PodSecurityContext{},
			},
		}

		sc := GetPodSecurityContext(&cluster)
		Expect(sc.SeccompProfile).ToNot(BeNil())
		Expect(sc.SeccompProfile).To(BeEquivalentTo(localhostProfile))
		Expect(sc.SeccompProfile.LocalhostProfile).To(BeEquivalentTo(&profilePath))
		// Non-merged fields remain nil
		Expect(sc.FSGroup).To(BeNil())
		Expect(sc.RunAsNonRoot).To(BeNil())
		// Merged UID/GID come from defaults
		Expect(sc.RunAsUser).ToNot(BeNil())
		Expect(*sc.RunAsUser).To(Equal(int64(apiv1.DefaultPostgresUID)))
		Expect(sc.RunAsGroup).ToNot(BeNil())
		Expect(*sc.RunAsGroup).To(Equal(int64(apiv1.DefaultPostgresGID)))
	})

	It("preserves FSGroup and RunAsNonRoot when user sets them", func() {
		gid := int64(999)
		cluster := apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSecurityContext: &corev1.PodSecurityContext{
					FSGroup:      &gid,
					RunAsNonRoot: ptr.To(true),
				},
			},
		}

		sc := GetPodSecurityContext(&cluster)
		Expect(sc.FSGroup).ToNot(BeNil())
		Expect(*sc.FSGroup).To(Equal(int64(999)))
		Expect(sc.RunAsNonRoot).ToNot(BeNil())
		Expect(*sc.RunAsNonRoot).To(BeTrue())
		// Other fields are merged
		Expect(sc.RunAsUser).ToNot(BeNil())
		Expect(*sc.RunAsUser).To(Equal(int64(apiv1.DefaultPostgresUID)))
		Expect(sc.RunAsGroup).ToNot(BeNil())
		Expect(*sc.RunAsGroup).To(Equal(int64(apiv1.DefaultPostgresGID)))
		Expect(sc.SeccompProfile).ToNot(BeNil())
	})
})

var _ = Describe("Create affinity section", func() {
	clusterName := "cluster-test"

	It("enable preferred pod affinity everything default", func() {
		config := apiv1.AffinityConfiguration{
			PodAntiAffinityType: "preferred",
		}
		affinity := CreateAffinitySection(clusterName, config)
		Expect(affinity).NotTo(BeNil())
		Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).NotTo(BeNil())
	})

	It("can not set pod affinity if pod anti-affinity is disabled", func() {
		config := apiv1.AffinityConfiguration{
			EnablePodAntiAffinity: pointerToBool(false),
		}
		affinity := CreateAffinitySection(clusterName, config)
		Expect(affinity).To(BeNil())
	})

	It("can set pod anti affinity with 'preferred' pod anti-affinity type", func() {
		config := apiv1.AffinityConfiguration{
			EnablePodAntiAffinity: pointerToBool(true),
			PodAntiAffinityType:   "preferred",
		}
		affinity := CreateAffinitySection(clusterName, config)
		Expect(affinity.PodAntiAffinity).NotTo(BeNil())
		Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).NotTo(BeNil())
	})

	It("can set pod anti-affinity with 'required' pod anti-affinity type", func() {
		config := apiv1.AffinityConfiguration{
			EnablePodAntiAffinity: pointerToBool(true),
			PodAntiAffinityType:   "required",
		}
		affinity := CreateAffinitySection(clusterName, config)
		Expect(affinity.PodAntiAffinity).NotTo(BeNil())
		Expect(affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).NotTo(BeNil())
		Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).To(BeNil())
	})
	It("does not set pod anti-affinity if provided an invalid type", func() {
		config := apiv1.AffinityConfiguration{
			EnablePodAntiAffinity: pointerToBool(true),
			PodAntiAffinityType:   "not-a-type",
		}
		affinity := CreateAffinitySection(clusterName, config)
		Expect(affinity).To(BeNil())
		config.EnablePodAntiAffinity = pointerToBool(false)
		affinity = CreateAffinitySection(clusterName, config)
		Expect(affinity).To(BeNil())
	})

	When("given additional affinity terms", func() {
		When("generated pod anti-affinity is enabled", func() {
			It("sets both pod affinity and anti-affinity correctly if passed and set to required", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(true),
					PodAntiAffinityType:   "required",
					AdditionalPodAffinity: &corev1.PodAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
					AdditionalPodAntiAffinity: &corev1.PodAntiAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAffinity).NotTo(BeNil())
				Expect(affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
				Expect(affinity.PodAntiAffinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(ContainElement(testAffinityTerm))
				Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
			})
			It("sets pod both affinity and anti-affinity correctly if passed and set to preferred", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(true),
					PodAntiAffinityType:   "preferred",
					AdditionalPodAffinity: &corev1.PodAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
					AdditionalPodAntiAffinity: &corev1.PodAntiAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAffinity).NotTo(BeNil())
				Expect(affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
				Expect(affinity.PodAntiAffinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(ContainElement(testWeightedAffinityTerm))
			})
		})
		When("generated pod anti-affinity is disabled", func() {
			It("sets pod required anti-affinity correctly if passed", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(false),
					AdditionalPodAntiAffinity: &corev1.PodAntiAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{testAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAffinity).To(BeNil())
			})
			It("sets pod preferred anti-affinity correctly if passed", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(false),
					AdditionalPodAntiAffinity: &corev1.PodAntiAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
				Expect(affinity.PodAffinity).To(BeNil())
			})
			It("sets pod preferred affinity correctly if passed", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(false),
					AdditionalPodAffinity: &corev1.PodAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAffinity).NotTo(BeNil())
				Expect(affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
				Expect(affinity.PodAntiAffinity).To(BeNil())
			})
			It("sets pod required affinity correctly if passed", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(false),
					AdditionalPodAffinity: &corev1.PodAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{testAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAffinity).NotTo(BeNil())
				Expect(affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAntiAffinity).To(BeNil())
			})
			It("sets pod both affinity and anti-affinity correctly if passed", func() {
				config := apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: pointerToBool(false),
					AdditionalPodAffinity: &corev1.PodAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
					AdditionalPodAntiAffinity: &corev1.PodAntiAffinity{
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm},
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{testAffinityTerm},
					},
				}
				affinity := CreateAffinitySection(clusterName, config)
				Expect(affinity).NotTo(BeNil())
				Expect(affinity.PodAffinity).NotTo(BeNil())
				Expect(affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
				Expect(affinity.PodAntiAffinity).NotTo(BeNil())
				Expect(affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.PodAffinityTerm{testAffinityTerm}))
				Expect(affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution).
					To(BeEquivalentTo([]corev1.WeightedPodAffinityTerm{testWeightedAffinityTerm}))
			})
		})
	})

	When("given node affinity config", func() {
		It("sets node affinity", func() {
			config := apiv1.AffinityConfiguration{
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{testNodeSelectorTerm},
					},
				},
			}
			affinity := CreateAffinitySection(clusterName, config)
			Expect(affinity).NotTo(BeNil())
			Expect(affinity.NodeAffinity).NotTo(BeNil())
			Expect(affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution).NotTo(BeNil())
			Expect(affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms).
				To(BeEquivalentTo([]corev1.NodeSelectorTerm{testNodeSelectorTerm}))
		})
	})
})

var _ = Describe("EnvConfig", func() {
	Context("IsEnvEqual function", func() {
		It("returns true if the Env are equal", func() {
			cluster := apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test-ns",
				},
				Spec: apiv1.ClusterSpec{
					Env: []corev1.EnvVar{
						{
							Name:  "TEST_ENV",
							Value: "EXPECTED",
						},
					},
				},
			}
			envConfig := CreatePodEnvConfig(cluster, "test-1")

			container := corev1.Container{
				Env: []corev1.EnvVar{
					{
						Name:  "PGDATA",
						Value: PgDataPath,
					},
					{
						Name:  "POD_NAME",
						Value: "test-1",
					},
					{
						Name:  "NAMESPACE",
						Value: cluster.Namespace,
					},
					{
						Name:  "CLUSTER_NAME",
						Value: cluster.Name,
					},
					{
						Name:  "PSQL_HISTORY",
						Value: postgres.TemporaryDirectory + "/.psql_history",
					},
					{
						Name:  "PGPORT",
						Value: strconv.Itoa(postgres.ServerPort),
					},
					{
						Name:  "PGHOST",
						Value: postgres.SocketDirectory,
					},
					{
						Name:  "TMPDIR",
						Value: postgres.TemporaryDirectory,
					},
					{
						Name:  "TEST_ENV",
						Value: "EXPECTED",
					},
				},
			}

			Expect(envConfig.IsEnvEqual(container)).To(BeTrue())
		})

		It("returns false if the Env are different", func() {
			cluster := apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test-ns",
				},
			}
			envConfig := CreatePodEnvConfig(cluster, "test-1")

			container := corev1.Container{
				Env: []corev1.EnvVar{
					{
						Name:  "PGDATA",
						Value: PgDataPath,
					},
					{
						Name:  "POD_NAME",
						Value: "test-1",
					},
					{
						Name:  "NAMESPACE",
						Value: cluster.Namespace,
					},
					{
						Name:  "CLUSTER_NAME",
						Value: cluster.Name,
					},
					{
						Name:  "PGPORT",
						Value: strconv.Itoa(postgres.ServerPort),
					},
					{
						Name:  "PGHOST",
						Value: postgres.SocketDirectory,
					},
					{
						Name:  "TMPDIR",
						Value: postgres.TemporaryDirectory,
					},
					{
						Name:  "TEST_ENV",
						Value: "UNEXPECTED",
					},
				},
			}

			Expect(envConfig.IsEnvEqual(container)).To(BeFalse())
		})

		It("returns true if the EnvFrom are equal", func() {
			cluster := apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test-ns",
				},
				Spec: apiv1.ClusterSpec{
					EnvFrom: []corev1.EnvFromSource{
						{
							ConfigMapRef: &corev1.ConfigMapEnvSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: "sourceConfigMap",
								},
							},
						},
					},
				},
			}
			envConfig := CreatePodEnvConfig(cluster, "test-1")

			container := corev1.Container{
				Env: envConfig.EnvVars,
				EnvFrom: []corev1.EnvFromSource{
					{
						ConfigMapRef: &corev1.ConfigMapEnvSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "sourceConfigMap",
							},
						},
					},
				},
			}

			Expect(envConfig.IsEnvEqual(container)).To(BeTrue())
		})

		It("returns false if the EnvFrom are different", func() {
			cluster := apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test-ns",
				},
				Spec: apiv1.ClusterSpec{
					EnvFrom: []corev1.EnvFromSource{
						{
							SecretRef: &corev1.SecretEnvSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: "sourceConfigMap",
								},
							},
						},
					},
				},
			}
			envConfig := CreatePodEnvConfig(cluster, "test-1")

			container := corev1.Container{
				Env: envConfig.EnvVars,
				EnvFrom: []corev1.EnvFromSource{
					{
						ConfigMapRef: &corev1.ConfigMapEnvSource{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "sourceConfigMap",
							},
						},
					},
				},
			}

			Expect(envConfig.IsEnvEqual(container)).To(BeFalse())
		})
	})
})

var _ = Describe("PodSpec drift detection", func() {
	It("ignores order of volumes", func() {
		podSpec1 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: pgdataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
				{
					Name: "scratch-data",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
			},
		}
		reorderedPodSpec1 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "scratch-data",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
				{
					Name: pgdataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, reorderedPodSpec1)
		Expect(diff).To(BeEmpty())
		Expect(specsMatch).To(BeTrue())
	})

	It("detects drift in content of the same element", func() {
		podSpec1 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: pgdataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
			},
		}
		reorderedPodSpec1 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: pgdataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-foo",
							ReadOnly:  false,
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, reorderedPodSpec1)
		Expect(diff).To(Equal("volumes: element pgdata has differing value"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects drift on missing volumes", func() {
		podSpec1 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "scratch-data",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
			},
		}
		podSpec2 := corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "scratch-data",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
				{
					Name: pgdataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: "test-1",
							ReadOnly:  false,
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(Equal("volumes: element pgdata has been added"))
		Expect(specsMatch).To(BeFalse())
	})

	It("ignores order of volume mounts in postgres container", func() {
		podSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:             pgdataVolumeName,
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/data",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
						{
							Name:             "tbs-bar",
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/tablespaces/bar",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
					},
				},
			},
		}
		reorderedPodSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:             "tbs-bar",
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/tablespaces/bar",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
						{
							Name:             pgdataVolumeName,
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/data",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, reorderedPodSpec1)
		Expect(diff).To(BeEmpty())
		Expect(specsMatch).To(BeTrue())
	})

	It("detects missing container", func() {
		podSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:         "postgres",
					Image:        pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{},
				},
				{
					Name:         "foo",
					Image:        "foobar",
					VolumeMounts: []corev1.VolumeMount{},
				},
			},
		}
		podSpec2 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:         "postgres",
					Image:        pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(ContainSubstring("containers: container foo has been removed"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects difference in generic field", func() {
		podSpec1 := corev1.PodSpec{
			ServiceAccountName: "foo",
			Containers:         []corev1.Container{},
		}
		podSpec2 := corev1.PodSpec{
			ServiceAccountName: "bar",
			Containers:         []corev1.Container{},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(ContainSubstring("service-account-name"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects missing volume mounts in postgres container", func() {
		podSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:             pgdataVolumeName,
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/data",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
						{
							Name:             "tbs-bar",
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/tablespaces/bar",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
					},
				},
			},
		}
		podSpec2 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousImage,
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:             "tbs-bar",
							ReadOnly:         false,
							MountPath:        "/var/lib/postgresql/tablespaces/bar",
							SubPath:          "",
							MountPropagation: nil,
							SubPathExpr:      "",
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(ContainSubstring("containers:"))
		Expect(diff).To(ContainSubstring("container postgres differs in volume-mounts:"))
		Expect(diff).To(ContainSubstring("element pgdata has been removed"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects image mismatch on the postgres container", func() {
		podSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousImage,
				},
			},
		}
		podSpec2 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "postgres",
					Image: pgversions.PreviousOlderImage,
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(ContainSubstring(
			"containers: container postgres differs in image"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects resource mismatch on the postgres container", func() {
		podSpec1 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "postgres",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"storage": resource.MustParse("1Gi")},
						Limits: corev1.ResourceList{
							"cpu":    resource.MustParse("2"),
							"memory": resource.MustParse("1Gi"),
						},
					},
				},
			},
		}
		podSpec2 := corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "postgres",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{"storage": resource.MustParse("1Gi")},
						Limits: corev1.ResourceList{
							"cpu":    resource.MustParse("2"),
							"memory": resource.MustParse("3Gi"),
						},
					},
				},
			},
		}

		specsMatch, diff := ComparePodSpecs(podSpec1, podSpec2)
		Expect(diff).To(ContainSubstring(
			"containers: container postgres differs in resources"))
		Expect(specsMatch).To(BeFalse())
	})

	It("detects if resource quantities for containers are equivalent", func() {
		podSpec1 := `{
			"containers": [
				{
					"name": "postgres",
					"resources": {
						"limits": {
							"cpu": "1000m",
							"memory": "3Gi"
						},
						"requests": {
							"cpu": "850m",
							"memory": "3072Mi"
						}
					}
				}
			]
		}`
		var storedPodSpec1, podSpec2 corev1.PodSpec
		err := json.Unmarshal([]byte(podSpec1), &storedPodSpec1)
		Expect(err).NotTo(HaveOccurred())
		Expect(storedPodSpec1.Containers).To(HaveLen(1))

		podSpec2 = corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "postgres",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							"cpu":    resource.MustParse("1"),
							"memory": resource.MustParse("3Gi"),
						},
						Requests: corev1.ResourceList{
							"cpu":    resource.MustParse("850m"),
							"memory": resource.MustParse("3Gi"),
						},
					},
				},
			},
		}

		// NOTE: the object representations of the specs are different, even
		// though they represent equivalent quantities
		// i.e. reflect.DeepEqual(podSpec2, storedPodSpec1) is likely false
		// Let's make sure the comparison function can recognize equivalent quantities
		specsMatch, diff := ComparePodSpecs(storedPodSpec1, podSpec2)
		Expect(diff).To(Equal(""))
		Expect(specsMatch).To(BeTrue())
	})

	It("detects if resource quantities for containers are equivalent if one is nil and one is empty", func() {
		// empty map
		podSpec1 := `{
			"containers": [
				{
					"name": "postgres",
					"resources": {
						"limits": {},
						"requests": {}
					}
				}
			]
		}`
		var storedPodSpec1, podSpec2 corev1.PodSpec
		err := json.Unmarshal([]byte(podSpec1), &storedPodSpec1)
		Expect(err).NotTo(HaveOccurred())
		Expect(storedPodSpec1.Containers).To(HaveLen(1))

		podSpec2 = corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "postgres",
					Resources: corev1.ResourceRequirements{
						Limits:   nil,
						Requests: nil,
					},
				},
			},
		}

		// NOTE: the object representations of the specs are different, even
		// though they represent equivalent quantities
		// i.e. reflect.DeepEqual(podSpec2, storedPodSpec1) is likely false
		// Let's make sure the comparison function can recognize equivalent quantities
		specsMatch, diff := ComparePodSpecs(storedPodSpec1, podSpec2)
		Expect(diff).To(Equal(""))
		Expect(specsMatch).To(BeTrue())
	})
})

var _ = Describe("Compute startup probe failure threshold", func() {
	It("should take the minimum value 1", func() {
		Expect(getFailureThreshold(5, StartupProbePeriod)).To(BeNumerically("==", 1))
		Expect(getFailureThreshold(5, LivenessProbePeriod)).To(BeNumerically("==", 1))
	})

	It("should take the value from 'startDelay / periodSeconds'", func() {
		Expect(getFailureThreshold(109, StartupProbePeriod)).To(BeNumerically("==", 11))
		Expect(getFailureThreshold(31, LivenessProbePeriod)).To(BeNumerically("==", 4))
	})
})

var _ = Describe("NewInstance", func() {
	It("passes --status-port-tls so that plugins before 1.31 detect TLS", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{ImageName: pgversions.CurrentImage},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod.Spec.Containers[0].Command).To(ContainElement("--status-port-tls"))
	})

	It("applies correct labels", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				ImageName: pgversions.CurrentImage,
			},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod).NotTo(BeNil())
		Expect(pod.Labels).To(BeEquivalentTo(map[string]string{
			utils.ClusterLabelName:                "test-cluster",
			utils.InstanceNameLabelName:           "test-cluster-1",
			utils.PodRoleLabelName:                string(utils.PodRoleInstance),
			utils.KubernetesAppLabelName:          utils.AppName,
			utils.KubernetesAppInstanceLabelName:  "test-cluster",
			utils.KubernetesAppVersionLabelName:   strconv.Itoa(pgversions.CurrentMajor),
			utils.KubernetesAppComponentLabelName: utils.DatabaseComponentName,
			utils.KubernetesAppManagedByLabelName: utils.ManagerName,
		}))
	})

	It("applies JSON patch from annotation", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
				Annotations: map[string]string{
					utils.PodPatchAnnotationName: `[{"op": "replace", "path": "/spec/containers/0/image", "value": "new-image:latest"}]`, //nolint: lll
				},
			},
			Status: apiv1.ClusterStatus{
				Image: "test",
			},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod).NotTo(BeNil())
		Expect(pod.Spec.Containers[0].Image).To(Equal("new-image:latest"))
	})

	It("returns error if JSON patch is invalid", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
				Annotations: map[string]string{
					utils.PodPatchAnnotationName: `invalid-json-patch`,
				},
			},
		}

		_, err := NewInstance(ctx, cluster, 1)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("while decoding JSON patch from annotation"))
	})

	It("applies HostUsers=true to pod spec", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:18.0",
				HostUsers: ptr.To(true),
			},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod).NotTo(BeNil())
		Expect(pod.Spec.HostUsers).ToNot(BeNil())
		Expect(*pod.Spec.HostUsers).To(BeTrue())
	})

	It("applies HostUsers=false to pod spec", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:18.0",
				HostUsers: ptr.To(false),
			},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod).NotTo(BeNil())
		Expect(pod.Spec.HostUsers).ToNot(BeNil())
		Expect(*pod.Spec.HostUsers).To(BeFalse())
	})

	It("does not set HostUsers when unspecified", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:18.0",
			},
		}

		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		Expect(pod).NotTo(BeNil())
		Expect(pod.Spec.HostUsers).To(BeNil())
	})
})

var _ = Describe("service account token", func() {
	const tokenMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"

	mountsAtTokenPath := func(container corev1.Container) bool {
		for _, mount := range container.VolumeMounts {
			if mount.MountPath == tokenMountPath {
				return true
			}
		}
		return false
	}

	It("always disables the automount and projects the token for non-bootstrap containers", func() {
		pod, err := buildInstance(apiv1.Cluster{}, 1)
		Expect(err).ToNot(HaveOccurred())
		Expect(pod.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
		Expect(pod.Spec.Volumes).To(ContainElement(HaveField("Name", kubeAPIAccessVolumeName)))

		// The bootstrap init container only copies the manager binary and does
		// not need Kubernetes API access.
		Expect(pod.Spec.InitContainers).To(HaveLen(1))
		bootstrapContainer := pod.Spec.InitContainers[0]
		Expect(bootstrapContainer.Name).To(Equal(BootstrapControllerContainerName))
		Expect(mountsAtTokenPath(bootstrapContainer)).To(BeFalse(),
			"bootstrap container should not mount the projected token")

		// All other containers need to reach the Kubernetes API.
		Expect(pod.Spec.Containers).ToNot(BeEmpty())
		for _, container := range pod.Spec.Containers {
			Expect(container.VolumeMounts).To(ContainElement(corev1.VolumeMount{
				Name:      kubeAPIAccessVolumeName,
				MountPath: tokenMountPath,
				ReadOnly:  true,
			}), "container %s should mount the projected token", container.Name)
		}
	})
})

var _ = Describe("instance probes", func() {
	It("queries the status port over HTTPS", func(ctx SpecContext) {
		pod, err := NewInstance(ctx, apiv1.Cluster{}, 1)
		Expect(err).ToNot(HaveOccurred())

		container := pod.Spec.Containers[0]
		for _, probe := range []*corev1.Probe{
			container.StartupProbe,
			container.ReadinessProbe,
			container.LivenessProbe,
		} {
			Expect(probe.HTTPGet.Scheme).To(Equal(corev1.URISchemeHTTPS))
		}
	})

	It("sets the default liveness probe termination grace period to a third of the lease", func(ctx SpecContext) {
		pod, err := NewInstance(ctx, apiv1.Cluster{}, 1)
		Expect(err).ToNot(HaveOccurred())

		Expect(pod.Spec.Containers[0].LivenessProbe.TerminationGracePeriodSeconds).
			To(HaveValue(BeEquivalentTo(5)))
	})

	DescribeTable("derives the default liveness probe termination grace period from the primary lease",
		func(ctx SpecContext, lease int32, expected int) {
			cluster := apiv1.Cluster{Spec: apiv1.ClusterSpec{PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
				LeaseDurationSeconds: ptr.To(lease),
			}}}
			pod, err := NewInstance(ctx, cluster, 1)
			Expect(err).ToNot(HaveOccurred())

			Expect(pod.Spec.Containers[0].LivenessProbe.TerminationGracePeriodSeconds).
				To(HaveValue(BeEquivalentTo(expected)))
		},
		Entry("a short lease", int32(9), 3),
		Entry("a lease that is not a multiple of three", int32(10), 3),
		Entry("a long lease", int32(60), 20),
		Entry("a lease too short for a third, clamped to one second", int32(1), 1),
	)

	It("keeps the default grace period when the user tunes other liveness probe fields", func(ctx SpecContext) {
		cluster := apiv1.Cluster{Spec: apiv1.ClusterSpec{Probes: &apiv1.ProbesConfiguration{
			Liveness: &apiv1.LivenessProbe{Probe: apiv1.Probe{PeriodSeconds: 3, FailureThreshold: 7}},
		}}}
		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).ToNot(HaveOccurred())

		probe := pod.Spec.Containers[0].LivenessProbe
		Expect(probe.PeriodSeconds).To(BeEquivalentTo(3))
		Expect(probe.FailureThreshold).To(BeEquivalentTo(7))
		Expect(probe.TerminationGracePeriodSeconds).To(HaveValue(BeEquivalentTo(5)))
	})

	It("respects an explicit zero liveness probe termination grace period", func(ctx SpecContext) {
		cluster := apiv1.Cluster{Spec: apiv1.ClusterSpec{Probes: &apiv1.ProbesConfiguration{
			Liveness: &apiv1.LivenessProbe{Probe: apiv1.Probe{TerminationGracePeriodSeconds: ptr.To[int64](0)}},
		}}}
		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).ToNot(HaveOccurred())

		Expect(pod.Spec.Containers[0].LivenessProbe.TerminationGracePeriodSeconds).
			To(HaveValue(BeEquivalentTo(0)))
	})

	It("lets the user override the liveness probe termination grace period", func(ctx SpecContext) {
		cluster := apiv1.Cluster{Spec: apiv1.ClusterSpec{Probes: &apiv1.ProbesConfiguration{
			Liveness: &apiv1.LivenessProbe{Probe: apiv1.Probe{TerminationGracePeriodSeconds: ptr.To[int64](30)}},
		}}}
		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).ToNot(HaveOccurred())

		Expect(pod.Spec.Containers[0].LivenessProbe.TerminationGracePeriodSeconds).
			To(HaveValue(BeEquivalentTo(30)))
	})
})

var _ = Describe("AddBootstrapInitContainer", func() {
	It("lets the bootstrap see whether it still has to run in this Pod", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{ImageName: pgversions.CurrentImage},
		}
		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())
		storedPodSpec := pod.Annotations[utils.PodSpecAnnotationName]

		AddBootstrapInitContainer(pod, cluster, BuildReplicaBootstrapCommandViaJoin(cluster))

		Expect(pod.Spec.InitContainers).To(ContainElement(SatisfyAll(
			HaveField("Name", BootstrapWorkContainerName),
			HaveField("Env", ContainElement(corev1.EnvVar{
				Name: BootstrapPendingEnvName,
				ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{
						FieldPath: "metadata.annotations['cnpg.io/bootstrapPending']",
					},
				},
			})),
		)))
		Expect(pod.Annotations).To(HaveKeyWithValue("cnpg.io/bootstrapPending", "true"))
		// The Pod spec the operator compares to decide on a rollout is stored
		// before the bootstrap container is added, so the variable does not
		// roll out running instances.
		Expect(pod.Annotations[utils.PodSpecAnnotationName]).To(Equal(storedPodSpec))
		Expect(storedPodSpec).ToNot(ContainSubstring(BootstrapPendingEnvName))
	})

	It("marks nothing when the instance needs no bootstrap", func(ctx SpecContext) {
		cluster := apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
			Spec:       apiv1.ClusterSpec{ImageName: pgversions.CurrentImage},
		}
		pod, err := NewInstance(ctx, cluster, 1)
		Expect(err).NotTo(HaveOccurred())

		AddBootstrapInitContainer(pod, cluster, nil)

		Expect(pod.Annotations).ToNot(HaveKey(utils.BootstrapPendingAnnotationName))
		Expect(pod.Spec.InitContainers).ToNot(ContainElement(HaveField("Name", BootstrapWorkContainerName)))
	})
})

// These tests tie the default primary lease and liveness timings to the
// relations that keep two instances from being writable at once: the one under
// which tla/primary-lease proves the isolation check safe, and the limit on the
// liveness probe termination grace period that docs/src/instance_manager.md
// documents. They do not check user-supplied values.
var _ = Describe("primary lease timing defaults", func() {
	const (
		modelHint = "the defaults must keep the timing relation described in tla/primary-lease/README.md"
		graceHint = "the default must stay within the limit described in docs/src/instance_manager.md, " +
			"\"Setting the value based on the primary lease\""
	)

	var cluster *apiv1.Cluster

	BeforeEach(func() {
		cluster = &apiv1.Cluster{}
		cluster.Default()
	})

	It("lets an isolated primary request its shutdown before the lease expires", func() {
		Expect(cluster.Spec.Probes).ToNot(BeNil())
		Expect(cluster.Spec.Probes.Liveness).ToNot(BeNil())
		Expect(cluster.Spec.Probes.Liveness.IsolationCheck).ToNot(BeNil())
		requestTimeout := time.Duration(cluster.Spec.Probes.Liveness.IsolationCheck.RequestTimeout) *
			time.Millisecond

		leaseDuration := cluster.GetPrimaryLeaseDuration()
		renewDeadline := cluster.GetPrimaryLeaseRenewDeadline()
		retryPeriod := cluster.GetPrimaryLeaseRetryPeriod()

		stepDownBound := renewDeadline + retryPeriod + requestTimeout
		Expect(stepDownBound).To(BeNumerically("<", leaseDuration),
			"renewDeadlineSeconds (%s) + retryPeriodSeconds (%s) + isolationCheck.requestTimeout (%s) "+
				"must be less than leaseDurationSeconds (%s): %s",
			renewDeadline, retryPeriod, requestTimeout, leaseDuration, modelHint)
	})

	It("kills a stuck instance manager before a replica is promoted", func() {
		leaseDuration := cluster.GetPrimaryLeaseDuration()

		containers := createPostgresContainers(*cluster, EnvConfig{})
		Expect(containers).ToNot(BeEmpty())
		livenessProbe := containers[0].LivenessProbe
		Expect(livenessProbe).ToNot(BeNil())
		Expect(livenessProbe.TerminationGracePeriodSeconds).ToNot(BeNil())

		gracePeriod := time.Duration(*livenessProbe.TerminationGracePeriodSeconds) * time.Second
		probeTimingMargin := LivenessProbeTerminationGraceMargin * time.Second
		Expect(gracePeriod).To(BeNumerically("<=", leaseDuration-probeTimingMargin),
			"the liveness probe termination grace period (%s) must not exceed "+
				"leaseDurationSeconds (%s) - %s: %s",
			gracePeriod, leaseDuration, probeTimingMargin, graceHint)
	})
})
