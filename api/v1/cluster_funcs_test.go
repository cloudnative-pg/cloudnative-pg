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

package v1

import (
	"fmt"
	"time"

	barmanCatalog "github.com/cloudnative-pg/barman-cloud/pkg/catalog"
	"github.com/cloudnative-pg/machinery/pkg/stringset"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL cluster type", func() {
	postgresql := Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "clustername",
		},
	}

	It("correctly set the name of the secret of the PostgreSQL superuser", func() {
		Expect(postgresql.GetSuperuserSecretName()).To(Equal("clustername-superuser"))
	})

	It("correctly get if the superuser is enabled", func() {
		postgresql.Spec.EnableSuperuserAccess = nil
		Expect(postgresql.GetEnableSuperuserAccess()).To(BeFalse())

		falseValue := false
		postgresql.Spec.EnableSuperuserAccess = &falseValue
		Expect(postgresql.GetEnableSuperuserAccess()).To(BeFalse())
	})

	It("correctly set the name of the secret of the application user", func() {
		Expect(postgresql.GetApplicationSecretName()).To(Equal("clustername-app"))
	})

	It("correctly set the name of the secret containing the CA of the cluster", func() {
		Expect(postgresql.GetServerCASecretName()).To(Equal("clustername-ca"))
	})

	It("correctly set the name of the secret containing the certificate for PostgreSQL", func() {
		Expect(postgresql.GetServerTLSSecretName()).To(Equal("clustername-server"))
	})
})

var _ = Describe("Smart shutdown timeout", func() {
	It("defaults to 0 when unset", func() {
		cluster := Cluster{}
		Expect(cluster.GetSmartShutdownTimeout()).To(BeZero())
	})

	It("returns the configured value", func() {
		timeout := int32(30)
		cluster := Cluster{Spec: ClusterSpec{SmartShutdownTimeout: &timeout}}
		Expect(cluster.GetSmartShutdownTimeout()).To(Equal(int32(30)))
	})
})

var _ = Describe("PostgreSQL services name", func() {
	postgresql := Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "clustername",
		},
	}

	It("has a correct service-any name", func() {
		Expect(postgresql.GetServiceAnyName()).To(Equal("clustername-any"))
	})

	It("has a correct service-read name", func() {
		Expect(postgresql.GetServiceReadName()).To(Equal("clustername-r"))
	})

	It("has a correct service-readonly name", func() {
		Expect(postgresql.GetServiceReadOnlyName()).To(Equal("clustername-ro"))
	})

	It("has a correct service-write name", func() {
		Expect(postgresql.GetServiceReadWriteName()).To(Equal("clustername-rw"))
	})
})

var _ = Describe("Primary update strategy", func() {
	It("defaults to switchover", func() {
		emptyCluster := Cluster{}
		Expect(emptyCluster.GetPrimaryUpdateStrategy()).To(BeEquivalentTo(PrimaryUpdateStrategyUnsupervised))
	})

	It("respect the preference of the user", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				Instances:             0,
				PrimaryUpdateStrategy: PrimaryUpdateStrategySupervised,
			},
		}
		Expect(cluster.GetPrimaryUpdateStrategy()).To(BeEquivalentTo(PrimaryUpdateStrategySupervised))
	})
})

var _ = Describe("Node maintenance window", func() {
	It("default maintenance not in progress", func() {
		cluster := Cluster{}
		Expect(cluster.IsNodeMaintenanceWindowInProgress()).To(BeFalse())
		Expect(cluster.IsReusePVCEnabled()).To(BeTrue())
	})

	It("is enabled when specified, and by default ReusePVC is enabled", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				NodeMaintenanceWindow: &NodeMaintenanceWindow{
					InProgress: true,
				},
			},
		}
		Expect(cluster.IsNodeMaintenanceWindowInProgress()).To(BeTrue())
		Expect(cluster.IsReusePVCEnabled()).To(BeTrue())
	})

	It("is enabled and you required to reuse PVC", func() {
		falseVal := false
		cluster := Cluster{
			Spec: ClusterSpec{
				NodeMaintenanceWindow: &NodeMaintenanceWindow{
					InProgress: true,
					ReusePVC:   &falseVal,
				},
			},
		}

		Expect(cluster.IsNodeMaintenanceWindowInProgress()).To(BeTrue())
		Expect(cluster.IsReusePVCEnabled()).To(BeFalse())
	})
})

var _ = Describe("Bootstrap via initdb", func() {
	It("will create an application database if specified", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
			Spec: ClusterSpec{
				Bootstrap: &BootstrapConfiguration{
					InitDB: &BootstrapInitDB{
						Database: "appDB",
						Owner:    "appOwner",
						Secret: &LocalObjectReference{
							Name: "appSecret",
						},
					},
				},
			},
		}

		Expect(cluster.ShouldCreateApplicationDatabase()).To(BeTrue())
		Expect(cluster.ShouldCreateApplicationSecret()).To(BeFalse())
		Expect(cluster.GetApplicationDatabaseName()).To(Equal("appDB"))
	})

	It("will run post application sql refs if specified for secrets", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
			Spec: ClusterSpec{
				Bootstrap: &BootstrapConfiguration{
					InitDB: &BootstrapInitDB{
						Database: "appDB",
						Owner:    "appOwner",
						Secret: &LocalObjectReference{
							Name: "appSecret",
						},
						PostInitApplicationSQLRefs: &SQLRefs{
							SecretRefs: []SecretKeySelector{
								{
									Key: "secretKey",
									LocalObjectReference: LocalObjectReference{
										Name: "secretName",
									},
								},
							},
						},
					},
				},
			},
		}

		Expect(cluster.ShouldInitDBRunPostInitApplicationSQLRefs()).To(BeTrue())
	})

	It("will run post application sql refs if specified for configmaps", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
			Spec: ClusterSpec{
				Bootstrap: &BootstrapConfiguration{
					InitDB: &BootstrapInitDB{
						Database: "appDB",
						Owner:    "appOwner",
						Secret: &LocalObjectReference{
							Name: "appSecret",
						},
						PostInitApplicationSQLRefs: &SQLRefs{
							ConfigMapRefs: []ConfigMapKeySelector{
								{
									Key: "configMapKey",
									LocalObjectReference: LocalObjectReference{
										Name: "configMapName",
									},
								},
							},
						},
					},
				},
			},
		}

		Expect(cluster.ShouldInitDBRunPostInitApplicationSQLRefs()).To(BeTrue())
	})

	It("will not run post application sql refs if not specified", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
			Spec: ClusterSpec{
				Bootstrap: &BootstrapConfiguration{
					InitDB: &BootstrapInitDB{
						Database: "appDB",
						Owner:    "appOwner",
						Secret: &LocalObjectReference{
							Name: "appSecret",
						},
					},
				},
			},
		}

		Expect(cluster.ShouldInitDBRunPostInitApplicationSQLRefs()).To(BeFalse())
	})

	It("will not create an application database if not requested", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
		}
		Expect(cluster.ShouldCreateApplicationDatabase()).To(BeFalse())
		Expect(cluster.ShouldCreateApplicationSecret()).To(BeFalse())

		// InitDB is the default bootstrap method, and is triggered by
		// the defaulting webhook if nothing else is specified by the user
		cluster.Default()
		Expect(cluster.ShouldCreateApplicationDatabase()).To(BeTrue())
		Expect(cluster.ShouldCreateApplicationSecret()).To(BeTrue())
	})
})

var _ = Describe("Bootstrap via pg_basebackup", func() {
	It("will create an application database if specified", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
			Spec: ClusterSpec{
				Bootstrap: &BootstrapConfiguration{
					PgBaseBackup: &BootstrapPgBaseBackup{
						Database: "appDB",
						Owner:    "appOwner",
						Secret: &LocalObjectReference{
							Name: "appSecret",
						},
					},
				},
			},
		}

		Expect(cluster.ShouldPgBaseBackupCreateApplicationDatabase()).To(BeTrue())
		Expect(cluster.ShouldPgBaseBackupCreateApplicationSecret()).To(BeFalse())
		Expect(cluster.GetApplicationDatabaseName()).To(Equal("appDB"))
		Expect(cluster.GetApplicationDatabaseOwner()).To(Equal("appOwner"))
	})

	It("will get default application secrets name if not specified", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clusterName",
			},
		}
		Expect(cluster.ShouldPgBaseBackupCreateApplicationDatabase()).To(BeFalse())
		Expect(cluster.ShouldPgBaseBackupCreateApplicationSecret()).To(BeFalse())
	})
})

