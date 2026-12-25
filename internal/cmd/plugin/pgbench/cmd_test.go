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

package pgbench

import (
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("NewCmd", func() {
	It("should create a cobra.Command with correct defaults", func() {
		cmd := NewCmd()

		Expect(cmd.Use).To(Equal("pgbench CLUSTER [-- PGBENCH_COMMAND_ARGS...]"))
		Expect(cmd.Short).To(Equal("Creates a pgbench job"))
		Expect(cmd.Long).To(Equal("Creates a pgbench job to run against the specified Postgres Cluster."))
		Expect(cmd.Example).To(Equal(jobExample))

		// Test the flags.
		jobNameFlag := cmd.Flag("job-name")
		Expect(jobNameFlag).ToNot(BeNil())
		Expect(jobNameFlag.DefValue).To(Equal(""))

		dbNameFlag := cmd.Flag("db-name")
		Expect(dbNameFlag).ToNot(BeNil())
		Expect(dbNameFlag.DefValue).To(Equal("app"))

		dryRunFlag := cmd.Flag("dry-run")
		Expect(dryRunFlag).ToNot(BeNil())
		Expect(dryRunFlag.DefValue).To(Equal("false"))

		nodeSelectorFlag := cmd.Flag("node-selector")
		Expect(nodeSelectorFlag).ToNot(BeNil())
		Expect(nodeSelectorFlag.DefValue).To(Equal("[]"))
	})

	It("should correctly parse flags and arguments", func() {
		cmd := NewCmd()

		// Create a test run
		testRun := &pgBenchRun{}

		// Replace RunE function with a test function
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			testRun.jobName, _ = cmd.Flags().GetString("job-name")
			testRun.dbName, _ = cmd.Flags().GetString("db-name")
			testRun.dryRun, _ = cmd.Flags().GetBool("dry-run")
			testRun.nodeSelector, _ = cmd.Flags().GetStringSlice("node-selector")
			testRun.ttlSecondsAfterFinished, _ = cmd.Flags().GetInt32("ttl")
			testRun.clusterName = args[0]
			testRun.pgBenchCommandArgs = args[1:]
			return nil
		}

		// Set flags and arguments.
		args := []string{
			"mycluster",
			"--job-name=myjob",
			"--db-name=mydb",
			"--dry-run=true",
			"--node-selector=label=value",
			"--ttl=86400",
			"arg1",
			"arg2",
		}

		cmd.SetArgs(args)

		// Execute command.
		err := cmd.Execute()
		Expect(err).ToNot(HaveOccurred())

		// Check values.
		Expect(testRun.jobName).To(Equal("myjob"))
		Expect(testRun.clusterName).To(Equal("mycluster"))
		Expect(testRun.dbName).To(Equal("mydb"))
		Expect(testRun.dryRun).To(BeTrue())
		Expect(testRun.nodeSelector).To(Equal([]string{"label=value"}))
		Expect(testRun.ttlSecondsAfterFinished).To(Equal(int32(86400)))
		Expect(testRun.pgBenchCommandArgs).To(Equal([]string{"arg1", "arg2"}))
	})
})

var _ = Describe("buildJob", func() {
	It("should propagate ImagePullSecrets from the Cluster spec to the Job pod template", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				ImagePullSecrets: []apiv1.LocalObjectReference{
					{Name: "my-registry-secret"},
					{Name: "another-secret"},
				},
			},
			Status: apiv1.ClusterStatus{
				Image: "my-registry.io/cloudnative-pg:16",
			},
		}

		cmd := &pgBenchRun{
			clusterName: "test-cluster",
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)

		Expect(job.Spec.Template.Spec.ImagePullSecrets).To(ConsistOf(
			corev1.LocalObjectReference{Name: "my-registry-secret"},
			corev1.LocalObjectReference{Name: "another-secret"},
		))
	})

	It("should leave ImagePullSecrets empty when the Cluster has none", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: "default",
			},
			Status: apiv1.ClusterStatus{
				Image: "ghcr.io/cloudnative-pg/postgresql:16",
			},
		}

		cmd := &pgBenchRun{
			clusterName: "test-cluster",
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)

		Expect(job.Spec.Template.Spec.ImagePullSecrets).To(BeEmpty())
	})
	It("should use the default secret name from the Cluster spec when is not provided", func() {
		clusterName := "test-cluster"
		expectSecretName := "test-cluster-app"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName,
				Namespace: "default",
			},
		}

		cmd := &pgBenchRun{
			clusterName: clusterName,
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)
		Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{
				Name: "PGUSER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "username",
					},
				},
			},
			corev1.EnvVar{
				Name: "PGPASSWORD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "password",
					},
				},
			}))
	})

	It("should use the secret name from the Cluster Bootstrap InitDB spec when is provided", func() {
		clusterName := "test-cluster"
		expectSecretName := "custome-secret"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName,
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Secret: &apiv1.LocalObjectReference{Name: expectSecretName},
					},
				},
			},
		}

		cmd := &pgBenchRun{
			clusterName: clusterName,
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)
		Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{
				Name: "PGUSER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "username",
					},
				},
			},
			corev1.EnvVar{
				Name: "PGPASSWORD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "password",
					},
				},
			}))
	})

	It("should use the secret name from the Cluster Bootstrap Recovery spec when is provided", func() {
		clusterName := "test-cluster"
		expectSecretName := "custome-secret"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName,
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Secret: &apiv1.LocalObjectReference{Name: expectSecretName},
					},
				},
			},
		}

		cmd := &pgBenchRun{
			clusterName: clusterName,
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)
		Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{
				Name: "PGUSER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "username",
					},
				},
			},
			corev1.EnvVar{
				Name: "PGPASSWORD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "password",
					},
				},
			}))
	})

	It("should use the secret name from the Cluster Bootstrap PgBaseBackup spec when is provided", func() {
		clusterName := "test-cluster"
		expectSecretName := "custome-secret"

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clusterName,
				Namespace: "default",
			},
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Secret: &apiv1.LocalObjectReference{Name: expectSecretName},
					},
				},
			},
		}

		cmd := &pgBenchRun{
			clusterName: clusterName,
			dbName:      "app",
		}

		job := cmd.buildJob(cluster)
		Expect(job.Spec.Template.Spec.Containers[0].Env).To(ContainElements(
			corev1.EnvVar{
				Name: "PGUSER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "username",
					},
				},
			},
			corev1.EnvVar{
				Name: "PGPASSWORD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: expectSecretName,
						},
						Key: "password",
					},
				},
			}))
	})
})
