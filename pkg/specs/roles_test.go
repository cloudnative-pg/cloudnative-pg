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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Roles", func() {
	cluster := &apiv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thisTest",
			Namespace: "default",
		},

		Spec: apiv1.ClusterSpec{
			Bootstrap: &apiv1.BootstrapConfiguration{
				PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
					Source: "testCluster",
					Secret: &apiv1.LocalObjectReference{
						Name: "testSecretBootstrapRecovery",
					},
				},
			},

			Certificates: &apiv1.CertificatesConfiguration{
				ServerCASecret:       "testServerCASecret",
				ServerTLSSecret:      "testServerTLSSecret",
				ReplicationTLSSecret: "testReplicationTLSSecret",
				ClientCASecret:       "testClientCASecret",
				ServerAltDNSNames:    nil,
			},

			ExternalClusters: []apiv1.ExternalCluster{
				{
					Name:                 "testCluster",
					ConnectionParameters: nil,
					SSLCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "testSSLCert",
						},
					},
					SSLKey: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "testSSLKey",
						},
					},
					SSLRootCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "testSSLRootCert",
						},
					},
					Password: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "testPassword",
						},
					},
				},
			},
			PostgresConfiguration: apiv1.PostgresConfiguration{
				LDAP: &apiv1.LDAPConfig{
					BindSearchAuth: &apiv1.LDAPBindSearchAuth{
						BindPassword: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "testLDAPBindPasswordSecret",
							},
							Key: "key",
						},
					},
				},
			},
			Monitoring: &apiv1.MonitoringConfiguration{
				CustomQueriesConfigMap: []apiv1.ConfigMapKeySelector{
					{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testConfigMapKeySelector",
						},
						Key: "configMapKeySelector",
					},
				},
				CustomQueriesSecret: []apiv1.SecretKeySelector{
					{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testSecretKeySelector",
						},
						Key: "secretKeySelector",
					},
				},
			},
			SuperuserSecret: &apiv1.LocalObjectReference{Name: "testSuperUserSecretName"},
		},
	}

	backupOrigin := &apiv1.Backup{
		Status: apiv1.BackupStatus{
			BarmanCredentials: apiv1.BarmanCredentials{
				Azure: &apiv1.AzureCredentials{
					StorageAccount: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testAzureStorageAccount",
						},
						Key: "storageAccount",
					},
					StorageKey: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testAzureStorageKey",
						},
						Key: "storageKey",
					},
					StorageSasToken: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testAzureStorageSasToken",
						},
						Key: "sasToken",
					},
				},
				AWS: &apiv1.S3Credentials{
					SecretAccessKeyReference: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testS3Secret",
						},
					},
					AccessKeyIDReference: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testS3Access",
						},
					},
					RegionReference: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testS3Region",
						},
					},
					SessionToken: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testS3Session",
						},
					},
					SSECustomerKey: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "testS3SSECKey",
						},
					},
				},
			},
		},
	}

	It("are created with the cluster name for pure k8s", func() {
		serviceAccount := CreateRole(RoleOptions{Cluster: cluster})
		Expect(serviceAccount.Name).To(Equal(cluster.Name))
		Expect(serviceAccount.Namespace).To(Equal(cluster.Namespace))
		Expect(serviceAccount.Rules).To(HaveLen(16))
	})

	It("does not grant any RBAC on secrets or configmaps: they're only read from the mounted bundle", func() {
		serviceAccount := CreateRole(RoleOptions{Cluster: cluster, BackupOrigin: backupOrigin})
		for _, rule := range serviceAccount.Rules {
			Expect(rule.Resources).NotTo(ContainElement("secrets"))
			Expect(rule.Resources).NotTo(ContainElement("configmaps"))
		}
	})

	It("grants the read access to the secrets and configmaps of the cluster to the Pods that don't use the bundles",
		func() {
			serviceAccount := CreateRole(RoleOptions{
				Cluster:                          cluster,
				BackupOrigin:                     backupOrigin,
				ReadAccessToSecretsAndConfigMaps: true,
			})

			rules := map[string][]string{}
			for _, rule := range serviceAccount.Rules {
				for _, resource := range rule.Resources {
					if resource == "secrets" || resource == "configmaps" {
						Expect(rule.Verbs).To(ConsistOf("get", "watch"))
						rules[resource] = rule.ResourceNames
					}
				}
			}

			Expect(rules).To(HaveLen(2))
			Expect(rules["configmaps"]).To(ConsistOf("thisTest", "testConfigMapKeySelector"))
			Expect(rules["secrets"]).To(ContainElements("testSuperUserSecretName", "testSecretKeySelector"))
		})

	It("should contain every secret of the origin backup and backup configuration of every external cluster", func() {
		Expect(GetInvolvedSecretNames(RoleOptions{Cluster: cluster, BackupOrigin: backupOrigin})).To(ConsistOf(
			"testReplicationTLSSecret",
			"testClientCASecret",
			"testServerCASecret",
			"testServerTLSSecret",
			"testSecretBootstrapRecovery",
			"testSuperUserSecretName",
			"testLDAPBindPasswordSecret",
			"testS3Secret",
			"testS3Access",
			"testS3Region",
			"testS3Session",
			"testS3SSECKey",
			"testAzureStorageAccount",
			"testAzureStorageKey",
			"testAzureStorageSasToken",
			"testSSLCert",
			"testSSLRootCert",
			"testSSLKey",
			"testPassword",
		))
	})
})