var _ = Describe("default UID/GID", func() {
	It("will use 26/26 if not specified", func() {
		cluster := Cluster{}
		Expect(cluster.GetPostgresUID()).To(Equal(int64(26)))
		Expect(cluster.GetPostgresGID()).To(Equal(int64(26)))
	})

	It("will respect user specification", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				PostgresUID: 10,
				PostgresGID: 11,
			},
		}
		Expect(cluster.GetPostgresUID()).To(Equal(int64(10)))
		Expect(cluster.GetPostgresGID()).To(Equal(int64(11)))
	})
})

var _ = Describe("resize in use volumes", func() {
	It("is enabled by default", func() {
		cluster := Cluster{}
		Expect(cluster.ShouldResizeInUseVolumes()).To(BeTrue())
	})

	It("can be disabled if needed", func() {
		falseValue := false
		cluster := Cluster{
			Spec: ClusterSpec{
				StorageConfiguration: StorageConfiguration{
					ResizeInUseVolumes: &falseValue,
				},
			},
		}
		Expect(cluster.ShouldResizeInUseVolumes()).To(BeFalse())
	})
})

var _ = Describe("external cluster list", func() {
	emptyCluster := &Cluster{}
	cluster := Cluster{
		Spec: ClusterSpec{
			ExternalClusters: []ExternalCluster{
				{
					Name: "testServer",
					ConnectionParameters: map[string]string{
						"dbname": "test",
					},
					BarmanObjectStore: &BarmanObjectStoreConfiguration{
						ServerName: "testServerRealName",
					},
				},
				{
					Name: "testServer2",
					ConnectionParameters: map[string]string{
						"dbname": "test",
					},
				},
			},
		},
	}

	clusterWithSecrets := Cluster{
		Spec: ClusterSpec{
			ExternalClusters: []ExternalCluster{
				{
					Name: "external-cluster1",
					Password: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "passwordSecret",
						},
						Key: "test",
					},
					SSLRootCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslRootCertSecret",
						},
						Key: "test",
					},
					SSLCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslCertSecret",
						},
						Key: "test",
					},
					SSLKey: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslKey",
						},
						Key: "test",
					},
				},
				{
					Name: "external-cluster2",
					Password: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "passwordSecret1",
						},
						Key: "test",
					},
					SSLRootCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslRootCertSecret",
						},
						Key: "test",
					},
					SSLCert: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslCertSecret",
						},
						Key: "test",
					},
					SSLKey: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "sslKey",
						},
						Key: "test",
					},
				},
			},
		},
	}

	It("can be looked up by name", func() {
		server, ok := cluster.ExternalCluster("testServer")
		Expect(ok).To(BeTrue())
		Expect(server.Name).To(Equal("testServer"))
		Expect(server.ConnectionParameters["dbname"]).To(Equal("test"))
	})
	It("fails for non existent replicas", func() {
		_, ok := cluster.ExternalCluster("nonExistentServer")
		Expect(ok).To(BeFalse())
	})
	It("return the correct server name", func() {
		server, ok := cluster.ExternalCluster("testServer")
		Expect(ok).To(BeTrue())
		Expect(server.GetServerName()).To(BeEquivalentTo("testServerRealName"), "explicit server name")
		server2, ok2 := cluster.ExternalCluster("testServer2")
		Expect(ok2).To(BeTrue())
		Expect(server2.GetServerName()).To(BeEquivalentTo("testServer2"), "default server name")
	})

	It("return the correct secrets number", func() {
		Expect(emptyCluster.GetExternalClusterSecrets().ToList()).To(BeEmpty())
		Expect(cluster.GetExternalClusterSecrets().ToList()).To(BeEmpty())
		Expect(len(clusterWithSecrets.GetExternalClusterSecrets().ToList())).To(BeIdenticalTo(5))
	})
})

var _ = Describe("look up for secrets", Ordered, func() {
	cluster := Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "clustername",
		},
	}

	// assertServiceNamesPresent returns the first missing service name encountered
	assertServiceNamesPresent := func(data *stringset.Data, serviceName string) string {
		assertions := []string{
			serviceName,
			fmt.Sprintf("%v.%v", serviceName, cluster.Namespace),
			fmt.Sprintf("%v.%v.svc", serviceName, cluster.Namespace),
			fmt.Sprintf("%v.%v.svc.cluster.local", serviceName, cluster.Namespace),
		}
		for _, assertion := range assertions {
			if !data.Has(assertion) {
				return assertion
			}
		}

		return ""
	}

	It("retrieves client CA secret name", func() {
		Expect(cluster.GetClientCASecretName()).To(Equal("clustername-ca"))
	})

	It("retrieves server CA secret name", func() {
		Expect(cluster.GetServerCASecretName()).To(Equal("clustername-ca"))
	})

	It("retrieves replication secret name", func() {
		Expect(cluster.GetReplicationSecretName()).To(Equal("clustername-replication"))
	})

	It("retrieves replication secret name", func() {
		Expect(cluster.GetReplicationSecretName()).To(Equal("clustername-replication"))
	})

	It("retrieves all names needed to build a server CA certificate", func() {
		names := cluster.GetClusterAltDNSNames()
		Expect(names).To(HaveLen(12))
		namesSet := stringset.From(names)
		Expect(namesSet.Len()).To(Equal(12))
		Expect(assertServiceNamesPresent(namesSet, cluster.GetServiceReadWriteName())).To(BeEmpty(),
			"missing service name")
		Expect(assertServiceNamesPresent(namesSet, cluster.GetServiceReadName())).To(BeEmpty(),
			"missing service name")
		Expect(assertServiceNamesPresent(namesSet, cluster.GetServiceReadOnlyName())).To(BeEmpty(),
			"missing service name")
	})

	Context("managed services altDnsNames interactions", func() {
		BeforeEach(func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					Additional: []ManagedService{
						{ServiceTemplate: ServiceTemplateSpec{ObjectMeta: Metadata{Name: "one"}}},
						{ServiceTemplate: ServiceTemplateSpec{ObjectMeta: Metadata{Name: "two"}}},
					},
				},
			}
		})

		It("should generate correctly the managed services names", func() {
			namesSet := stringset.From(cluster.GetClusterAltDNSNames())
			Expect(namesSet.Len()).To(Equal(20))
			Expect(assertServiceNamesPresent(namesSet, "one")).To(BeEmpty(),
				"missing service name")
			Expect(assertServiceNamesPresent(namesSet, "two")).To(BeEmpty(),
				"missing service name")
		})

		It("should not generate the default service names if disabled", func() {
			cluster.Spec.Managed.Services.DisabledDefaultServices = []ServiceSelectorType{
				ServiceSelectorTypeRO,
				ServiceSelectorTypeR,
			}
			namesSet := stringset.From(cluster.GetClusterAltDNSNames())
			Expect(namesSet.Len()).To(Equal(12))
			Expect(namesSet.Has(cluster.GetServiceReadName())).To(BeFalse())
			Expect(namesSet.Has(cluster.GetServiceReadOnlyName())).To(BeFalse())
			Expect(assertServiceNamesPresent(namesSet, "one")).To(BeEmpty(),
				"missing service name")
			Expect(assertServiceNamesPresent(namesSet, "two")).To(BeEmpty(),
				"missing service name")
		})
	})
})

var _ = Describe("A secret resource version", func() {
	It("do not contains any secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
		}
		found := cluster.UsesSecret("a-secret")
		Expect(found).To(BeFalse())
	})

	It("do not contains any metrics secret", func() {
		metrics := make(map[string]string, 1)
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				SecretsResourceVersion: SecretsResourceVersion{
					Metrics: metrics,
				},
			},
		}
		found := cluster.UsesSecret("a-secret")
		Expect(found).To(BeFalse())
	})

	It("contains the metrics secret we are looking for", func() {
		metrics := make(map[string]string, 1)
		metrics["a-secret"] = "test-version"
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				SecretsResourceVersion: SecretsResourceVersion{
					Metrics: metrics,
				},
			},
		}
		found := cluster.UsesSecret("a-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the superuser secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
		}
		found := cluster.UsesSecret("clustername-superuser")
		Expect(found).To(BeTrue())
	})

	It("contains the application secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
		}
		found := cluster.UsesSecret("clustername-app")
		Expect(found).To(BeTrue())
	})

	It("contains the client ca secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				Certificates: CertificatesStatus{
					CertificatesConfiguration: CertificatesConfiguration{
						ClientCASecret: "client-ca-secret",
					},
				},
			},
		}
		found := cluster.UsesSecret("client-ca-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the replication secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				Certificates: CertificatesStatus{
					CertificatesConfiguration: CertificatesConfiguration{
						ClientCASecret: "replication-secret",
					},
				},
			},
		}
		found := cluster.UsesSecret("replication-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the replication secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				Certificates: CertificatesStatus{
					CertificatesConfiguration: CertificatesConfiguration{
						ReplicationTLSSecret: "replication-secret",
					},
				},
			},
		}
		found := cluster.UsesSecret("replication-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the server ca secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				Certificates: CertificatesStatus{
					CertificatesConfiguration: CertificatesConfiguration{
						ServerCASecret: "server-ca-secret",
					},
				},
			},
		}
		found := cluster.UsesSecret("server-ca-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the server cert secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				Certificates: CertificatesStatus{
					CertificatesConfiguration: CertificatesConfiguration{
						ServerTLSSecret: "server-cert-secret",
					},
				},
			},
		}
		found := cluster.UsesSecret("server-cert-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the barman endpoint ca secret", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Spec: ClusterSpec{
				Backup: &BackupConfiguration{
					BarmanObjectStore: &BarmanObjectStoreConfiguration{
						EndpointCA: &SecretKeySelector{
							LocalObjectReference: LocalObjectReference{
								Name: "barman-endpoint-ca-secret",
							},
							Key: "ca.crt",
						},
					},
				},
			},
		}
		found := cluster.UsesSecret("barman-endpoint-ca-secret")
		Expect(found).To(BeTrue())
	})

	It("contains the secret generated by the PgBouncer integration", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Spec: ClusterSpec{},
			Status: ClusterStatus{
				PoolerIntegrations: &PoolerIntegrations{
					PgBouncerIntegration: PgBouncerIntegrationStatus{
						Secrets: []string{
							"clustername-pgbouncer-tls",
							"clustername-pgbouncer-basic",
						},
					},
				},
			},
		}

		Expect(cluster.UsesSecret("clustername-pgbouncer-tls")).To(BeTrue())
		Expect(cluster.UsesSecret("clustername-pgbouncer-basic")).To(BeTrue())
	})
})

var _ = Describe("A config map resource version", func() {
	It("do not contains any metrics configmap", func() {
		metrics := make(map[string]string, 1)
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				ConfigMapResourceVersion: ConfigMapResourceVersion{
					Metrics: metrics,
				},
			},
		}
		found := cluster.UsesConfigMap("a-configmap")
		Expect(found).To(BeFalse())
	})

	It("contains the metrics configmap we are looking for", func() {
		metrics := make(map[string]string, 1)
		metrics["a-configmap"] = "test-version"
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Status: ClusterStatus{
				ConfigMapResourceVersion: ConfigMapResourceVersion{
					Metrics: metrics,
				},
			},
		}
		found := cluster.UsesConfigMap("a-configmap")
		Expect(found).To(BeTrue())
	})
})

var _ = Describe("PostgreSQL version detection", func() {
	tests := []struct {
		imageName            string
		postgresMajorVersion int
	}{
		{
			"ghcr.io/cloudnative-pg/postgresql:14.0",
			14,
		},
		{
			"ghcr.io/cloudnative-pg/postgresql:17.4",
			17,
		},
	}

	It("correctly extract PostgreSQL versions from ImageName", func() {
		cluster := Cluster{}
		for _, test := range tests {
			cluster.Spec.ImageName = test.imageName
			Expect(cluster.GetPostgresqlMajorVersion()).To(Equal(test.postgresMajorVersion))
		}
	})
	It("correctly extract PostgreSQL versions from ImageCatalogRef", func() {
		cluster := Cluster{}
		cluster.Spec.ImageCatalogRef = &ImageCatalogRef{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{
				Name: "test",
				Kind: "ImageCatalog",
			},
			Major: 16,
		}
		Expect(cluster.GetPostgresqlMajorVersion()).To(Equal(16))
	})

	It("correctly prioritizes ImageCatalogRef over Status.Image and Spec.ImageName", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				ImageName: "ghcr.io/cloudnative-pg/postgresql:14.1",
				ImageCatalogRef: &ImageCatalogRef{
					TypedLocalObjectReference: corev1.TypedLocalObjectReference{
						Name: "test-catalog",
						Kind: "ImageCatalog",
					},
					Major: 16,
				},
			},
			Status: ClusterStatus{
				Image: "ghcr.io/cloudnative-pg/postgresql:15.2",
			},
		}

		// ImageCatalogRef should take precedence
		Expect(cluster.GetPostgresqlMajorVersion()).To(Equal(16))

		// Remove Status.Image, Spec.ImageName should be used
		cluster.Spec.ImageCatalogRef = nil
		Expect(cluster.GetPostgresqlMajorVersion()).To(Equal(14))
	})
})

var _ = Describe("Default Metrics", func() {
	It("correctly says default metrics are not disabled when no monitoring is passed", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Spec: ClusterSpec{},
		}
		Expect(cluster.Spec.Monitoring.AreDefaultQueriesDisabled()).To(BeFalse())
	})

	It("correctly says default metrics are not disabled when explicitly not disabled", func() {
		f := false
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Spec: ClusterSpec{Monitoring: &MonitoringConfiguration{DisableDefaultQueries: &f}},
		}
		Expect(cluster.Spec.Monitoring.AreDefaultQueriesDisabled()).To(BeFalse())
	})

	It("correctly says default metrics are disabled when explicitly disabled", func() {
		t := true
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "clustername",
			},
			Spec: ClusterSpec{Monitoring: &MonitoringConfiguration{DisableDefaultQueries: &t}},
		}
		Expect(cluster.Spec.Monitoring.AreDefaultQueriesDisabled()).To(BeTrue())
	})
})

var _ = Describe("Barman Endpoint CA for replica cluster", func() {
	cluster1 := Cluster{}
	It("is empty if cluster is not replica", func() {
		Expect(cluster1.GetBarmanEndpointCAForReplicaCluster()).To(BeNil())
	})

	cluster2 := Cluster{
		Spec: ClusterSpec{
			ReplicaCluster: &ReplicaClusterConfiguration{
				Source:  "testSource",
				Enabled: ptr.To(true),
			},
		},
	}
	It("is empty if source name does not match external cluster name", func() {
		Expect(cluster2.GetBarmanEndpointCAForReplicaCluster()).To(BeNil())
	})

	cluster3 := Cluster{
		Spec: ClusterSpec{
			ExternalClusters: []ExternalCluster{
				{
					Name: "testReplica",
					ConnectionParameters: map[string]string{
						"dbname": "test",
					},
					BarmanObjectStore: &BarmanObjectStoreConfiguration{
						ServerName: "testServerRealName",
						EndpointCA: &SecretKeySelector{
							LocalObjectReference: LocalObjectReference{
								Name: "barman-endpoint-ca-secret",
							},
							Key: "ca.crt",
						},
					},
				},
			},
			ReplicaCluster: &ReplicaClusterConfiguration{
				Source:  "testReplica",
				Enabled: ptr.To(true),
			},
		},
	}
	It("is defined if source name matches external cluster name", func() {
		Expect(cluster3.GetBarmanEndpointCAForReplicaCluster()).To(Not(BeNil()))
	})
})

var _ = Describe("Fencing annotation", func() {
	When("one instance is fenced", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.FencedInstanceAnnotation: "[\"one\"]",
				},
			},
		}

		It("detect when an instance is fenced", func() {
			Expect(cluster.IsInstanceFenced("one")).To(BeTrue())
		})

		It("detect when an instance is not fenced", func() {
			Expect(cluster.IsInstanceFenced("two")).To(BeFalse())
		})
	})

	When("the whole cluster is fenced", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.FencedInstanceAnnotation: "[\"*\"]",
				},
			},
		}

		It("detect when an instance is fenced", func() {
			Expect(cluster.IsInstanceFenced("one")).To(BeTrue())
			Expect(cluster.IsInstanceFenced("two")).To(BeTrue())
			Expect(cluster.IsInstanceFenced("three")).To(BeTrue())
		})
	})

	When("the annotation doesn't exist", func() {
		cluster := Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{},
			},
		}

		It("ensure no instances are fenced", func() {
			Expect(cluster.IsInstanceFenced("one")).To(BeFalse())
		})
	})
})