var _ = Describe("Secrets", func() {
	var (
		cluster *apiv1.Cluster
		backup  *apiv1.Backup
	)

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "thisTest",
				Namespace: "default",
			},
		}
		backup = &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "testBackup",
				Namespace: "default",
			},
			Status: apiv1.BackupStatus{
				BarmanCredentials: apiv1.BarmanCredentials{
					AWS: &apiv1.S3Credentials{
						AccessKeyIDReference: &apiv1.SecretKeySelector{
							LocalObjectReference: apiv1.LocalObjectReference{
								Name: "aws-status-secret-test",
							},
						},
						SSECustomerKey: &apiv1.SecretKeySelector{
							LocalObjectReference: apiv1.LocalObjectReference{
								Name: "aws-status-sse-c-key-test",
							},
						},
					},
					Azure: &apiv1.AzureCredentials{
						StorageKey: &apiv1.SecretKeySelector{
							LocalObjectReference: apiv1.LocalObjectReference{
								Name: "azure-storage-key-secret-test",
							},
						},
					},
					Google: &apiv1.GoogleCredentials{
						ApplicationCredentials: &apiv1.SecretKeySelector{
							LocalObjectReference: apiv1.LocalObjectReference{
								Name: "google-application-secret-test",
							},
						},
					},
				},
				EndpointCA: &apiv1.SecretKeySelector{
					LocalObjectReference: apiv1.LocalObjectReference{
						Name: "backup-origin-endpoint-ca-test",
					},
					Key: "ca.crt",
				},
			},
		}
	})

	It("are properly backed up", func() {
		secrets := backupSecrets(cluster, nil)
		Expect(secrets).To(BeEmpty())

		cluster.Spec = apiv1.ClusterSpec{
			Backup: &apiv1.BackupConfiguration{
				BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
					BarmanCredentials: apiv1.BarmanCredentials{
						AWS: &apiv1.S3Credentials{
							SecretAccessKeyReference: &apiv1.SecretKeySelector{
								LocalObjectReference: apiv1.LocalObjectReference{Name: "test-secret"},
							},
							AccessKeyIDReference: &apiv1.SecretKeySelector{
								LocalObjectReference: apiv1.LocalObjectReference{Name: "test-access"},
							},
							RegionReference: &apiv1.SecretKeySelector{
								LocalObjectReference: apiv1.LocalObjectReference{Name: "test-region"},
							},
							SessionToken: &apiv1.SecretKeySelector{
								LocalObjectReference: apiv1.LocalObjectReference{Name: "test-session"},
							},
							SSECustomerKey: &apiv1.SecretKeySelector{
								LocalObjectReference: apiv1.LocalObjectReference{Name: "test-sse-c-key"},
							},
						},
					},
					EndpointCA: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{Name: "test-endpoint-ca-name"},
						Key:                  "test-endpoint-ca-key",
					},
				},
			},
		}
		secrets = backupSecrets(cluster, nil)
		Expect(secrets).To(ConsistOf("test-secret", "test-access", "test-region", "test-session",
			"test-sse-c-key", "test-endpoint-ca-name"))
	})

	It("includes the backup origin's endpoint CA secret", func() {
		secrets := backupSecrets(cluster, backup)
		Expect(secrets).To(ContainElement("backup-origin-endpoint-ca-test"))
		Expect(secrets).To(ContainElement("aws-status-sse-c-key-test"))
	})

	It("should contain default secrets only", func() {
		Expect(GetInvolvedSecretNames(RoleOptions{Cluster: cluster})).To(Equal([]string{
			"thisTest-app",
			"thisTest-ca",
			"thisTest-replication",
			"thisTest-server",
			"thisTest-superuser",
		}))
	})

	It("should created an ordered string list with the backup secrets", func() {
		Expect(GetInvolvedSecretNames(RoleOptions{Cluster: cluster, BackupOrigin: backup})).To(Equal([]string{
			"aws-status-secret-test",
			"aws-status-sse-c-key-test",
			"azure-storage-key-secret-test",
			"backup-origin-endpoint-ca-test",
			"google-application-secret-test",
			"thisTest-app",
			"thisTest-ca",
			"thisTest-replication",
			"thisTest-server",
			"thisTest-superuser",
		}))
	})

	It("includes the recovery backup's direct endpoint CA secret", func() {
		cluster.Spec.Bootstrap = &apiv1.BootstrapConfiguration{
			Recovery: &apiv1.BootstrapRecovery{
				Backup: &apiv1.BackupSource{
					LocalObjectReference: apiv1.LocalObjectReference{Name: "some-backup"},
					EndpointCA: &apiv1.SecretKeySelector{
						LocalObjectReference: apiv1.LocalObjectReference{
							Name: "recovery-backup-endpoint-ca-test",
						},
						Key: "ca.crt",
					},
				},
			},
		}

		Expect(GetInvolvedSecretNames(RoleOptions{Cluster: cluster})).To(
			ContainElement("recovery-backup-endpoint-ca-test"))
	})
})