var _ = Describe("Replication slots names for instances", func() {
	It("returns an empty name when no replication slots are configured", func() {
		cluster := Cluster{}
		Expect(cluster.GetSlotNameFromInstanceName("cluster-example-1")).To(BeEmpty())

		cluster = Cluster{
			Spec: ClusterSpec{
				ReplicationSlots: &ReplicationSlotsConfiguration{
					HighAvailability: nil,
					UpdateInterval:   0,
				},
			},
		}
		Expect(cluster.GetSlotNameFromInstanceName("cluster-example-1")).To(BeEmpty())
	})

	It("returns the name of the slot for an instance when they are configured", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				ReplicationSlots: &ReplicationSlotsConfiguration{
					HighAvailability: &ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
					UpdateInterval: 0,
				},
			},
		}
		Expect(cluster.GetSlotNameFromInstanceName("cluster-example-1")).To(Equal(
			"_cnpg_cluster_example_1"))
	})

	It("sanitizes the name of replication slots", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				ReplicationSlots: &ReplicationSlotsConfiguration{
					HighAvailability: &ReplicationSlotsHAConfiguration{
						Enabled:    ptr.To(true),
						SlotPrefix: "%232'test_",
					},
					UpdateInterval: 0,
				},
			},
		}
		Expect(cluster.GetSlotNameFromInstanceName("cluster-example-1")).To(Equal(
			"_232_test_cluster_example_1"))
	})
})

var _ = Describe("Managed Roles", func() {
	It("Verify default values", func() {
		cluster := Cluster{
			Spec: ClusterSpec{
				Managed: &ManagedConfiguration{
					Roles: []RoleConfiguration{
						{
							Name: "test_user",
							PasswordSecret: &LocalObjectReference{
								Name: "test_user_secrets",
							},
						},
					},
				},
			},
		}
		Expect(cluster.ContainsManagedRolesConfiguration()).To(BeTrue())
		Expect(cluster.UsesSecretInManagedRoles("test_user_secrets")).To(BeTrue())
		Expect(cluster.UsesSecretInManagedRoles("test_user_secrets1")).To(BeFalse())
		Expect(cluster.Spec.Managed.Roles[0].GetRoleInherit()).To(BeTrue())
		Expect(cluster.Spec.Managed.Roles[0].GetRoleSecretName()).To(Equal("test_user_secrets"))
	})

	It("Verifies default values when there are no managed roles", func() {
		cluster := Cluster{
			Spec: ClusterSpec{},
		}
		Expect(cluster.ContainsManagedRolesConfiguration()).To(BeFalse())
		Expect(cluster.UsesSecretInManagedRoles("test_user_secrets")).To(BeFalse())
	})
})

var _ = Describe("SeccompProfile usages", func() {
	It("return a RuntimeDefault profile by default", func() {
		cluster := Cluster{}
		runtimeProfile := &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		}
		seccompProfile := cluster.GetSeccompProfile()
		Expect(seccompProfile).To(BeEquivalentTo(runtimeProfile))
	})

	It("return the specified unconfined seccomprofile", func() {
		profile := &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeUnconfined,
		}
		cluster := Cluster{Spec: ClusterSpec{SeccompProfile: profile}}

		returnedProfile := cluster.GetSeccompProfile()
		Expect(returnedProfile).To(BeEquivalentTo(profile))
	})

	It("return a localhost profile with a path set", func() {
		profilePath := "/path/to/profile"
		profile := &corev1.SeccompProfile{
			Type:             corev1.SeccompProfileTypeLocalhost,
			LocalhostProfile: &profilePath,
		}
		cluster := Cluster{Spec: ClusterSpec{SeccompProfile: profile}}

		returnedProfile := cluster.GetSeccompProfile()
		Expect(returnedProfile).To(BeEquivalentTo(profile))
		Expect(returnedProfile.LocalhostProfile).To(BeEquivalentTo(&profilePath))
	})
})

var _ = Describe("Cluster ShouldRecoveryCreateApplicationDatabase", func() {
	var cluster *Cluster

	BeforeEach(func() {
		cluster = &Cluster{}
	})

	It("should return false if the cluster is a replica", func() {
		cluster.Spec.ReplicaCluster = &ReplicaClusterConfiguration{Enabled: ptr.To(true)}
		result := cluster.ShouldRecoveryCreateApplicationDatabase()
		Expect(result).To(BeFalse())
	})

	It("should return false if Spec.Bootstrap is nil", func() {
		result := cluster.ShouldRecoveryCreateApplicationDatabase()
		Expect(result).To(BeFalse())
	})

	It("should return false if Spec.Bootstrap.Recovery is nil", func() {
		cluster.Spec.Bootstrap = &BootstrapConfiguration{Recovery: nil}
		result := cluster.ShouldRecoveryCreateApplicationDatabase()
		Expect(result).To(BeFalse())
	})

	It("should return true if BootstrapRecovery.Owner and BootstrapRecovery.Database are set", func() {
		cluster.Spec.Bootstrap = &BootstrapConfiguration{
			Recovery: &BootstrapRecovery{
				Owner:    "someOwner",
				Database: "someDatabase",
			},
		}
		result := cluster.ShouldRecoveryCreateApplicationDatabase()
		Expect(result).To(BeTrue())
	})

	It("should return false if none of the conditions are met", func() {
		result := cluster.ShouldRecoveryCreateApplicationDatabase()
		Expect(result).To(BeFalse())
	})
})

var _ = Describe("Ephemeral volume size limits", func() {
	It("doesn't panic if the specification is nil", func() {
		var spec *EphemeralVolumesSizeLimitConfiguration
		Expect(spec.GetShmLimit()).To(BeNil())
		Expect(spec.GetTemporaryDataLimit()).To(BeNil())
	})

	It("works correctly when fully specified", func() {
		spec := &EphemeralVolumesSizeLimitConfiguration{
			Shm:           ptr.To(resource.MustParse("10Mi")),
			TemporaryData: ptr.To(resource.MustParse("20Mi")),
		}

		Expect(spec.GetShmLimit().String()).To(Equal("10Mi"))
		Expect(spec.GetTemporaryDataLimit().String()).To(Equal("20Mi"))
	})
})

var _ = Describe("Tablespaces", func() {
	cluster := Cluster{
		Spec: ClusterSpec{
			Tablespaces: []TablespaceConfiguration{
				{
					Name: "first_tablespace",
					Storage: StorageConfiguration{
						Size: "5Gi",
					},
				},
				{
					Name: "second_tablespace",
					Storage: StorageConfiguration{
						Size: "5Gi",
					},
				},
			},
		},
	}

	emptyCluster := Cluster{}

	When("the cluster specification is empty", func() {
		It("can't get any tablespace configuration", func() {
			Expect(emptyCluster.GetTablespaceConfiguration("test")).To(BeNil())
		})
	})

	When("a tablespace with the asked name exists", func() {
		It("can get the tablespace configuration", func() {
			Expect(cluster.GetTablespaceConfiguration("first_tablespace")).ToNot(BeNil())
		})
	})

	When("a tablespace with the asked name doesn't exist", func() {
		It("cannot get the tablespace configuration", func() {
			Expect(cluster.GetTablespaceConfiguration("non_existing_tablespace")).To(BeNil())
		})
	})
})

var _ = Describe("SynchronizeReplicasConfiguration", func() {
	var synchronizeReplicas *SynchronizeReplicasConfiguration

	BeforeEach(func() {
		synchronizeReplicas = &SynchronizeReplicasConfiguration{}
	})

	Context("CompileRegex", func() {
		It("should return no errors when SynchronizeReplicasConfiguration is nil", func() {
			synchronizeReplicas = nil
			Expect(synchronizeReplicas.ValidateRegex()).ToNot(HaveOccurred())
		})

		Context("when SynchronizeReplicasConfiguration is not nil", func() {
			BeforeEach(func() {
				synchronizeReplicas.ExcludePatterns = []string{"pattern1", "pattern2"}
			})

			It("should compile patterns without errors", func() {
				Expect(synchronizeReplicas.ValidateRegex()).ToNot(HaveOccurred())
			})

			Context("when a pattern fails to compile", func() {
				BeforeEach(func() {
					synchronizeReplicas.ExcludePatterns = []string{"([a-zA-Z]+", "validpattern"}
				})

				It("should return errors for the invalid pattern", func() {
					err := synchronizeReplicas.ValidateRegex()
					Expect(err).To(HaveOccurred())
				})
			})
		})
	})

	Context("GetEnabled", func() {
		It("should return true when SynchronizeReplicasConfiguration is nil", func() {
			synchronizeReplicas = nil
			Expect(synchronizeReplicas.GetEnabled()).To(BeTrue())
		})

		Context("when SynchronizeReplicasConfiguration is not nil", func() {
			It("should default to true when Enabled is nil", func() {
				synchronizeReplicas.Enabled = nil
				Expect(synchronizeReplicas.GetEnabled()).To(BeTrue())
			})

			It("should return true when Enabled is true", func() {
				synchronizeReplicas.Enabled = ptr.To(true)
				Expect(synchronizeReplicas.GetEnabled()).To(BeTrue())
			})

			It("should return false when Enabled is false", func() {
				synchronizeReplicas.Enabled = ptr.To(false)
				Expect(synchronizeReplicas.GetEnabled()).To(BeFalse())
			})
		})
	})

	Context("IsExcludedByUser", func() {
		It("should return false when SynchronizeReplicasConfiguration is nil", func() {
			synchronizeReplicas = nil
			isExcludedByUser, err := synchronizeReplicas.IsExcludedByUser("someSlot")
			Expect(err).ToNot(HaveOccurred())
			Expect(isExcludedByUser).To(BeFalse())
		})

		Context("when SynchronizeReplicasConfiguration is not nil", func() {
			BeforeEach(func() {
				synchronizeReplicas.ExcludePatterns = []string{"pattern1", "pattern2"}
			})

			It("should return false if no patterns match", func() {
				isExcludedByUser, err := synchronizeReplicas.IsExcludedByUser("nonMatchingSlot")
				Expect(err).ToNot(HaveOccurred())
				Expect(isExcludedByUser).To(BeFalse())
			})

			It("should return true if a pattern matches", func() {
				isExcludedByUser, err := synchronizeReplicas.IsExcludedByUser("pattern1MatchingSlot")
				Expect(err).ToNot(HaveOccurred())
				Expect(isExcludedByUser).To(BeTrue())
			})

			It("should return an error in case of an invalid pattern", func() {
				synchronizeReplicas.ExcludePatterns = []string{"([a-zA-Z]+"}
				isExcludedByUser, err := synchronizeReplicas.IsExcludedByUser("test")
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(Equal("failed to compile regex patterns: error parsing regexp: " +
					"missing closing ): `([a-zA-Z]+`; "))
				Expect(isExcludedByUser).To(BeFalse())
			})
		})
	})
})

var _ = Describe("AvailableArchitectures", func() {
	cluster := Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "clustername",
		},
		Status: ClusterStatus{
			AvailableArchitectures: []AvailableArchitecture{
				{
					GoArch: "amd64",
					Hash:   "precalculatedHash",
				},
			},
		},
	}
	It("returns an availableArchitecture given it's name", func() {
		availableArch := cluster.Status.GetAvailableArchitecture("amd64")
		Expect(availableArch.GoArch).To(BeEquivalentTo("amd64"))
		Expect(availableArch.Hash).To(BeEquivalentTo("precalculatedHash"))
	})
	It("returns nil if an availableArchitecture is not found", func() {
		availableArch := cluster.Status.GetAvailableArchitecture("arm64")
		Expect(availableArch).To(BeNil())
	})
})

var _ = Describe("ShouldPromoteFromReplicaCluster", func() {
	It("returns true when the cluster should promote from a replica cluster", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled:        ptr.To(true),
					PromotionToken: "ABC",
				},
			},
		}
		Expect(cluster.ShouldPromoteFromReplicaCluster()).To(BeTrue())
	})

	It("returns false when the cluster should not promote from a replica cluster", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
				},
			},
		}
		Expect(cluster.ShouldPromoteFromReplicaCluster()).To(BeFalse())
	})

	It("returns false when the cluster is not a replica cluster", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: nil,
			},
		}
		Expect(cluster.ShouldPromoteFromReplicaCluster()).To(BeFalse())
	})

	It("returns false when the promotionToken and LastPromotionToken are equal", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled:        ptr.To(true),
					PromotionToken: "ABC",
				},
			},
			Status: ClusterStatus{
				LastPromotionToken: "ABC",
			},
		}
		Expect(cluster.ShouldPromoteFromReplicaCluster()).To(BeFalse())
	})

	It("returns true when the promotionToken and LastPromotionToken are different", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled:        ptr.To(true),
					PromotionToken: "ABC",
				},
			},
			Status: ClusterStatus{
				LastPromotionToken: "DEF",
			},
		}
		Expect(cluster.ShouldPromoteFromReplicaCluster()).To(BeTrue())
	})
})

var _ = Describe("IsReplica", func() {
	Describe("using the legacy API", func() {
		replicaClusterOldAPI := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "source-cluster",
				},
			},
		}

		primaryClusterOldAPI := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: nil,
			},
		}

		primaryClusterOldAPIExplicit := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Enabled: ptr.To(false),
					Source:  "source-cluster",
				},
			},
		}

		DescribeTable(
			"doesn't change the semantics",
			func(resource *Cluster, isReplica bool) {
				Expect(resource.IsReplica()).To(Equal(isReplica))
			},
			Entry(
				"replica cluster with the old API",
				replicaClusterOldAPI, true),
			Entry(
				"primary cluster with the old API",
				primaryClusterOldAPI, false),
			Entry(
				"primary cluster with the old API, explicitly disabling replica",
				primaryClusterOldAPIExplicit, false),
		)
	})

	Describe("using the new API, with an implicit self", func() {
		primaryClusterNewAPI := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster-1",
			},
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Primary: "cluster-1",
					Enabled: nil,
					Source:  "source-cluster",
				},
			},
		}

		replicaClusterNewAPI := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster-1",
			},
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Primary: "cluster-2",
					Enabled: nil,
					Source:  "source-cluster",
				},
			},
		}

		DescribeTable(
			"uses the primary cluster name",
			func(resource *Cluster, isReplica bool) {
				Expect(resource.IsReplica()).To(Equal(isReplica))
			},
			Entry(
				"primary cluster",
				primaryClusterNewAPI, false),
			Entry(
				"replica cluster",
				replicaClusterNewAPI, true),
		)
	})

	Describe("using the new API, with an explicit self", func() {
		primaryClusterNewAPI := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Self:    "cluster-1",
					Primary: "cluster-1",
					Enabled: nil,
					Source:  "source-cluster",
				},
			},
		}

		replicaClusterNewAPI := &Cluster{
			Spec: ClusterSpec{
				ReplicaCluster: &ReplicaClusterConfiguration{
					Self:    "cluster-1",
					Primary: "cluster-2",
					Enabled: nil,
					Source:  "source-cluster",
				},
			},
		}

		DescribeTable(
			"uses the primary cluster name",
			func(resource *Cluster, isReplica bool) {
				Expect(resource.IsReplica()).To(Equal(isReplica))
			},
			Entry(
				"primary cluster",
				primaryClusterNewAPI, false),
			Entry(
				"replica cluster",
				replicaClusterNewAPI, true),
		)
	})
})

var _ = Describe("Cluster Managed Service Enablement", func() {
	var cluster *Cluster

	BeforeEach(func() {
		cluster = &Cluster{}
	})

	Describe("IsReadServiceEnabled", func() {
		It("should return true if Managed or Services is nil", func() {
			Expect(cluster.IsReadServiceEnabled()).To(BeTrue())

			cluster.Spec.Managed = &ManagedConfiguration{}
			Expect(cluster.IsReadServiceEnabled()).To(BeTrue())
		})

		It("should return true if read service is not in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{},
				},
			}
			Expect(cluster.IsReadServiceEnabled()).To(BeTrue())
		})

		It("should return false if read service is in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{ServiceSelectorTypeR},
				},
			}
			Expect(cluster.IsReadServiceEnabled()).To(BeFalse())
		})
	})

	Describe("IsReadWriteServiceEnabled", func() {
		It("should return true if Managed or Services is nil", func() {
			Expect(cluster.IsReadWriteServiceEnabled()).To(BeTrue())

			cluster.Spec.Managed = &ManagedConfiguration{}
			Expect(cluster.IsReadWriteServiceEnabled()).To(BeTrue())
		})

		It("should return true if read-write service is not in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{},
				},
			}
			Expect(cluster.IsReadWriteServiceEnabled()).To(BeTrue())
		})

		It("should return false if read-write service is in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{ServiceSelectorTypeRW},
				},
			}
			Expect(cluster.IsReadWriteServiceEnabled()).To(BeFalse())
		})
	})

	Describe("IsReadOnlyServiceEnabled", func() {
		It("should return true if Managed or Services is nil", func() {
			Expect(cluster.IsReadOnlyServiceEnabled()).To(BeTrue())

			cluster.Spec.Managed = &ManagedConfiguration{}
			Expect(cluster.IsReadOnlyServiceEnabled()).To(BeTrue())
		})

		It("should return true if read-only service is not in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{},
				},
			}
			Expect(cluster.IsReadOnlyServiceEnabled()).To(BeTrue())
		})

		It("should return false if read-only service is in DisabledDefaultServices", func() {
			cluster.Spec.Managed = &ManagedConfiguration{
				Services: &ManagedServices{
					DisabledDefaultServices: []ServiceSelectorType{ServiceSelectorTypeRO},
				},
			}
			Expect(cluster.IsReadOnlyServiceEnabled()).To(BeFalse())
		})
	})
})