var _ = Describe("Database Roles", func() {
	crdRoles := []apiv1.DatabaseRole{
		{
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					PasswordSecret: &apiv1.LocalObjectReference{
						Name: "my_secret5",
					},
					Name: "role5",
				},
			},
		},
		{
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					Name: "role6",
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "role7"},
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					Name: "role7",
				},
				Password: &apiv1.PasswordConfiguration{Mode: apiv1.PasswordModeGenerate},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "role8"},
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					Name: "role8",
				},
				Password: &apiv1.PasswordConfiguration{Mode: apiv1.PasswordModeGenerate, Secret: "my_secret8"},
			},
		},
	}
	cluster := &apiv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thisTest",
			Namespace: "default",
		},
		Spec: apiv1.ClusterSpec{
			Managed: &apiv1.ManagedConfiguration{
				Roles: []apiv1.RoleConfiguration{
					{
						Name: "role1",
						PasswordSecret: &apiv1.LocalObjectReference{
							Name: "my_secret1",
						},
					},
					{
						Name: "role2hasNoPassword",
					},
					{
						Name: "role3",
						PasswordSecret: &apiv1.LocalObjectReference{
							Name: "my_secret3",
						},
					},
					{
						Name: "role4",
						// This combination is prevented by the webhook, but it
						// can be forced. In this case, the instance manager
						// will not use this secret at all.
						PasswordSecret: &apiv1.LocalObjectReference{
							Name: "my_secret4",
						},
						DisablePassword: true,
					},
				},
			},
		},
	}

	It("gets the list of secrets needed by the managed roles", func() {
		Expect(managedRolesSecrets(cluster)).
			To(ConsistOf("my_secret1", "my_secret3"))
		serviceAccount := CreateRole(RoleOptions{Cluster: cluster, Roles: crdRoles})
		Expect(serviceAccount.Name).To(Equal(cluster.Name))
		Expect(serviceAccount.Namespace).To(Equal(cluster.Namespace))
		// The instance manager needs to read the Secrets the operator generates
		// too, or it cannot apply the password it did not choose.
		Expect(GetInvolvedSecretNames(RoleOptions{Cluster: cluster, Roles: crdRoles})).To(ContainElements(
			"my_secret1", "my_secret3", "my_secret5", "role7-password", "my_secret8"))
	})
})

var _ = Describe("CRD database role secret name", func() {
	It("should be empty when password is disabled", func() {
		role := apiv1.DatabaseRole{
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					DisablePassword: true,
					PasswordSecret:  &apiv1.LocalObjectReference{},
				},
			},
		}
		secrets := crdRoleSecretName(&role)
		Expect(secrets).To(BeEmpty())
	})
	It("should be empty when password secret is nil", func() {
		role := apiv1.DatabaseRole{
			Spec: apiv1.DatabaseRoleSpec{},
		}
		secrets := crdRoleSecretName(&role)
		Expect(secrets).To(BeEmpty())
	})
	It("should be empty when password secret name is empty", func() {
		role := apiv1.DatabaseRole{
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					PasswordSecret: &apiv1.LocalObjectReference{},
				},
			},
		}
		secrets := crdRoleSecretName(&role)
		Expect(secrets).To(BeEmpty())
	})
	It("should work properly when the password secret name is set", func() {
		role := apiv1.DatabaseRole{
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					PasswordSecret: &apiv1.LocalObjectReference{
						Name: "secret-name",
					},
				},
			},
		}
		secrets := crdRoleSecretName(&role)
		Expect(secrets).To(BeIdenticalTo("secret-name"))
	})
})