var _ = Describe("UpdateBackupTimes", func() {
	const namespace = "test"

	var cluster *Cluster
	var barmanBackups *barmanCatalog.Catalog

	var (
		now           = metav1.NewTime(time.Now().Local().Truncate(time.Second))
		oneHourAgo    = metav1.NewTime(now.Add(-1 * time.Hour))
		twoHoursAgo   = metav1.NewTime(now.Add(-2 * time.Hour))
		threeHoursAgo = metav1.NewTime(now.Add(-3 * time.Hour))
	)

	BeforeEach(func() {
		cluster = &Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: namespace},
			Spec: ClusterSpec{
				Backup: &BackupConfiguration{},
			},
		}

		barmanBackups = &barmanCatalog.Catalog{
			List: []barmanCatalog.BarmanBackup{
				{
					BackupName: "twoHoursAgo",
					BeginTime:  threeHoursAgo.Time,
					EndTime:    twoHoursAgo.Time,
				},
				{
					BackupName: "youngest",
					BeginTime:  twoHoursAgo.Time,
					EndTime:    oneHourAgo.Time,
				},
			},
		}
	})

	It("should update cluster with no metadata", func() {
		Expect(cluster.Status.FirstRecoverabilityPoint).To(BeEmpty())
		Expect(cluster.Status.FirstRecoverabilityPointByMethod).To(BeEmpty())
		Expect(cluster.Status.LastSuccessfulBackup).To(BeEmpty())
		Expect(cluster.Status.LastSuccessfulBackupByMethod).To(BeEmpty())

		cluster.UpdateBackupTimes(
			BackupMethod(barmanBackups.GetBackupMethod()),
			barmanBackups.FirstRecoverabilityPoint(),
			barmanBackups.GetLastSuccessfulBackupTime(),
		)

		Expect(cluster.Status.FirstRecoverabilityPoint).To(Equal(twoHoursAgo.Format(time.RFC3339)))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(twoHoursAgo))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod).
			ToNot(HaveKey(BackupMethodVolumeSnapshot))
		Expect(cluster.Status.LastSuccessfulBackup).To(Equal(oneHourAgo.Format(time.RFC3339)))
		Expect(cluster.Status.LastSuccessfulBackupByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(oneHourAgo))
		Expect(cluster.Status.LastSuccessfulBackupByMethod).
			ToNot(HaveKey(BackupMethodVolumeSnapshot))
	})

	It("will update the metadata if they are outdated", func() {
		cluster.Status = ClusterStatus{
			FirstRecoverabilityPoint: now.Format(time.RFC3339),
			FirstRecoverabilityPointByMethod: map[BackupMethod]metav1.Time{
				BackupMethodBarmanObjectStore: now,
			},
			LastSuccessfulBackup: threeHoursAgo.Format(time.RFC3339),
			LastSuccessfulBackupByMethod: map[BackupMethod]metav1.Time{
				BackupMethodBarmanObjectStore: threeHoursAgo,
			},
		}

		cluster.UpdateBackupTimes(
			BackupMethod(barmanBackups.GetBackupMethod()),
			barmanBackups.FirstRecoverabilityPoint(),
			barmanBackups.GetLastSuccessfulBackupTime(),
		)

		Expect(cluster.Status.FirstRecoverabilityPoint).To(Equal(twoHoursAgo.Format(time.RFC3339)))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(twoHoursAgo))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod).
			ToNot(HaveKey(BackupMethodVolumeSnapshot))
		Expect(cluster.Status.LastSuccessfulBackup).To(Equal(oneHourAgo.Format(time.RFC3339)))
		Expect(cluster.Status.LastSuccessfulBackupByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(oneHourAgo))
		Expect(cluster.Status.LastSuccessfulBackupByMethod).
			ToNot(HaveKey(BackupMethodVolumeSnapshot))
	})

	It("will keep metadata from other methods if appropriate", func() {
		cluster.Status = ClusterStatus{
			FirstRecoverabilityPoint: now.Format(time.RFC3339),
			FirstRecoverabilityPointByMethod: map[BackupMethod]metav1.Time{
				BackupMethodBarmanObjectStore: now,
				BackupMethodVolumeSnapshot:    threeHoursAgo,
			},
			LastSuccessfulBackup: threeHoursAgo.Format(time.RFC3339),
			LastSuccessfulBackupByMethod: map[BackupMethod]metav1.Time{
				BackupMethodBarmanObjectStore: threeHoursAgo,
				BackupMethodVolumeSnapshot:    now,
			},
		}

		cluster.UpdateBackupTimes(
			BackupMethod(barmanBackups.GetBackupMethod()),
			barmanBackups.FirstRecoverabilityPoint(),
			barmanBackups.GetLastSuccessfulBackupTime(),
		)

		Expect(cluster.Status.FirstRecoverabilityPoint).To(Equal(threeHoursAgo.Format(time.RFC3339)))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(twoHoursAgo))
		Expect(cluster.Status.FirstRecoverabilityPointByMethod[BackupMethodVolumeSnapshot]).
			To(Equal(threeHoursAgo))
		Expect(cluster.Status.LastSuccessfulBackup).To(Equal(now.Format(time.RFC3339)))
		Expect(cluster.Status.LastSuccessfulBackupByMethod[BackupMethodBarmanObjectStore]).
			To(Equal(oneHourAgo))
		Expect(cluster.Status.LastSuccessfulBackupByMethod[BackupMethodVolumeSnapshot]).
			To(Equal(now))
	})
})

var _ = Describe("Probes configuration", func() {
	originalProbe := corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/",
				Port: intstr.FromInt32(23),
			},
		},

		InitialDelaySeconds:           21,
		PeriodSeconds:                 11,
		FailureThreshold:              433,
		TerminationGracePeriodSeconds: ptr.To[int64](23),
	}

	It("Does not change any field if the configuration is nil", func() {
		var nilProbe *Probe
		configuredProbe := originalProbe.DeepCopy()
		nilProbe.ApplyInto(configuredProbe)
		Expect(originalProbe).To(BeEquivalentTo(*configuredProbe))
	})

	It("Changes the corresponding fields", func() {
		config := &Probe{
			InitialDelaySeconds:           1,
			TimeoutSeconds:                2,
			PeriodSeconds:                 3,
			SuccessThreshold:              4,
			FailureThreshold:              5,
			TerminationGracePeriodSeconds: nil,
		}

		configuredProbe := originalProbe.DeepCopy()
		config.ApplyInto(configuredProbe)
		Expect(configuredProbe.InitialDelaySeconds).To(Equal(config.InitialDelaySeconds))
		Expect(configuredProbe.TimeoutSeconds).To(Equal(config.TimeoutSeconds))
		Expect(configuredProbe.PeriodSeconds).To(Equal(config.PeriodSeconds))
		Expect(configuredProbe.SuccessThreshold).To(Equal(config.SuccessThreshold))
		Expect(configuredProbe.FailureThreshold).To(Equal(config.FailureThreshold))
		Expect(*configuredProbe.TerminationGracePeriodSeconds).To(BeEquivalentTo(23))
	})

	It("should not overwrite any field", func() {
		config := &Probe{}
		configuredProbe := originalProbe.DeepCopy()
		config.ApplyInto(configuredProbe)
		Expect(originalProbe).To(BeEquivalentTo(*configuredProbe),
			"configured probe should not be modified with zero values")
	})
})

var _ = Describe("Failover quorum", func() {
	clusterWithoutSynchrousReplication := &Cluster{
		Spec: ClusterSpec{
			PostgresConfiguration: PostgresConfiguration{
				Synchronous: nil,
			},
		},
	}
	clusterWithFailoverQuorumEnabled := &Cluster{
		Spec: ClusterSpec{
			PostgresConfiguration: PostgresConfiguration{
				Synchronous: &SynchronousReplicaConfiguration{
					FailoverQuorum: true,
				},
			},
		},
	}
	clusterWithFailoverQuorumDisabled := &Cluster{
		Spec: ClusterSpec{
			PostgresConfiguration: PostgresConfiguration{
				Synchronous: &SynchronousReplicaConfiguration{
					FailoverQuorum: false,
				},
			},
		},
	}

	DescribeTable(
		"failover quorum getter",
		func(cluster *Cluster, expected bool) {
			actual := cluster.IsFailoverQuorumActive()
			Expect(actual).To(Equal(expected))
		},
		Entry("with no synchronous replication configuration", clusterWithoutSynchrousReplication, false),
		Entry("with failover quorum enabled", clusterWithFailoverQuorumEnabled, true),
		Entry("with failover quorum disabled", clusterWithFailoverQuorumDisabled, false),
	)
})

var _ = Describe("GetServiceAccountName", func() {
	It("returns cluster name when serviceAccountName is not specified", func() {
		cluster := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "my-cluster",
			},
			Spec: ClusterSpec{},
		}
		Expect(cluster.GetServiceAccountName()).To(Equal("my-cluster"))
	})

	It("returns custom serviceAccountName when specified", func() {
		cluster := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "my-cluster",
			},
			Spec: ClusterSpec{
				ServiceAccountName: "shared-service-account",
			},
		}
		Expect(cluster.GetServiceAccountName()).To(Equal("shared-service-account"))
	})

	It("returns cluster name when serviceAccountName is empty string", func() {
		cluster := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "my-cluster",
			},
			Spec: ClusterSpec{
				ServiceAccountName: "",
			},
		}
		Expect(cluster.GetServiceAccountName()).To(Equal("my-cluster"))
	})
})

var _ = Describe("RecoveryTarget.BuildPostgresOptions", func() {
	It("returns an empty string for a nil receiver", func() {
		var target *RecoveryTarget
		Expect(target.BuildPostgresOptions()).To(Equal(""))
	})

	It("escapes single quotes in the target name", func() {
		target := &RecoveryTarget{TargetName: "my'restore'point"}
		Expect(target.BuildPostgresOptions()).To(ContainSubstring(
			"recovery_target_name = 'my''restore''point'\n",
		))
	})

	It("escapes backslashes in the target name", func() {
		target := &RecoveryTarget{TargetName: `path\to\restore`}
		Expect(target.BuildPostgresOptions()).To(ContainSubstring(
			`recovery_target_name = 'path\\to\\restore'` + "\n",
		))
	})

	It("escapes literal newlines in the target name", func() {
		// pg_create_restore_point accepts any string, including one with a
		// literal newline. The config file must stay line-oriented.
		target := &RecoveryTarget{TargetName: "line1\nline2"}
		Expect(target.BuildPostgresOptions()).To(ContainSubstring(
			`recovery_target_name = 'line1\nline2'` + "\n",
		))
	})

	It("escapes every other target field", func() {
		target := &RecoveryTarget{
			TargetTLI: `l\a'test`,
			TargetXID: "1'2",
			TargetLSN: `0/1\6`,
		}
		out := target.BuildPostgresOptions()
		Expect(out).To(ContainSubstring(`recovery_target_timeline = 'l\\a''test'` + "\n"))
		Expect(out).To(ContainSubstring(`recovery_target_xid = '1''2'` + "\n"))
		Expect(out).To(ContainSubstring(`recovery_target_lsn = '0/1\\6'` + "\n"))
	})
})

var _ = Describe("GetExternalClustersEnabledPluginNames", func() {
	falseVal := false

	It("includes plugins with nil Enabled (defaults to enabled)", func() {
		clusters := []ExternalCluster{
			{PluginConfiguration: &PluginConfiguration{Name: "plugin-a"}},
		}
		Expect(GetExternalClustersEnabledPluginNames(clusters)).To(ConsistOf("plugin-a"))
	})

	It("excludes plugins with Enabled=false", func() {
		clusters := []ExternalCluster{
			{PluginConfiguration: &PluginConfiguration{Name: "plugin-a", Enabled: &falseVal}},
		}
		Expect(GetExternalClustersEnabledPluginNames(clusters)).To(BeEmpty())
	})

	It("excludes external clusters without a plugin configuration", func() {
		clusters := []ExternalCluster{
			{ConnectionParameters: map[string]string{"host": "pg.example.com"}},
		}
		Expect(GetExternalClustersEnabledPluginNames(clusters)).To(BeEmpty())
	})
})

var _ = Describe("Cluster admission error", func() {
	It("records the error in the phase but never reports it to the guard", func() {
		cluster := &Cluster{}
		cluster.SetAdmissionError("boom")
		Expect(cluster.Status.Phase).To(BeEquivalentTo(PhaseDefinitionInvalid))
		Expect(cluster.Status.PhaseReason).To(Equal("boom"))
		// The phase machinery, not the guard, clears the Cluster admission
		// error, so GetAdmissionError always returns an empty string.
		Expect(cluster.GetAdmissionError()).To(BeEmpty())
	})

	It("marks the cluster as not ready when the definition is invalid", func() {
		cluster := &Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Generation: 4,
			},
		}
		// Simulate a previously healthy cluster reporting Ready=True.
		meta.SetStatusCondition(&cluster.Status.Conditions, metav1.Condition{
			Type:    string(ConditionClusterReady),
			Status:  metav1.ConditionTrue,
			Reason:  string(ClusterReady),
			Message: "Cluster is Ready",
		})

		cluster.SetAdmissionError("boom")

		readyCondition := meta.FindStatusCondition(cluster.Status.Conditions, string(ConditionClusterReady))
		Expect(readyCondition).NotTo(BeNil())
		Expect(readyCondition.Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCondition.ObservedGeneration).To(Equal(int64(4)))
	})
})

var _ = Describe("IsInitialized", func() {
	It("returns false when the cluster has no conditions", func() {
		cluster := &Cluster{}
		Expect(cluster.IsInitialized()).To(BeFalse())
	})

	It("returns false when the Initialized condition is missing", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(ConditionBackup),
						Status: metav1.ConditionTrue,
						Reason: string(ConditionReasonLastBackupSucceeded),
					},
				},
			},
		}
		Expect(cluster.IsInitialized()).To(BeFalse())
	})

	It("returns true when the Initialized condition is True", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(ConditionInitialized),
						Status: metav1.ConditionTrue,
						Reason: string(BootstrapCompleted),
					},
				},
			},
		}
		Expect(cluster.IsInitialized()).To(BeTrue())
	})

	It("returns false when the Initialized condition is False and LatestGeneratedNode is zero", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(ConditionInitialized),
						Status: metav1.ConditionFalse,
						Reason: string(BootstrapPending),
					},
				},
			},
		}
		Expect(cluster.IsInitialized()).To(BeFalse())
	})

	It("returns true when the condition is absent but LatestGeneratedNode is non-zero (upgrade bridge)", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				LatestGeneratedNode: 3,
			},
		}
		Expect(cluster.IsInitialized()).To(BeTrue())
	})

	It("returns true when condition is False but LatestGeneratedNode is non-zero (upgrade bridge)", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				LatestGeneratedNode: 3,
				Conditions: []metav1.Condition{
					{
						Type:   string(ConditionInitialized),
						Status: metav1.ConditionFalse,
						Reason: string(BootstrapPending),
					},
				},
			},
		}
		Expect(cluster.IsInitialized()).To(BeTrue())
	})

	It("ignores the LastBackupSucceeded condition (regression guard)", func() {
		cluster := &Cluster{
			Status: ClusterStatus{
				Conditions: []metav1.Condition{
					{
						Type:   string(ConditionBackup),
						Status: metav1.ConditionTrue,
						Reason: string(ConditionReasonLastBackupSucceeded),
					},
					{
						Type:   string(ConditionInitialized),
						Status: metav1.ConditionFalse,
						Reason: string(BootstrapPending),
					},
				},
			},
		}
		Expect(cluster.IsInitialized()).To(BeFalse())
	})
})

var _ = Describe("FailureDomainKeys", func() {
	It("returns nil when no failure domain keys are configured", func() {
		sync := &SynchronousReplicaConfiguration{}
		Expect(sync.FailureDomainKeys()).To(BeNil())
	})

	It("returns the pod failure domain keys when only they are set", func() {
		sync := &SynchronousReplicaConfiguration{
			PodFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
		}
		Expect(sync.FailureDomainKeys()).To(Equal([]string{"topology.kubernetes.io/zone"}))
	})

	It("returns the node failure domain keys when only they are set", func() {
		sync := &SynchronousReplicaConfiguration{
			NodeFailureDomainKeys: []string{"topology.kubernetes.io/zone"},
		}
		Expect(sync.FailureDomainKeys()).To(Equal([]string{"topology.kubernetes.io/zone"}))
	})
})

var _ = Describe("Maintenance windows", func() {
	at := func(moment string) time.Time {
		GinkgoHelper()
		result, err := time.Parse(time.RFC3339, moment)
		Expect(err).ToNot(HaveOccurred())
		return result
	}

	// 2026-12-16 is a Wednesday, 2026-12-19 a Saturday, 2026-12-20 a Sunday
	weekend := MaintenanceWindow{DaysOfWeek: []int{0, 6}, StartAt: "02:00", EndAt: "08:00"}
	wednesdayNight := MaintenanceWindow{DaysOfWeek: []int{3}, StartAt: "22:00", EndAt: "04:00"}

	DescribeTable("GetNextUpdateTime",
		func(windows []MaintenanceWindow, now string, expected string) {
			cluster := &Cluster{Spec: ClusterSpec{MaintenanceWindows: windows}}
			Expect(cluster.GetNextUpdateTime(at(now))).To(BeTemporally("==", at(expected)))
		},
		Entry("is now without maintenance windows",
			nil, "2026-12-16T10:00:00Z", "2026-12-16T10:00:00Z"),
		Entry("is the start of the next window when none is open",
			[]MaintenanceWindow{weekend}, "2026-12-16T10:00:00Z", "2026-12-19T02:00:00Z"),
		Entry("is now at the very start of a window",
			[]MaintenanceWindow{weekend}, "2026-12-19T02:00:00Z", "2026-12-19T02:00:00Z"),
		Entry("is now just before the reserved time",
			[]MaintenanceWindow{weekend}, "2026-12-19T04:59:59Z", "2026-12-19T04:59:59Z"),
		Entry("is the next window from the reserved time on",
			[]MaintenanceWindow{weekend}, "2026-12-19T05:00:00Z", "2026-12-20T02:00:00Z"),
		Entry("is the same day of the following week after the last window of this one",
			[]MaintenanceWindow{weekend}, "2026-12-20T09:00:00Z", "2026-12-26T02:00:00Z"),
		Entry("is now in a window that started the day before",
			[]MaintenanceWindow{wednesdayNight}, "2026-12-17T00:59:00Z", "2026-12-17T00:59:00Z"),
		Entry("counts the reserved time of a window that started the day before",
			[]MaintenanceWindow{wednesdayNight}, "2026-12-17T01:00:00Z", "2026-12-23T22:00:00Z"),
		Entry("is the earliest start among the windows",
			[]MaintenanceWindow{weekend, wednesdayNight}, "2026-12-16T10:00:00Z", "2026-12-16T22:00:00Z"),
		Entry("is now when only one of the windows is open",
			[]MaintenanceWindow{weekend, wednesdayNight}, "2026-12-16T23:00:00Z", "2026-12-16T23:00:00Z"),
		Entry("reads the days and the times in UTC, whatever the zone of the passed moment",
			[]MaintenanceWindow{weekend}, "2026-12-19T03:30:00+05:00", "2026-12-19T02:00:00Z"),
		Entry("skips the months that are not listed",
			[]MaintenanceWindow{{DaysOfWeek: []int{6}, Months: []int{1, 7}, StartAt: "02:00", EndAt: "08:00"}},
			"2026-12-16T10:00:00Z", "2027-01-02T02:00:00Z"),
		Entry("goes to the next listed month after the last window of this one",
			[]MaintenanceWindow{{DaysOfWeek: []int{6}, Months: []int{1, 7}, StartAt: "02:00", EndAt: "08:00"}},
			"2027-01-30T05:00:00Z", "2027-07-03T02:00:00Z"),
		Entry("goes to the following year when the only listed month is over",
			[]MaintenanceWindow{{DaysOfWeek: []int{0}, Months: []int{1}, StartAt: "23:00", EndAt: "05:00"}},
			"2027-02-01T02:00:00Z", "2028-01-02T23:00:00Z"),
		Entry("keeps open in the following month a window that started in a listed one",
			[]MaintenanceWindow{{DaysOfWeek: []int{0}, Months: []int{1}, StartAt: "23:00", EndAt: "05:00"}},
			"2027-02-01T01:00:00Z", "2027-02-01T01:00:00Z"),
		Entry("finds the 29th of February",
			[]MaintenanceWindow{{DaysOfWeek: []int{2}, Months: []int{2}, StartAt: "22:00", EndAt: "04:00"}},
			"2028-02-23T12:00:00Z", "2028-02-29T22:00:00Z"),
		Entry("treats equal start and end as a window of one day",
			[]MaintenanceWindow{{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "02:00"}},
			"2026-12-19T22:59:00Z", "2026-12-19T22:59:00Z"),
		Entry("reserves the last hours of a window of one day too",
			[]MaintenanceWindow{{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "02:00"}},
			"2026-12-19T23:00:00Z", "2026-12-26T02:00:00Z"),
	)

	DescribeTable("IsUpdateAllowed",
		func(windows []MaintenanceWindow, now string, lastUpdate string, expected bool) {
			cluster := &Cluster{Spec: ClusterSpec{MaintenanceWindows: windows}}
			if lastUpdate != "" {
				cluster.Status.LastUpdateTimestamp = ptr.To(metav1.NewTime(at(lastUpdate)))
			}
			Expect(cluster.IsUpdateAllowed(at(now))).To(Equal(expected))
		},
		Entry("always, without maintenance windows",
			nil, "2026-12-18T12:00:00Z", "", true),
		Entry("in the first part of a window",
			[]MaintenanceWindow{weekend}, "2026-12-19T04:00:00Z", "", true),
		Entry("not outside of the windows",
			[]MaintenanceWindow{weekend}, "2026-12-18T12:00:00Z", "", false),
		Entry("not outside of the windows, even right after an update",
			[]MaintenanceWindow{weekend}, "2026-12-18T12:00:00Z", "2026-12-18T11:59:00Z", false),
		Entry("not in the reserved time of a cluster that was never updated",
			[]MaintenanceWindow{weekend}, "2026-12-19T06:00:00Z", "", false),
		Entry("not in the reserved time when the last update belongs to an earlier window",
			[]MaintenanceWindow{weekend}, "2026-12-19T06:00:00Z", "2026-12-12T03:00:00Z", false),
		Entry("not in the reserved time when the last update came right before the window",
			[]MaintenanceWindow{weekend}, "2026-12-19T06:00:00Z", "2026-12-19T01:59:59Z", false),
		Entry("in the reserved time when the update started with the window",
			[]MaintenanceWindow{weekend}, "2026-12-19T06:00:00Z", "2026-12-19T02:00:00Z", true),
		Entry("in the reserved time when the update went on in it",
			[]MaintenanceWindow{weekend}, "2026-12-19T07:59:59Z", "2026-12-19T06:00:00Z", true),
		Entry("not when the window is over",
			[]MaintenanceWindow{weekend}, "2026-12-19T08:00:00Z", "2026-12-19T03:00:00Z", false),
		Entry("in the reserved time of a window that started the day before",
			[]MaintenanceWindow{wednesdayNight}, "2026-12-17T03:00:00Z", "2026-12-16T23:00:00Z", true),
		Entry("in the reserved time of a window when another one allows an update to start",
			[]MaintenanceWindow{weekend, {DaysOfWeek: []int{6}, StartAt: "05:00", EndAt: "11:00"}},
			"2026-12-19T06:00:00Z", "", true),
		Entry("in the reserved time of two windows, for an update started in the one still open",
			[]MaintenanceWindow{
				{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "10:00"},
				{DaysOfWeek: []int{6}, StartAt: "06:00", EndAt: "12:00"},
			},
			"2026-12-19T09:30:00Z", "2026-12-19T05:00:00Z", true),
		Entry("not in the reserved time of a window, for an update started in one that is over",
			[]MaintenanceWindow{
				{DaysOfWeek: []int{6}, StartAt: "02:00", EndAt: "10:00"},
				{DaysOfWeek: []int{6}, StartAt: "06:00", EndAt: "12:00"},
			},
			"2026-12-19T11:00:00Z", "2026-12-19T05:00:00Z", false),
	)

	DescribeTable("GetLength",
		func(startAt, endAt string, expected time.Duration) {
			Expect(MaintenanceWindow{StartAt: startAt, EndAt: endAt}.GetLength()).To(Equal(expected))
		},
		Entry("inside one day", "02:00", "08:30", 6*time.Hour+30*time.Minute),
		Entry("across midnight", "22:00", "04:00", 6*time.Hour),
		Entry("with equal start and end", "02:00", "02:00", 24*time.Hour),
		Entry("ending one minute before it starts", "02:00", "01:59", 23*time.Hour+59*time.Minute),
	)
})

var _ = Describe("GetPGDataMajorVersion", func() {
	It("is the requested major version while the status has no image information", func() {
		cluster := &Cluster{Spec: ClusterSpec{ImageName: "postgres:18.1"}}
		Expect(cluster.GetPGDataMajorVersion()).To(Equal(18))
	})

	It("is the one of the data while a major version upgrade is requested", func() {
		cluster := &Cluster{
			Spec: ClusterSpec{ImageName: "postgres:18.1"},
			Status: ClusterStatus{
				PGDataImageInfo: &ImageInfo{Image: "postgres:17.6", MajorVersion: 17},
			},
		}
		Expect(cluster.GetPGDataMajorVersion()).To(Equal(17))
		Expect(cluster.GetPostgresqlMajorVersion()).To(Equal(18))
	})
})
