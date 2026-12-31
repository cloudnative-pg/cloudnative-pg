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
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cloudnative-pg/barman-cloud/pkg/api"
	"github.com/cloudnative-pg/machinery/pkg/image/reference"
	pgversion "github.com/cloudnative-pg/machinery/pkg/postgres/version"
	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/internal/testutils/pgversions"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/versions"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("bootstrap methods validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if there isn't a configuration", func() {
		emptyCluster := &apiv1.Cluster{}
		result := v.validateBootstrapMethod(emptyCluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if we are using initdb", func() {
		initdbCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
			},
		}
		result := v.validateBootstrapMethod(initdbCluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if we are using recovery", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{},
				},
			},
		}
		result := v.validateBootstrapMethod(recoveryCluster)
		Expect(result).To(BeEmpty())
	})

	It("complains where there are two active bootstrap methods", func() {
		invalidCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{},
					InitDB:   &apiv1.BootstrapInitDB{},
				},
			},
		}
		result := v.validateBootstrapMethod(invalidCluster)
		Expect(result).To(HaveLen(1))
	})
})

var _ = Describe("certificates options validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if there isn't a configuration", func() {
		emptyCluster := &apiv1.Cluster{}
		result := v.validateCerts(emptyCluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if you specify some valid secret names", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Certificates: &apiv1.CertificatesConfiguration{
					ServerCASecret:  "test-server-ca",
					ServerTLSSecret: "test-server-tls",
				},
			},
		}
		result := v.validateCerts(cluster)
		Expect(result).To(BeEmpty())
	})

	It("does complain if you specify the TLS secret and not the CA", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Certificates: &apiv1.CertificatesConfiguration{
					ServerTLSSecret: "test-server-tls",
				},
			},
		}
		result := v.validateCerts(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("does complain if you specify the TLS secret and AltDNSNames is not empty", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Certificates: &apiv1.CertificatesConfiguration{
					ServerCASecret:    "test-server-ca",
					ServerTLSSecret:   "test-server-tls",
					ServerAltDNSNames: []string{"dns-name"},
				},
			},
		}
		result := v.validateCerts(cluster)
		Expect(result).To(HaveLen(1))
	})
})

var _ = Describe("initdb options validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if there isn't a configuration", func() {
		emptyCluster := &apiv1.Cluster{}
		result := v.validateInitDB(emptyCluster)
		Expect(result).To(BeEmpty())
	})

	It("complains if you specify the database name but not the owner", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complains if you specify the owner but not the database name", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Owner: "app",
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("doesn't complain if you specify both database name and owner user", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(BeEmpty())
	})

	It("complain if key is missing in the secretRefs", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						PostInitApplicationSQLRefs: &apiv1.SQLRefs{
							SecretRefs: []apiv1.SecretKeySelector{
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "secret1"},
								},
							},
						},
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complain if name is missing in the secretRefs", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						PostInitApplicationSQLRefs: &apiv1.SQLRefs{
							SecretRefs: []apiv1.SecretKeySelector{
								{
									Key: "key",
								},
							},
						},
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complain if key is missing in the configMapRefs", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						PostInitApplicationSQLRefs: &apiv1.SQLRefs{
							ConfigMapRefs: []apiv1.ConfigMapKeySelector{
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "configmap1"},
								},
							},
						},
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complain if name is missing in the configMapRefs", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						PostInitApplicationSQLRefs: &apiv1.SQLRefs{
							ConfigMapRefs: []apiv1.ConfigMapKeySelector{
								{
									Key: "key",
								},
							},
						},
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("doesn't complain if configmapRefs and secretRefs are valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						PostInitApplicationSQLRefs: &apiv1.SQLRefs{
							ConfigMapRefs: []apiv1.ConfigMapKeySelector{
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "configmap1"},
									Key:                  "key",
								},
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "configmap2"},
									Key:                  "key",
								},
							},
							SecretRefs: []apiv1.SecretKeySelector{
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "secret1"},
									Key:                  "key",
								},
								{
									LocalObjectReference: apiv1.LocalObjectReference{Name: "secret2"},
									Key:                  "key",
								},
							},
						},
					},
				},
			},
		}

		result := v.validateInitDB(cluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if superuser secret it's empty", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{},
		}

		result := v.validateSuperuserSecret(cluster)

		Expect(result).To(BeEmpty())
	})

	It("complains if superuser secret name it's empty", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				SuperuserSecret: &apiv1.LocalObjectReference{
					Name: "",
				},
			},
		}

		result := v.validateSuperuserSecret(cluster)
		Expect(result).To(HaveLen(1))
	})
})

var _ = Describe("ImagePullPolicy validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if the imagePullPolicy isn't valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImagePullPolicy: "wrong",
			},
		}

		result := v.validateImagePullPolicy(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("does not complain if the imagePullPolicy is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImagePullPolicy: "Always",
			},
		}

		result := v.validateImagePullPolicy(cluster)
		Expect(result).To(BeEmpty())
	})
})

var _ = Describe("Image name validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if the user simply accept the default", func() {
		var cluster apiv1.Cluster
		Expect(v.validateImageName(&cluster)).To(BeEmpty())

		// Let's apply the defaulting webhook, too
		cluster.Default()
		Expect(v.validateImageName(&cluster)).To(BeEmpty())
	})

	It("complains when the 'latest' tag is detected", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:latest",
			},
		}
		Expect(v.validateImageName(cluster)).To(HaveLen(1))
	})

	It("doesn't complain when a alpha tag is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:15alpha1",
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("doesn't complain when a beta tag is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:15beta1",
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("doesn't complain when a release candidate tag is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:15rc1",
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("complains when only the sha is passed", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres@sha256:cff94de382ca538861622bbe84cfe03f44f307a9846a5c5eda672cf4dc692866",
			},
		}
		Expect(v.validateImageName(cluster)).To(HaveLen(1))
	})

	It("doesn't complain if the tag is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: pgversions.CurrentImage,
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("doesn't complain if the tag is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: pgversions.CurrentImage + "-1",
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("doesn't complain if the tag is valid and has sha", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: pgversions.CurrentImage + "@sha256:cff94de382ca538861622bbe84cfe03f44f307a9846a5c5eda672cf4dc692866",
			},
		}
		Expect(v.validateImageName(cluster)).To(BeEmpty())
	})

	It("complain when the tag name is not a PostgreSQL version", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:test_12",
			},
		}
		Expect(v.validateImageName(cluster)).To(HaveLen(1))
	})
})

var _ = DescribeTable("parsePostgresQuantityValue",
	func(value string, parsedValue resource.Quantity, expectError bool) {
		quantity, err := parsePostgresQuantityValue(value)
		if !expectError {
			Expect(quantity, err).Should(BeComparableTo(parsedValue))
		} else {
			Expect(err).Should(HaveOccurred())
		}
	},
	Entry("bare", "1", resource.MustParse("1Mi"), false),
	Entry("B", "1B", resource.MustParse("1"), false),
	Entry("kB", "1kB", resource.MustParse("1Ki"), false),
	Entry("MB", "1MB", resource.MustParse("1Mi"), false),
	Entry("GB", "1GB", resource.MustParse("1Gi"), false),
	Entry("TB", "1TB", resource.MustParse("1Ti"), false),
	Entry("spaceB", "1 B", resource.MustParse("1"), false),
	Entry("spaceMB", "1 MB", resource.MustParse("1Mi"), false),
	Entry("reject kb", "1kb", resource.Quantity{}, true),
	Entry("reject Mb", "1Mb", resource.Quantity{}, true),
	Entry("reject G", "1G", resource.Quantity{}, true),
	Entry("reject random unit", "1random", resource.Quantity{}, true),
	Entry("reject non-numeric", "non-numeric", resource.Quantity{}, true),
)

var _ = Describe("configuration change validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("accepts well-formed parameter names, including namespaced custom GUCs", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"work_mem":                      "16MB",
						"auto_explain.log_min_duration": "100ms",
						"some$ext.param$1":              "value",
						"DateStyle":                     "ISO, DMY",
					},
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())
	})

	DescribeTable("rejects allow_alter_system, which is controlled by enableAlterSystem",
		func(image string) {
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: image,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"allow_alter_system": "on",
						},
					},
					StorageConfiguration: apiv1.StorageConfiguration{
						Size: "10Gi",
					},
				},
			}
			errs := v.validateConfiguration(clusterNew)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(Equal("spec.postgresql.parameters.allow_alter_system"))
			Expect(errs[0].Detail).To(ContainSubstring("Can't set fixed configuration parameter"))
		},
		Entry("with PostgreSQL 17, which has the parameter", "ghcr.io/cloudnative-pg/postgresql:17.0"),
		Entry("with PostgreSQL 16, which doesn't", "ghcr.io/cloudnative-pg/postgresql:16.0"),
	)

	It("ignores the case of the name when looking for fixed parameters", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"Archive_Command": "/bin/true",
						// same value as the operator's, so accepted
						"Archive_Mode": "on",
					},
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		errs := v.validateConfiguration(clusterNew)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("spec.postgresql.parameters.Archive_Command"))
		Expect(errs[0].Detail).To(ContainSubstring("Can't set fixed configuration parameter"))
	})

	DescribeTable("reports an invalid value whatever the case of the parameter name",
		func(parameters map[string]string, instances int, expectedField string, expectedBadValue any) {
			// No SetDefaults(): after it, a mixed-case name of a parameter
			// the operator sets by default is ignored
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances:             instances,
					PostgresConfiguration: apiv1.PostgresConfiguration{Parameters: parameters},
					StorageConfiguration:  apiv1.StorageConfiguration{Size: "10Gi"},
				},
			}
			errs := v.validateConfiguration(cluster)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Field).To(Equal(expectedField))
			Expect(errs[0].BadValue).To(Equal(expectedBadValue))
		},
		Entry("min_wal_size", map[string]string{"Min_Wal_Size": "xxx"}, 1,
			"spec.postgresql.parameters.min_wal_size", "xxx"),
		Entry("max_wal_size", map[string]string{"Max_Wal_Size": "xxx"}, 1,
			"spec.postgresql.parameters.max_wal_size", "xxx"),
		Entry("shared_buffers", map[string]string{"Shared_Buffers": "xxx"}, 1,
			"spec.postgresql.parameters.shared_buffers", "shared_buffers"),
		Entry("hot_standby_feedback", map[string]string{"Hot_Standby_Feedback": "xxx"}, 1,
			"spec.postgresql.parameters.hot_standby_feedback", "xxx"),
		Entry("sync_replication_slots", map[string]string{"Sync_Replication_Slots": "xxx"}, 1,
			"spec.postgresql.parameters.sync_replication_slots", "xxx"),
		Entry("wal_log_hints disabled with more than one instance", map[string]string{"Wal_Log_Hints": "off"}, 3,
			"spec.postgresql.parameters.wal_log_hints", "off"),
	)

	DescribeTable("requires max_wal_senders at 0 with minimal wal_level, whatever the case of its name",
		func(maxWalSenders string, expectedFields []string) {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{utils.SkipWalArchiving: "enabled"},
				},
				Spec: apiv1.ClusterSpec{
					Instances: 1,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_level":       walLevelMinimal,
							"Max_Wal_Senders": maxWalSenders,
						},
					},
					StorageConfiguration: apiv1.StorageConfiguration{Size: "10Gi"},
				},
			}
			cluster.SetDefaults()

			errs := v.validateConfiguration(cluster)
			fields := make([]string, len(errs))
			for i := range errs {
				fields[i] = errs[i].Field
			}
			Expect(fields).To(ConsistOf(expectedFields))
		},
		Entry("accepts 0", "0", nil),
		Entry("rejects 1", "1", []string{"spec.postgresql.parameters.max_wal_senders"}),
	)

	It("rejects the change of a mixed-case wal_level to minimal", func() {
		// No SetDefaults(): after it, the lowercase default would win
		build := func(walLevel string) *apiv1.Cluster {
			return &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{"Wal_Level": walLevel},
					},
				},
			}
		}
		errs := v.validateWALLevelChange(build(walLevelMinimal), build("replica"))
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("spec.postgresql.parameters.wal_level"))
		Expect(errs[0].Detail).To(ContainSubstring("(from replica)"))
	})

	It("warns about a mixed-case shared_buffers without unit", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{"Shared_Buffers": "1024"},
				},
			},
		}
		warnings := getSharedBuffersWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("shared_buffers"))
	})

	Context("with several spellings of a parameter name", func() {
		build := func(parameters map[string]string) *apiv1.Cluster {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					PostgresConfiguration: apiv1.PostgresConfiguration{Parameters: parameters},
					StorageConfiguration:  apiv1.StorageConfiguration{Size: "10Gi"},
				},
			}
			// the operator adds its default parameters, in lowercase
			cluster.SetDefaults()
			return cluster
		}
		warning := func(loser, winner string) string {
			return "spec.postgresql.parameters." + loser + " is ignored: the parameter is also set as `" +
				winner + "`, which PostgreSQL uses. Use only one name, in lowercase. " +
				"Future releases will reject this configuration."
		}

		DescribeTable("warns once for each spelling that PostgreSQL ignores",
			func(parameters map[string]string, expected admission.Warnings) {
				Expect(getParameterNameCaseWarnings(build(parameters))).To(Equal(expected))
			},
			Entry("an operator default", map[string]string{"Archive_Timeout": "1min"},
				admission.Warnings{warning("Archive_Timeout", "archive_timeout")}),
			Entry("the lowercase name", map[string]string{"Work_Mem": "8MB", "work_mem": "4MB"},
				admission.Warnings{warning("Work_Mem", "work_mem")}),
			Entry("no lowercase name", map[string]string{"Work_Mem": "8MB", "WORK_MEM": "4MB"},
				admission.Warnings{warning("WORK_MEM", "Work_Mem")}),
			Entry("three spellings, sorted",
				map[string]string{"Work_Mem": "8MB", "WORK_MEM": "4MB", "work_mem": "2MB"},
				admission.Warnings{warning("WORK_MEM", "work_mem"), warning("Work_Mem", "work_mem")}),
			Entry("a single mixed-case spelling", map[string]string{"Work_Mem": "8MB"}, nil),
			Entry("invalid names, rejected by the validation",
				map[string]string{"Work-Mem": "8MB", "work-mem": "4MB"}, nil),
		)

		It("returns the warning from the admission warnings", func() {
			cluster := build(map[string]string{"Archive_Timeout": "1min"})
			Expect(v.getAdmissionWarnings(cluster)).To(ContainElement(warning("Archive_Timeout", "archive_timeout")))
		})
	})

	DescribeTable("rejects a parameter name that could inject a directive",
		func(key string) {
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							key: "/bin/evil",
						},
					},
					StorageConfiguration: apiv1.StorageConfiguration{
						Size: "10Gi",
					},
				},
			}
			errs := v.validateConfiguration(clusterNew)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(HavePrefix("spec.postgresql.parameters"))
		},
		Entry("leading comment then newline", "#\narchive_command"),
		Entry("valid name with a trailing newline injection", "archive_command\nrestart_after = 0"),
		Entry("carriage return", "archive_command\rrestart_after = 0"),
	)

	DescribeTable("rejects a malformed parameter name",
		func(key string) {
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							key: "value",
						},
					},
					StorageConfiguration: apiv1.StorageConfiguration{
						Size: "10Gi",
					},
				},
			}
			errs := v.validateConfiguration(clusterNew)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(HavePrefix("spec.postgresql.parameters"))
		},
		// The end anchor in the name regex matches end-of-text, not end-of-line,
		// so a trailing newline is caught even though it carries no injected directive.
		Entry("trailing newline", "archive_command\n"),
		Entry("embedded NUL byte", "work_mem\x00"),
		Entry("equals sign", "work_mem=128MB"),
		Entry("leading whitespace", " work_mem"),
		Entry("space in the middle", "work mem"),
		Entry("hash character", "work#mem"),
		Entry("empty string", ""),
	)

	It("produces no error when WAL size settings are correct", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "80MB",
						"max_wal_size": "1024",
					},
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "1500",
						"max_wal_size": "2 GB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "3Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "1.5GB",
						"max_wal_size": "2000",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"max_wal_size": "1GB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "100MB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{},
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())
	})

	It("produces one complaint when min_wal_size is bigger than max_wal_size", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "1500",
						"max_wal_size": "1GB",
					},
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "2Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "2G",
						"max_wal_size": "1GB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "4Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))
	})

	It("produces one complaint when max_wal_size is bigger than WAL storage", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"max_wal_size": "2GB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "1G",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "4Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "80MB",
						"max_wal_size": "1500",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "1G",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "4Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))
	})

	It("produces two complaints when min_wal_size is bigger than WAL storage and max_wal_size", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "3GB",
						"max_wal_size": "1GB",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(2))
	})

	It("complains about invalid value for min_wal_size and max_wal_size", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "xxx",
						"max_wal_size": "1GB",
					},
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "80",
						"max_wal_size": "1Gb",
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))
	})

	It("doesn't compare default values for min_wal_size and max_wal_size with WalStorage", func() {
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "100Mi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(BeEmpty())

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"min_wal_size": "1.5GB", // default for max_wal_size is 1GB
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))

		clusterNew = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"max_wal_size": "70M", // default for min_wal_size is 80M
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "2Gi",
				},
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "4Gi",
				},
			},
		}
		Expect(v.validateConfiguration(clusterNew)).To(HaveLen(1))
	})

	It("should detect an invalid `shared_buffers` value", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"shared_buffers": "invalid",
					},
				},
			},
		}

		Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
	})

	It("should reject minimal wal_level when backup is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
	})

	It("should allow replica wal_level when backup is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": "replica",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(BeEmpty())
	})

	It("should allow logical wal_level when backup is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{
						BarmanCredentials: apiv1.BarmanCredentials{
							AWS: &apiv1.S3Credentials{},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": "logical",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(BeEmpty())
	})

	It("should reject minimal wal_level when instances is greater than one", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}

		Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
	})

	It("should allow replica wal_level when instances is greater than one", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": "replica",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(BeEmpty())
	})

	It("should allow logical wal_level when instances is greater than one", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": "logical",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(BeEmpty())
	})

	It("should reject an unknown wal_level value", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": "test",
					},
				},
			},
		}

		errs := v.validateConfiguration(cluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Detail).To(ContainSubstring("unrecognized `wal_level` value - allowed values"))
	})

	It("should reject minimal if it is a replica cluster", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}
		Expect(cluster.IsReplica()).To(BeTrue())
		Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
	})

	It("should allow minimal wal_level with one instance and without archive mode", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(BeEmpty())
	})

	It("should disallow minimal wal_level with one instance, without max_wal_senders being specified", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level": walLevelMinimal,
					},
				},
			},
		}
		Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
	})

	It("rejects PostgreSQL version lower than 13", func() {
		v := &ClusterCustomValidator{}

		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:12",
			},
		}

		result := v.validateConfiguration(cluster)

		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.imageName"))
		Expect(result[0].Detail).To(ContainSubstring("Unsupported PostgreSQL version"))
		Expect(result[0].Detail).To(ContainSubstring("Versions 13 or newer are supported"))
	})

	It("should disallow changing wal_level to minimal for existing clusters", func() {
		oldCluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"max_wal_senders": "0",
					},
				},
			},
		}
		oldCluster.Default()

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}
		Expect(v.validateWALLevelChange(cluster, oldCluster)).To(HaveLen(1))
	})

	It("should allow retaining wal_level to minimal for existing clusters", func() {
		oldCluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
					},
				},
			},
		}
		oldCluster.Default()

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipWalArchiving: "enabled",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 1,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"wal_level":       walLevelMinimal,
						"max_wal_senders": "0",
						"shared_buffers":  "512MB",
					},
				},
			},
		}
		Expect(v.validateWALLevelChange(cluster, oldCluster)).To(BeEmpty())
	})

	It("complains when changing image and settings simultaneously if PrimaryUpdateMethodSwitchover", func() {
		clusterOld := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: pgversions.PreviousOlderImage,
			},
		}
		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateMethod: apiv1.PrimaryUpdateMethodSwitchover,
				ImageName:           pgversions.PreviousImage,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"shared_buffers": "4G",
					},
				},
			},
		}
		Expect(v.validateConfigurationChange(clusterNew, clusterOld)).To(HaveLen(1))
	})

	Describe("wal_log_hints", func() {
		It("should reject wal_log_hints set to an invalid value", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 1,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_log_hints": "foo",
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).To(HaveLen(1))
		})

		It("should allow wal_log_hints set to off for clusters having just one instance", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						utils.SkipWalArchiving: "enabled",
					},
				},
				Spec: apiv1.ClusterSpec{
					Instances: 1,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_log_hints": "off",
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).To(BeEmpty())
		})

		It("should not allow wal_log_hints set to off for clusters having more than one instance", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						utils.SkipWalArchiving: "enabled",
					},
				},
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_log_hints": "off",
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).ToNot(BeEmpty())
		})

		It("should allow wal_log_hints set to on for clusters having just one instance", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						utils.SkipWalArchiving: "enabled",
					},
				},
				Spec: apiv1.ClusterSpec{
					Instances: 1,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_log_hints": "on",
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).To(BeEmpty())
		})

		It("should not allow wal_log_hints set to on for clusters having more than one instance", func() {
			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						utils.SkipWalArchiving: "enabled",
					},
				},
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Parameters: map[string]string{
							"wal_log_hints": "true",
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).To(BeEmpty())
		})
	})
})

var _ = Describe("validate image name change", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	Context("using image name", func() {
		It("doesn't complain with no changes", func() {
			defaultVersion, err := pgversion.FromTag(reference.New(versions.DefaultImageName).Tag)
			Expect(err).ToNot(HaveOccurred())
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
				Status: apiv1.ClusterStatus{
					Image: versions.DefaultImageName,
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        versions.DefaultImageName,
						MajorVersion: int(defaultVersion.Major()),
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})

		It("complains if it can't upgrade between mayor versions", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.CurrentImage,
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        pgversions.CurrentImage,
						MajorVersion: pgversions.CurrentMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.PreviousImage,
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})

		It("doesn't complain if image change is valid", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.PreviousImage,
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        pgversions.PreviousImage,
						MajorVersion: pgversions.PreviousMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.PreviousOlderImage,
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})
	})
	Context("using image catalog", func() {
		It("complains on major downgrades", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.CurrentMajor,
					},
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        "test",
						MajorVersion: pgversions.CurrentMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.PreviousMajor,
					},
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})
	})
	Context("changing from imageName to imageCatalogRef", func() {
		It("doesn't complain when the major is the same", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.CurrentImage,
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        pgversions.CurrentImage,
						MajorVersion: pgversions.CurrentMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.CurrentMajor,
					},
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})
		It("complains on major downgrades", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.CurrentImage,
				},
				Status: apiv1.ClusterStatus{
					Image: pgversions.CurrentImage,
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        pgversions.CurrentImage,
						MajorVersion: pgversions.CurrentMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.PreviousMajor,
					},
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})
		It("complains going from default imageName to different major imageCatalogRef", func() {
			defaultVersion, err := pgversion.FromTag(reference.New(versions.DefaultImageName).Tag)
			Expect(err).ToNot(HaveOccurred())
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
				Status: apiv1.ClusterStatus{
					Image: versions.DefaultImageName,
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        versions.DefaultImageName,
						MajorVersion: int(defaultVersion.Major()),
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.PreviousMajor,
					},
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})
		It("doesn't complain going from default imageName to same major imageCatalogRef", func() {
			defaultImageRef := reference.New(versions.DefaultImageName)
			version, err := pgversion.FromTag(defaultImageRef.Tag)
			Expect(err).ToNot(HaveOccurred())
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: int(version.Major()),
					},
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})
	})

	Context("changing from imageCatalogRef to imageName", func() {
		It("doesn't complain when the major is the same", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.PreviousMajor,
					},
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        "test",
						MajorVersion: pgversions.PreviousMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.PreviousImage,
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})
		It("complains on major downgrades", func() {
			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: pgversions.CurrentMajor,
					},
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        "test",
						MajorVersion: pgversions.CurrentMajor,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageName: pgversions.PreviousImage,
				},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})
		It("complains going from imageCatalogRef to lower major default imageName", func() {
			defaultVersion, err := pgversion.FromTag(reference.New(versions.DefaultImageName).Tag)
			Expect(err).ToNot(HaveOccurred())
			higherVersion := int(defaultVersion.Major()) + 1

			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: higherVersion,
					},
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        "test",
						MajorVersion: higherVersion,
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(HaveLen(1))
		})
		It("doesn't complain going from imageCatalogRef to same major default imageName", func() {
			imageNameRef := reference.New(versions.DefaultImageName)
			version, err := pgversion.FromTag(imageNameRef.Tag)
			Expect(err).ToNot(HaveOccurred())

			clusterOld := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					ImageCatalogRef: &apiv1.ImageCatalogRef{
						TypedLocalObjectReference: corev1.TypedLocalObjectReference{
							Name: "test",
							Kind: "ImageCatalog",
						},
						Major: int(version.Major()),
					},
				},
				Status: apiv1.ClusterStatus{
					Image: "test",
					PGDataImageInfo: &apiv1.ImageInfo{
						Image:        "test",
						MajorVersion: int(version.Major()),
					},
				},
			}
			clusterNew := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{},
			}
			Expect(v.validateImageChange(clusterNew, clusterOld)).To(BeEmpty())
		})
	})
})

var _ = Describe("recovery target", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("is mutually exclusive", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "1/1",
							TargetTime:      "2021-09-01 10:22:47.000000+06",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
	})

	It("Requires BackupID to perform PITR with TargetName", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							BackupID:        "20220616T031500",
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "restore_point_1",
							TargetLSN:       "",
							TargetTime:      "",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
	})

	It("Fails when no BackupID is provided to perform PITR with TargetXID", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							BackupID:        "",
							TargetTLI:       "",
							TargetXID:       "1234",
							TargetName:      "",
							TargetLSN:       "",
							TargetTime:      "",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
	})

	It("TargetTime's format as `YYYY-MM-DD HH24:MI:SS.FF6TZH` is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "",
							TargetTime:      "2021-09-01 10:22:47.000000+06",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
	})

	It("TargetTime's format as YYYY-MM-DD HH24:MI:SS.FF6TZH:TZM` is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "",
							TargetTime:      "2021-09-01 10:22:47.000000+06:00",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
	})

	It("TargetTime's format as YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM` is invalid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "",
							TargetTime:      "2021-09-01 10:22:47.000000 +06:00",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
	})

	It("raises errors for invalid LSN", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "28734982739847293874823974928738423/987429837498273498723984723",
							TargetTime:      "",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
	})

	It("valid LSN", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTLI:       "",
							TargetXID:       "",
							TargetName:      "",
							TargetLSN:       "1/1",
							TargetTime:      "",
							TargetImmediate: nil,
							Exclusive:       nil,
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
	})

	It("can be specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							TargetTime: "2020-01-01 01:01:00",
						},
					},
				},
			},
		}

		Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
	})

	When("recoveryTLI is specified", func() {
		It("allows 'latest'", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								TargetTLI: "latest",
							},
						},
					},
				},
			}
			Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
		})

		It("allows a positive integer", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								TargetTLI: "23",
							},
						},
					},
				},
			}
			Expect(v.validateRecoveryTarget(cluster)).To(BeEmpty())
		})

		It("prevents 0 value", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								TargetTLI: "0",
							},
						},
					},
				},
			}
			Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
		})

		It("prevents negative values", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								TargetTLI: "-5",
							},
						},
					},
				},
			}
			Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
		})

		It("prevents everything else beside the empty string", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								TargetTLI: "I don't remember",
							},
						},
					},
				},
			}
			Expect(v.validateRecoveryTarget(cluster)).To(HaveLen(1))
		})
	})

	When("TargetXID is specified", func() {
		recoveryTargetWith := func(xid string) *apiv1.Cluster {
			return &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								BackupID:  "backup-id",
								TargetXID: xid,
							},
						},
					},
				},
			}
		}

		It("accepts a non-negative integer", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("1234"))).To(BeEmpty())
		})

		It("rejects a non-numeric value", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("not-a-number"))).To(HaveLen(1))
		})

		It("rejects an LSN-shaped value", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("1/1"))).To(HaveLen(1))
		})

		It("rejects a negative value", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("-1"))).To(HaveLen(1))
		})

		It("accepts the largest 32-bit XID", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("4294967295"))).To(BeEmpty())
		})

		It("rejects a value above 2^32-1 to avoid silent epoch truncation", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("4294967296"))).To(HaveLen(1))
		})
	})

	When("TargetName is specified", func() {
		recoveryTargetWith := func(name string) *apiv1.Cluster {
			return &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							RecoveryTarget: &apiv1.RecoveryTarget{
								BackupID:   "backup-id",
								TargetName: name,
							},
						},
					},
				},
			}
		}

		It("accepts an arbitrary printable string", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("my'restore point"))).To(BeEmpty())
		})

		It("rejects an embedded newline", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("line1\nline2"))).To(HaveLen(1))
		})

		It("rejects an embedded NUL byte", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("a\x00b"))).To(HaveLen(1))
		})

		It("rejects a DEL byte", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith("a\x7fb"))).To(HaveLen(1))
		})

		It("accepts a 63-byte name", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith(strings.Repeat("a", 63)))).To(BeEmpty())
		})

		It("rejects a 64-byte name", func() {
			Expect(v.validateRecoveryTarget(recoveryTargetWith(strings.Repeat("a", 64)))).To(HaveLen(1))
		})
	})
})

var _ = Describe("primary update strategy", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("allows 'unsupervised'", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateStrategy: apiv1.PrimaryUpdateStrategyUnsupervised,
				Instances:             3,
			},
		}
		Expect(v.validatePrimaryUpdateStrategy(cluster)).To(BeEmpty())
	})

	It("allows 'supervised'", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateStrategy: apiv1.PrimaryUpdateStrategySupervised,
				Instances:             3,
			},
		}
		Expect(v.validatePrimaryUpdateStrategy(cluster)).To(BeEmpty())
	})

	It("prevents 'supervised' for single-instance clusters", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateStrategy: apiv1.PrimaryUpdateStrategySupervised,
				Instances:             1,
			},
		}
		Expect(v.validatePrimaryUpdateStrategy(cluster)).ToNot(BeEmpty())
	})

	It("allows 'unsupervised' for single-instance clusters", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateStrategy: apiv1.PrimaryUpdateStrategyUnsupervised,
				Instances:             1,
			},
		}
		Expect(v.validatePrimaryUpdateStrategy(cluster)).To(BeEmpty())
	})

	It("prevents everything else", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryUpdateStrategy: "maybe",
				Instances:             3,
			},
		}
		Expect(v.validatePrimaryUpdateStrategy(cluster)).ToNot(BeEmpty())
	})
})

var _ = Describe("Number of synchronous replicas", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	Context("new-style configuration", func() {
		It("can't have both new-style configuration and legacy one", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MinSyncReplicas: 1,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: 2,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Synchronous: &apiv1.SynchronousReplicaConfiguration{
							Number: 2,
						},
					},
				},
			}
			Expect(v.validateConfiguration(cluster)).ToNot(BeEmpty())
		})
	})

	Context("legacy configuration", func() {
		It("should be a positive integer", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: -3,
				},
			}
			Expect(v.validateMaxSyncReplicas(cluster)).ToNot(BeEmpty())
		})

		It("should not be equal than the number of replicas", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: 3,
				},
			}
			Expect(v.validateMaxSyncReplicas(cluster)).ToNot(BeEmpty())
		})

		It("should not be greater than the number of replicas", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: 5,
				},
			}
			Expect(v.validateMaxSyncReplicas(cluster)).ToNot(BeEmpty())
		})

		It("can be zero", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: 0,
				},
			}
			Expect(v.validateMaxSyncReplicas(cluster)).To(BeEmpty())
		})

		It("can be lower than the number of replicas", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
					MaxSyncReplicas: 2,
				},
			}
			Expect(v.validateMaxSyncReplicas(cluster)).To(BeEmpty())
		})
	})
})

var _ = Describe("validatePrimaryLease", func() {
	var v *ClusterCustomValidator

	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("is valid when the stanza is omitted", func() {
		cluster := &apiv1.Cluster{}
		Expect(v.validatePrimaryLease(cluster)).To(BeEmpty())
	})

	It("is valid with the default timings", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds: ptr.To(int32(apiv1.DefaultPrimaryLeaseDurationSeconds)),
					RenewDeadlineSeconds: ptr.To(int32(apiv1.DefaultPrimaryLeaseRenewDeadlineSeconds)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).To(BeEmpty())
	})

	It("rejects a lease duration not greater than the renew deadline", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds: ptr.To(int32(10)),
					RenewDeadlineSeconds: ptr.To(int32(10)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).ToNot(BeEmpty())
	})

	It("validates a partially-specified stanza against the defaults", func() {
		// Only renewDeadline is set; leaseDuration falls back to the default (15),
		// which is still greater than the configured renew deadline.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					RenewDeadlineSeconds: ptr.To(int32(8)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).To(BeEmpty())

		// A renew deadline at or above the default lease duration is rejected.
		cluster.Spec.PrimaryLease.RenewDeadlineSeconds = ptr.To(int32(20))
		Expect(v.validatePrimaryLease(cluster)).ToNot(BeEmpty())
	})

	It("rejects a renew deadline that is not greater than retryPeriod*1.2", func() {
		// renewDeadline == retryPeriod: leaseDuration > renewDeadline holds, so the
		// gap this guards is the one client-go's NewLeaderElector would reject at
		// runtime (renewDeadline must exceed retryPeriod*1.2), crash-looping the
		// primary. The webhook must catch it before it ever reaches the instance.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds: ptr.To(int32(15)),
					RenewDeadlineSeconds: ptr.To(int32(10)),
					RetryPeriodSeconds:   ptr.To(int32(10)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).ToNot(BeEmpty())
	})

	It("rejects a renew deadline just below the retryPeriod*1.2 boundary", func() {
		// retryPeriod=10 => boundary is 12. renewDeadline=11 is below it and must
		// be rejected even though leaseDuration (15) > renewDeadline (11).
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds: ptr.To(int32(15)),
					RenewDeadlineSeconds: ptr.To(int32(11)),
					RetryPeriodSeconds:   ptr.To(int32(10)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).ToNot(BeEmpty())
	})

	It("accepts a renew deadline just above the retryPeriod*1.2 boundary", func() {
		// retryPeriod=10 => boundary is 12. renewDeadline=13 clears it.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds: ptr.To(int32(15)),
					RenewDeadlineSeconds: ptr.To(int32(13)),
					RetryPeriodSeconds:   ptr.To(int32(10)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).To(BeEmpty())
	})

	It("accepts the documented non-default tuning example", func() {
		// Mirrors the failover.md example (60/40/15) plus the fixture's released TTL.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PrimaryLease: &apiv1.PrimaryLeaseConfiguration{
					LeaseDurationSeconds:         ptr.To(int32(60)),
					RenewDeadlineSeconds:         ptr.To(int32(40)),
					RetryPeriodSeconds:           ptr.To(int32(15)),
					ReleasedLeaseDurationSeconds: ptr.To(int32(2)),
				},
			},
		}
		Expect(v.validatePrimaryLease(cluster)).To(BeEmpty())
	})
})

var _ = Describe("validateSynchronousReplicaConfiguration", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("returns no error when synchronous configuration is nil", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: nil,
				},
			},
		}
		errors := v.validateSynchronousReplicaConfiguration(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns an error when number of synchronous replicas is greater than the total instances and standbys", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Number:           5,
						StandbyNamesPost: []string{"standby1"},
						StandbyNamesPre:  []string{"standby2"},
					},
				},
			},
		}
		errors := v.validateSynchronousReplicaConfiguration(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(
			Equal("Invalid synchronous configuration: the number of synchronous replicas must be less than the " +
				"total number of instances and the provided standby names."))
	})

	It("returns an error when number of synchronous replicas is equal to total instances and standbys", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Number:           5,
						StandbyNamesPost: []string{"standby1"},
						StandbyNamesPre:  []string{"standby2"},
					},
				},
			},
		}
		errors := v.validateSynchronousReplicaConfiguration(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Invalid synchronous configuration: the number of synchronous replicas " +
			"must be less than the total number of instances and the provided standby names."))
	})

	It("returns no error when number of synchronous replicas is less than total instances and standbys", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Number:           2,
						StandbyNamesPost: []string{"standby1"},
						StandbyNamesPre:  []string{"standby2"},
					},
				},
			},
		}
		errors := v.validateSynchronousReplicaConfiguration(cluster)
		Expect(errors).To(BeEmpty())
	})
})

var _ = Describe("storage configuration validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if the size is being reduced", func() {
		clusterOld := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "1G",
				},
			},
		}

		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "512M",
				},
			},
		}

		Expect(v.validateStorageChange(clusterNew, clusterOld)).ToNot(BeEmpty())
	})

	It("does not complain if nothing has been changed", func() {
		one := "one"
		clusterOld := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size:         "1G",
					StorageClass: &one,
				},
			},
		}

		clusterNew := clusterOld.DeepCopy()

		Expect(v.validateStorageChange(clusterNew, clusterOld)).To(BeEmpty())
	})

	It("works fine is the size is being enlarged", func() {
		clusterOld := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "8G",
				},
			},
		}

		clusterNew := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10G",
				},
			},
		}

		Expect(v.validateStorageChange(clusterNew, clusterOld)).To(BeEmpty())
	})
})

var _ = Describe("Cluster name validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("should be a valid DNS label", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test.one",
			},
		}
		Expect(v.validateName(cluster)).ToNot(BeEmpty())
	})

	It("should not be too long", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi",
			},
		}
		Expect(v.validateName(cluster)).ToNot(BeEmpty())
	})

	It("should not raise errors when the name is ok", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "abcdefghi" +
					"abcdefghi" +
					"abcdefghi" +
					"abcdefghi",
			},
		}
		Expect(v.validateName(cluster)).To(BeEmpty())
	})

	It("should return errors when the name is not DNS-1035 compliant", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "4b96d026-a956-47eb-bae8-a99b840805c3",
			},
		}
		Expect(v.validateName(cluster)).NotTo(BeEmpty())
	})

	It("should return errors when the name length is greater than 50", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: strings.Repeat("toomuchlong", 4) + "-" + "after4times",
			},
		}
		Expect(v.validateName(cluster)).NotTo(BeEmpty())
	})

	It("should return errors when having a name with dots", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "wrong.name",
			},
		}
		Expect(v.validateName(cluster)).NotTo(BeEmpty())
	})
})

var _ = Describe("validation of the list of external clusters", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("is correct when it's empty", func() {
		cluster := &apiv1.Cluster{}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})

	It("complains when the list of clusters contains duplicates", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "one",
						ConnectionParameters: map[string]string{
							"dbname": "postgres",
						},
					},
					{
						Name: "one",
						ConnectionParameters: map[string]string{
							"dbname": "postgres",
						},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).ToNot(BeEmpty())
	})

	It("should not raise errors is the cluster name is unique", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "one",
						ConnectionParameters: map[string]string{
							"dbname": "postgres",
						},
					},
					{
						Name: "two",
						ConnectionParameters: map[string]string{
							"dbname": "postgres",
						},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})
})

var _ = Describe("validation of an external cluster", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("ensure that one of connectionParameters and barmanObjectStore is set", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).To(Not(BeEmpty()))

		cluster.Spec.ExternalClusters[0].ConnectionParameters = map[string]string{
			"dbname": "postgres",
		}
		cluster.Spec.ExternalClusters[0].BarmanObjectStore = nil
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())

		cluster.Spec.ExternalClusters[0].ConnectionParameters = nil
		cluster.Spec.ExternalClusters[0].BarmanObjectStore = &apiv1.BarmanObjectStoreConfiguration{}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})

	DescribeTable("rejects names and secret selectors that would escape the secrets directory",
		func(mutate func(*apiv1.ExternalCluster)) {
			ec := apiv1.ExternalCluster{
				Name:                 "one",
				ConnectionParameters: map[string]string{"dbname": "postgres"},
			}
			mutate(&ec)
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{ExternalClusters: []apiv1.ExternalCluster{ec}},
			}
			Expect(v.validateExternalClusters(cluster)).ToNot(BeEmpty())
		},
		Entry("traversal in the name", func(ec *apiv1.ExternalCluster) {
			ec.Name = "../pwned"
		}),
		Entry("separator in the name", func(ec *apiv1.ExternalCluster) {
			ec.Name = "nested/pwned"
		}),
		Entry("traversal in the sslCert secret name", func(ec *apiv1.ExternalCluster) {
			ec.SSLCert = &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "../pwned"},
				Key:                  "tls.crt",
			}
		}),
		Entry("traversal in the sslCert secret key", func(ec *apiv1.ExternalCluster) {
			ec.SSLCert = &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "cert"},
				Key:                  "../pwned",
			}
		}),
	)

	It("does not reject a password selector whose value would be unsafe as a path", func() {
		// The password selector name and key are never joined into a
		// filesystem path, so the webhook must leave them untouched.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name:                 "one",
						ConnectionParameters: map[string]string{"dbname": "postgres"},
						Password: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "../pwned"},
							Key:                  "../pwned",
						},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})

	It("accepts a well-formed name and secret selectors", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name:                 "one",
						ConnectionParameters: map[string]string{"dbname": "postgres"},
						SSLCert: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "cert"},
							Key:                  "tls.crt",
						},
						Password: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "creds"},
							Key:                  "password",
						},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})
})

var _ = Describe("bootstrap base backup validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if you specify the database name but not the owner for pg_basebackup", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Database: "app",
					},
				},
			},
		}

		result := v.validatePgBaseBackupApplicationDatabase(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complains if you specify the owner but not the database name for pg_basebackup", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Owner: "app",
					},
				},
			},
		}

		result := v.validatePgBaseBackupApplicationDatabase(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("doesn't complain if you specify both database name and owner user for pg_basebackup", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Database: "app",
						Owner:    "app",
					},
				},
			},
		}

		result := v.validatePgBaseBackupApplicationDatabase(cluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if we are not bootstrapping using pg_basebackup", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{},
			},
		}
		result := v.validateBootstrapPgBaseBackupSource(recoveryCluster)
		Expect(result).To(BeEmpty())
	})

	It("complain when the source cluster doesn't exist", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Source: "test",
					},
				},
			},
		}
		result := v.validateBootstrapPgBaseBackupSource(recoveryCluster)
		Expect(result).ToNot(BeEmpty())
	})
})

var _ = Describe("pg_basebackup additionalArgs validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	clusterWithArgs := func(args ...string) *apiv1.Cluster {
		return &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Source:         "test",
						AdditionalArgs: args,
					},
				},
			},
		}
	}

	It("doesn't complain when pg_basebackup is not used or there are no arguments", func() {
		Expect(v.validateBootstrapPgBaseBackupAdditionalArgs(&apiv1.Cluster{})).To(BeEmpty())
		Expect(v.validateBootstrapPgBaseBackupAdditionalArgs(clusterWithArgs())).To(BeEmpty())
	})

	DescribeTable("accepts the arguments that don't interfere with the operator",
		func(args ...string) {
			Expect(v.validateBootstrapPgBaseBackupAdditionalArgs(clusterWithArgs(args...))).To(BeEmpty())
		},
		Entry("long options, with an attached or a separate value",
			"--max-rate=50M", "--checkpoint", "fast", "--sync-method=syncfs", "--no-estimate-size"),
		Entry("grouped short flags", "-vP"),
		Entry("short options, with an attached or a separate value", "-r50M", "-c", "fast"),
		Entry("a forbidden letter inside the value of an option", "-lbackup-D", "--label=my-D-backup"),
		Entry("an abbreviation of an allowed option", "--check=fast"),
	)

	DescribeTable("rejects the options managed by the operator, however they are spelled",
		func(arg string, expectedOption string) {
			result := v.validateBootstrapPgBaseBackupAdditionalArgs(clusterWithArgs(arg))
			Expect(result).To(HaveLen(1))
			Expect(result[0].Type).To(Equal(field.ErrorTypeForbidden))
			Expect(result[0].Detail).To(ContainSubstring(expectedOption))
		},
		Entry("short option", "-D", "-D"),
		Entry("short option with an attached value", "-D/tmp/pgdata", "-D"),
		Entry("long option with a value", "--pgdata=/tmp/pgdata", "--pgdata"),
		Entry("long option without a value", "--help", "--help"),
		Entry("short option grouped with allowed ones", "-nNPR", "-R"),
		Entry("creation of a permanent slot", "--create-slot", "--create-slot"),
		Entry("creation of a permanent slot, grouped short option", "-vC", "-C"),
	)

	// getopt_long accepts any unambiguous abbreviation of a long option
	It("rejects the abbreviations of the options managed by the operator", func() {
		result := v.validateBootstrapPgBaseBackupAdditionalArgs(clusterWithArgs("--pgd=/tmp/pgdata"))
		Expect(result).To(HaveLen(1))
		Expect(result[0].Detail).To(ContainSubstring("abbreviation of --pgdata"))
	})

	It("reports every forbidden argument, and only those", func() {
		result := v.validateBootstrapPgBaseBackupAdditionalArgs(
			clusterWithArgs("--host=foo", "--max-rate=50M", "-D", "/tmp"))
		Expect(result).To(HaveLen(2))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.additionalArgs[0]"))
		Expect(result[1].Field).To(Equal("spec.bootstrap.pg_basebackup.additionalArgs[2]"))
	})
})

var _ = Describe("bootstrap recovery validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if you specify the database name but not the owner for recovery", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Database: "app",
					},
				},
			},
		}

		result := v.validateRecoveryApplicationDatabase(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("complains if you specify the owner but not the database name for recovery", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Owner: "app",
					},
				},
			},
		}

		result := v.validateRecoveryApplicationDatabase(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("doesn't complain if you specify both database name and owner user for recovery", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Database: "app",
						Owner:    "app",
					},
				},
			},
		}

		result := v.validateRecoveryApplicationDatabase(cluster)
		Expect(result).To(BeEmpty())
	})

	Context("does not complain when bootstrap recovery source matches one of the names of external clusters", func() {
		When("using a barman object store configuration", func() {
			recoveryCluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							Source: "test",
						},
					},
					ExternalClusters: []apiv1.ExternalCluster{
						{
							Name:              "test",
							BarmanObjectStore: &api.BarmanObjectStoreConfiguration{},
						},
					},
				},
			}
			errorsList := v.validateBootstrapRecoverySource(recoveryCluster)
			Expect(errorsList).To(BeEmpty())
		})

		When("using a plugin configuration", func() {
			recoveryCluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Bootstrap: &apiv1.BootstrapConfiguration{
						Recovery: &apiv1.BootstrapRecovery{
							Source: "test",
						},
					},
					ExternalClusters: []apiv1.ExternalCluster{
						{
							Name:                "test",
							PluginConfiguration: &apiv1.PluginConfiguration{},
						},
					},
				},
			}
			errorsList := v.validateBootstrapRecoverySource(recoveryCluster)
			Expect(errorsList).To(BeEmpty())
		})
	})

	It("complains when bootstrap recovery source does not match one of the names of external clusters", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Source: "test",
					},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "another-test",
					},
				},
			},
		}
		errorsList := v.validateBootstrapRecoverySource(recoveryCluster)
		Expect(errorsList).ToNot(BeEmpty())
	})

	It("complains when bootstrap recovery source have no BarmanObjectStore nor plugin configuration", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Source: "test",
					},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		errorsList := v.validateBootstrapRecoverySource(recoveryCluster)
		Expect(errorsList).To(HaveLen(1))
	})
})

var _ = Describe("toleration validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if we provide a proper toleration", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					Tolerations: []corev1.Toleration{
						{
							Key:      "test",
							Operator: "Exists",
							Effect:   "NoSchedule",
						},
					},
				},
			},
		}
		result := v.validateTolerations(recoveryCluster)
		Expect(result).To(BeEmpty())
	})

	It("complain when the toleration ", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					Tolerations: []corev1.Toleration{
						{
							Key:      "",
							Operator: "Equal",
							Effect:   "NoSchedule",
						},
					},
				},
			},
		}
		result := v.validateTolerations(recoveryCluster)
		Expect(result).ToNot(BeEmpty())
	})
})

var _ = Describe("validate anti-affinity", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if we provide an empty affinity section", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{},
			},
		}
		result := v.validateAntiAffinity(cluster)
		Expect(result).To(BeEmpty())
	})
	It("doesn't complain if we provide a proper PodAntiAffinity with anti-affinity enabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(true),
					PodAntiAffinityType:   "required",
				},
			},
		}
		result := v.validateAntiAffinity(cluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if we provide a proper PodAntiAffinity with anti-affinity disabled", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(false),
					PodAntiAffinityType:   "required",
				},
			},
		}
		result := v.validateAntiAffinity(recoveryCluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain if we provide a proper PodAntiAffinity with anti-affinity enabled", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(true),
					PodAntiAffinityType:   "preferred",
				},
			},
		}
		result := v.validateAntiAffinity(recoveryCluster)
		Expect(result).To(BeEmpty())
	})
	It("doesn't complain if we provide a proper PodAntiAffinity default with anti-affinity enabled", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(true),
					PodAntiAffinityType:   "",
				},
			},
		}
		result := v.validateAntiAffinity(recoveryCluster)
		Expect(result).To(BeEmpty())
	})

	It("complains if we provide a wrong PodAntiAffinity with anti-affinity disabled", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(false),
					PodAntiAffinityType:   "error",
				},
			},
		}
		result := v.validateAntiAffinity(recoveryCluster)
		Expect(result).NotTo(BeEmpty())
	})

	It("complains if we provide a wrong PodAntiAffinity with anti-affinity enabled", func() {
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Affinity: apiv1.AffinityConfiguration{
					EnablePodAntiAffinity: ptr.To(true),
					PodAntiAffinityType:   "error",
				},
			},
		}
		result := v.validateAntiAffinity(recoveryCluster)
		Expect(result).NotTo(BeEmpty())
	})
})

var _ = Describe("validation of the list of external clusters", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("is correct when it's empty", func() {
		cluster := &apiv1.Cluster{}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})

	It("complains when the list of servers contains duplicates", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name:                 "one",
						ConnectionParameters: map[string]string{},
					},
					{
						Name:                 "one",
						ConnectionParameters: map[string]string{},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).ToNot(BeEmpty())
	})

	It("should not raise errors is the server name is unique", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name:                 "one",
						ConnectionParameters: map[string]string{},
					},
					{
						Name:                 "two",
						ConnectionParameters: map[string]string{},
					},
				},
			},
		}
		Expect(v.validateExternalClusters(cluster)).To(BeEmpty())
	})
})

var _ = Describe("bootstrap base backup validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complain when the source cluster doesn't exist", func() {
		bootstrap := apiv1.BootstrapConfiguration{}
		bpb := apiv1.BootstrapPgBaseBackup{Source: "test"}
		bootstrap.PgBaseBackup = &bpb
		recoveryCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Source: "test",
					},
				},
			},
		}
		result := v.validateBootstrapPgBaseBackupSource(recoveryCluster)
		Expect(result).ToNot(BeEmpty())
	})
})

var _ = Describe("unix permissions identifiers change validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if the PostgresGID is changed", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresGID: apiv1.DefaultPostgresGID,
			},
		}
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresGID: 53,
			},
		}
		Expect(v.validateUnixPermissionIdentifierChange(cluster, oldCluster)).NotTo(BeEmpty())
	})

	It("complains if the PostgresUID is changed", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresUID: apiv1.DefaultPostgresUID,
			},
		}
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresGID: 74,
			},
		}
		Expect(v.validateUnixPermissionIdentifierChange(cluster, oldCluster)).NotTo(BeEmpty())
	})

	It("should not complain if the values havn't been changed", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresUID: 74,
				PostgresGID: 76,
			},
		}
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresUID: 74,
				PostgresGID: 76,
			},
		}
		Expect(v.validateUnixPermissionIdentifierChange(cluster, oldCluster)).To(BeEmpty())
	})
})

var _ = Describe("promotion token validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if the replica token is not formatted in base64", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled:        ptr.To(false),
					Source:         "test",
					PromotionToken: "this-is-a-wrong-token",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("complains if the replica token is not valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled:        ptr.To(false),
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString([]byte("{}")),
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("doesn't complain if the replica token is valid", func() {
		tokenContent := utils.PgControldataTokenContent{
			LatestCheckpointTimelineID:   "3",
			REDOWALFile:                  "this-wal-file",
			DatabaseSystemIdentifier:     "231231212",
			LatestCheckpointREDOLocation: "33322232",
			TimeOfLatestCheckpoint:       "we don't know",
			OperatorVersion:              "version info",
		}
		jsonToken, err := json.Marshal(tokenContent)
		Expect(err).ToNot(HaveOccurred())

		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled:        ptr.To(false),
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString(jsonToken),
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).To(BeEmpty())
	})

	It("complains if the token is set on a replica cluster (enabled)", func() {
		tokenContent := utils.PgControldataTokenContent{
			LatestCheckpointTimelineID:   "1",
			REDOWALFile:                  "0000000100000001000000A1",
			DatabaseSystemIdentifier:     "231231212",
			LatestCheckpointREDOLocation: "0/1000000",
			TimeOfLatestCheckpoint:       "we don't know",
			OperatorVersion:              "version info",
		}
		jsonToken, err := json.Marshal(tokenContent)
		Expect(err).ToNot(HaveOccurred())

		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled:        ptr.To(true),
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString(jsonToken),
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).NotTo(BeEmpty())
	})

	It("complains if the token is set on a replica cluster (primary, default name)", func() {
		tokenContent := utils.PgControldataTokenContent{
			LatestCheckpointTimelineID:   "1",
			REDOWALFile:                  "0000000100000001000000A1",
			DatabaseSystemIdentifier:     "231231212",
			LatestCheckpointREDOLocation: "0/1000000",
			TimeOfLatestCheckpoint:       "we don't know",
			OperatorVersion:              "version info",
		}
		jsonToken, err := json.Marshal(tokenContent)
		Expect(err).ToNot(HaveOccurred())

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test2",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary:        "test",
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString(jsonToken),
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).NotTo(BeEmpty())
	})

	It("complains if the token is set on a replica cluster (primary, self)", func() {
		tokenContent := utils.PgControldataTokenContent{
			LatestCheckpointTimelineID:   "1",
			REDOWALFile:                  "0000000100000001000000A1",
			DatabaseSystemIdentifier:     "231231212",
			LatestCheckpointREDOLocation: "0/1000000",
			TimeOfLatestCheckpoint:       "we don't know",
			OperatorVersion:              "version info",
		}
		jsonToken, err := json.Marshal(tokenContent)
		Expect(err).ToNot(HaveOccurred())

		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary:        "test",
					Self:           "test2",
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString(jsonToken),
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).NotTo(BeEmpty())
	})

	It("complains it the token is set when minApplyDelay is being used", func() {
		tokenContent := utils.PgControldataTokenContent{
			LatestCheckpointTimelineID:   "1",
			REDOWALFile:                  "0000000100000001000000A1",
			DatabaseSystemIdentifier:     "231231212",
			LatestCheckpointREDOLocation: "0/1000000",
			TimeOfLatestCheckpoint:       "we don't know",
			OperatorVersion:              "version info",
		}
		jsonToken, err := json.Marshal(tokenContent)
		Expect(err).ToNot(HaveOccurred())

		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary:        "test",
					Self:           "test",
					Source:         "test",
					PromotionToken: base64.StdEncoding.EncodeToString(jsonToken),
					MinApplyDelay: &metav1.Duration{
						Duration: 1 * time.Hour,
					},
				},
			},
		}

		result := v.validatePromotionToken(cluster)
		Expect(result).NotTo(BeEmpty())
	})
})

var _ = Describe("replica mode validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains if the bootstrap method is not specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		Expect(v.validateReplicaMode(cluster)).ToNot(BeEmpty())
	})

	It("complains if the initdb bootstrap method is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		Expect(v.validateReplicaMode(cluster)).ToNot(BeEmpty())
	})

	It("doesn't complain about initdb if we enable the external cluster on an existing cluster", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				ResourceVersion: "existing",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).To(BeEmpty())
	})

	It("should complain if enabled is set to off during a transition", func() {
		old := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				ResourceVersion: "existing",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
			Status: apiv1.ClusterStatus{
				SwitchReplicaClusterStatus: apiv1.SwitchReplicaClusterStatus{
					InProgress: true,
				},
			},
		}

		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				ResourceVersion: "existing",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(false),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
			Status: apiv1.ClusterStatus{
				SwitchReplicaClusterStatus: apiv1.SwitchReplicaClusterStatus{
					InProgress: true,
				},
			},
		}

		result := v.validateReplicaClusterChange(cluster, old)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeForbidden))
		Expect(result[0].Field).To(Equal("spec.replica.enabled"))
	})

	It("is valid when the pg_basebackup bootstrap option is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).To(BeEmpty())
	})

	It("is valid when the restore bootstrap option is used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).To(BeEmpty())
	})

	It("complains when the primary field is used with the enabled field", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Primary: "toast",
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("doesn't complain when the enabled field is not specified", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-2",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary: "test",
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).To(BeEmpty())
	})

	It("doesn't complain when creating a new primary cluster with the replication stanza set", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test",
			},
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary: "test",
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}
		result := v.validateReplicaMode(cluster)
		Expect(result).To(BeEmpty())
	})
})

var _ = Describe("validate the replica cluster external clusters", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complains when the external cluster doesn't exist (source)", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{},
			},
		}

		cluster.Spec.Bootstrap.PgBaseBackup = nil
		result := v.validateReplicaClusterExternalClusters(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("complains when the external cluster doesn't exist (primary)", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Primary: "test2",
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}

		result := v.validateReplicaClusterExternalClusters(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("complains when the external cluster doesn't exist (self)", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Self:    "test2",
					Primary: "test",
					Source:  "test",
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{
						Name: "test",
					},
				},
			},
		}

		result := v.validateReplicaClusterExternalClusters(cluster)
		Expect(result).ToNot(BeEmpty())
	})
})

var _ = Describe("Validation changes", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if given old cluster is nil", func() {
		newCluster := &apiv1.Cluster{}
		err := v.validateClusterChanges(newCluster, nil)
		Expect(err).To(BeNil())
	})
})

var _ = Describe("Backup validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("complain if there's no credentials", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{},
				},
			},
		}
		err := v.validateBackupConfiguration(cluster)
		Expect(err).To(HaveLen(1))
	})
})

var _ = Describe("Backup retention policy validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("doesn't complain if given policy is not provided", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{},
			},
		}
		err := v.validateRetentionPolicy(cluster)
		Expect(err).To(BeEmpty())
	})

	It("doesn't complain if given policy is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					RetentionPolicy: "90d", //nolint:staticcheck // deprecated, still validated until removal
				},
			},
		}
		err := v.validateRetentionPolicy(cluster)
		Expect(err).To(BeEmpty())
	})

	It("complain if a given policy is not valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					RetentionPolicy: "09", //nolint:staticcheck // deprecated, still validated until removal
				},
			},
		}
		err := v.validateRetentionPolicy(cluster)
		Expect(err).To(HaveLen(1))
	})
})

var _ = Describe("validation of imports", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("rejects unrecognized import type", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type: "fooBar",
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("rejects microservice import with roles", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MicroserviceSnapshotType,
							Databases: []string{"foo"},
							Roles:     []string{"bar"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("rejects microservice import without exactly one database", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MicroserviceSnapshotType,
							Databases: []string{"foo", "bar"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("rejects microservice import with a wildcard on the database name", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MicroserviceSnapshotType,
							Databases: []string{"*foo"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("accepts microservice import when well specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MicroserviceSnapshotType,
							Databases: []string{"foo"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(BeEmpty())
	})

	It("rejects monolith import with no databases", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MonolithSnapshotType,
							Databases: []string{},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("rejects monolith import with PostImport Application SQL", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:                     apiv1.MonolithSnapshotType,
							Databases:                []string{"foo"},
							PostImportApplicationSQL: []string{"select * from bar"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("rejects monolith import with wildcards alongside specific values", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MonolithSnapshotType,
							Databases: []string{"bar", "*"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(HaveLen(1))

		cluster = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MonolithSnapshotType,
							Databases: []string{"foo"},
							Roles:     []string{"baz", "*"},
						},
					},
				},
			},
		}

		result = v.validateImport(cluster)
		Expect(result).To(HaveLen(1))
	})

	It("accepts monolith import with proper values", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MonolithSnapshotType,
							Databases: []string{"foo"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(BeEmpty())
	})

	It("accepts monolith import with wildcards", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Database: "app",
						Owner:    "app",
						Import: &apiv1.Import{
							Type:      apiv1.MonolithSnapshotType,
							Databases: []string{"*"},
							Roles:     []string{"*"},
						},
					},
				},
			},
		}

		result := v.validateImport(cluster)
		Expect(result).To(BeEmpty())
	})
})

var _ = Describe("validation of replication slots configuration", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("can be enabled on the default PostgreSQL image", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
					UpdateInterval: 0,
				},
			},
		}
		cluster.Default()

		result := v.validateReplicationSlots(cluster)
		Expect(result).To(BeEmpty())
	})

	It("set replicationSlots by default", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
			},
		}
		cluster.Default()
		Expect(cluster.Spec.ReplicationSlots).ToNot(BeNil())
		Expect(cluster.Spec.ReplicationSlots.HighAvailability).ToNot(BeNil())
		Expect(cluster.Spec.ReplicationSlots.HighAvailability.Enabled).To(HaveValue(BeTrue()))

		result := v.validateReplicationSlots(cluster)
		Expect(result).To(BeEmpty())
	})

	It("set replicationSlots.highAvailability by default", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					UpdateInterval: 30,
				},
			},
		}
		cluster.Default()
		Expect(cluster.Spec.ReplicationSlots.HighAvailability).ToNot(BeNil())
		Expect(cluster.Spec.ReplicationSlots.HighAvailability.Enabled).To(HaveValue(BeTrue()))

		result := v.validateReplicationSlots(cluster)
		Expect(result).To(BeEmpty())
	})

	It("allows enabling replication slots on the fly", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(false),
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(false),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots = &apiv1.ReplicationSlotsConfiguration{
			HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
				Enabled:    ptr.To(true),
				SlotPrefix: "_test_",
			},
			SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
				Enabled: ptr.To(true),
			},
		}

		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(BeEmpty())
	})

	It("prevents changing the slot prefix while replication slots are enabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled:    ptr.To(true),
						SlotPrefix: "_test_",
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots.HighAvailability.SlotPrefix = "_toast_"
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(HaveLen(1))
	})

	It("prevents removing the replication slot section when highAvailability is enabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled:    ptr.To(true),
						SlotPrefix: "_test_",
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(false),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots = nil
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(HaveLen(1))
	})

	It("prevents removing the replication slot section when synchronizeReplicas is enabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(false),
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(true),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots = nil
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(HaveLen(1))
	})

	It("prevents removing the replication slot section when both features are enabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled:    ptr.To(true),
						SlotPrefix: "_test_",
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(true),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots = nil
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(HaveLen(2))
	})

	It("allows disabling the replication slots", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled:    ptr.To(true),
						SlotPrefix: "_test_",
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots.HighAvailability.Enabled = ptr.To(false)
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(BeEmpty())
	})

	It("should return an error when SynchronizeReplicasConfiguration is not nil and has invalid regex", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						ExcludePatterns: []string{"([a-zA-Z]+"},
					},
				},
			},
		}
		errors := v.validateReplicationSlots(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Cannot configure synchronizeReplicas. Invalid regexes were found"))
	})

	It("should not return an error when SynchronizeReplicasConfiguration is not nil and regex is valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						ExcludePatterns: []string{"validpattern"},
					},
				},
			},
		}
		errors := v.validateReplicationSlots(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("should not return an error when SynchronizeReplicasConfiguration is nil", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					SynchronizeReplicas: nil,
				},
			},
		}
		errors := v.validateReplicationSlots(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("prevents removing the synchronizeReplicas section when synchronizeReplicas is enabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(false),
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(true),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots.SynchronizeReplicas = nil
		errs := v.validateReplicationSlotsChange(newCluster, oldCluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring("Cannot remove"))
		Expect(errs[0].Error()).To(ContainSubstring("synchronizeReplicas"))
	})

	It("allows disabling the synchronizeReplicas feature", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(false),
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(true),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots.SynchronizeReplicas.Enabled = ptr.To(false)
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(BeEmpty())
	})

	It("allows removing synchronizeReplicas section when synchronizeReplicas is disabled", func() {
		oldCluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: versions.DefaultImageName,
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(false),
					},
					SynchronizeReplicas: &apiv1.SynchronizeReplicasConfiguration{
						Enabled: ptr.To(false),
					},
				},
			},
		}
		oldCluster.Default()

		newCluster := oldCluster.DeepCopy()
		newCluster.Spec.ReplicationSlots.SynchronizeReplicas = nil
		Expect(v.validateReplicationSlotsChange(newCluster, oldCluster)).To(BeEmpty())
	})

	It("returns no errors when synchronizeLogicalDecoding is disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: false,
					},
				},
			},
		}

		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(BeNil())
	})

	It("returns no errors when pg_failover_slots is enabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":                     "true",
						"pg_failover_slots.synchronize_slot_names": "name_like:%",
					},
				},
			},
		}

		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(BeNil())
	})

	It("returns an error when Postgres version is < 17 and pg_failover_slots is not enabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:16",
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
			},
		}
		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Error()).To(ContainSubstring("pg_failover_slots extension must be enabled"))
	})

	It("returns an error when Postgres version is 17 and hot_standby_feedback is disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:17",
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"sync_replication_slots": "on",
						"hot_standby_feedback":   "off",
					},
				},
			},
		}

		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Error()).To(ContainSubstring("`hot_standby_feedback` must be enabled"))
	})

	It("returns an error when Postgres version is 17 and sync_replication_slots is disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:17",
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":   "on",
						"sync_replication_slots": "off",
					},
				},
			},
		}
		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Error()).To(ContainSubstring(
			"`sync_replication_slots` setting or pg_failover_slots extension must be enabled"))
	})

	It("returns no errors when all conditions are met", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:17",
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":   "on",
						"sync_replication_slots": "on",
					},
				},
			},
		}

		result := v.validateSynchronizeLogicalDecoding(cluster)
		Expect(result).To(BeEmpty())
	})

	It("returns no errors when the required parameters have mixed-case names", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ImageName: "postgres:17",
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						SynchronizeLogicalDecoding: true,
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"Hot_Standby_Feedback":   "on",
						"Sync_Replication_Slots": "on",
					},
				},
			},
		}

		Expect(v.validateSynchronizeLogicalDecoding(cluster)).To(BeEmpty())
	})
})

var _ = Describe("Environment variables validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	When("a ClusterSpec is given", func() {
		It("detects if the environment variable list is correct", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Env: []corev1.EnvVar{
						{
							Name:  "TZ",
							Value: "Europe/Rome",
						},
					},
				},
			}

			Expect(v.validateEnv(cluster)).To(BeEmpty())
		})

		It("detects if the environment variable list contains a reserved variable", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Env: []corev1.EnvVar{
						{
							Name:  "TZ",
							Value: "Europe/Rome",
						},
						{
							Name:  "PGDATA",
							Value: "/tmp",
						},
					},
				},
			}

			Expect(v.validateEnv(cluster)).To(HaveLen(1))
		})
	})
})

var _ = Describe("Storage configuration validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	When("a ClusterSpec is given", func() {
		It("produces one error if storage is not set at all", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					StorageConfiguration: apiv1.StorageConfiguration{},
				},
			}
			Expect(v.validateStorageSize(cluster)).To(HaveLen(1))
		})

		It("succeeds if storage size is set", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					StorageConfiguration: apiv1.StorageConfiguration{
						Size: "1G",
					},
				},
			}
			Expect(v.validateStorageSize(cluster)).To(BeEmpty())
		})

		It("succeeds if storage is not set but a pvc template specifies storage", func() {
			cluster := &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					StorageConfiguration: apiv1.StorageConfiguration{
						PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
							Resources: corev1.VolumeResourceRequirements{
								Requests: corev1.ResourceList{"storage": resource.MustParse("1Gi")},
							},
						},
					},
				},
			}
			Expect(v.validateStorageSize(cluster)).To(BeEmpty())
		})
	})
})

var _ = Describe("Ephemeral volume configuration validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("succeeds if no ephemeral configuration is present", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{},
		}
		Expect(v.validateEphemeralVolumeSource(cluster)).To(BeEmpty())
	})

	It("succeeds if ephemeralVolumeSource is set", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				EphemeralVolumeSource: &corev1.EphemeralVolumeSource{},
			},
		}
		Expect(v.validateEphemeralVolumeSource(cluster)).To(BeEmpty())
	})

	It("succeeds if ephemeralVolumesSizeLimit.temporaryData is set", func() {
		onegi := resource.MustParse("1Gi")
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				EphemeralVolumesSizeLimit: &apiv1.EphemeralVolumesSizeLimitConfiguration{
					TemporaryData: &onegi,
				},
			},
		}
		Expect(v.validateEphemeralVolumeSource(cluster)).To(BeEmpty())
	})

	It("succeeds if ephemeralVolumeSource and ephemeralVolumesSizeLimit.shm are set", func() {
		onegi := resource.MustParse("1Gi")
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				EphemeralVolumeSource: &corev1.EphemeralVolumeSource{},
				EphemeralVolumesSizeLimit: &apiv1.EphemeralVolumesSizeLimitConfiguration{
					Shm: &onegi,
				},
			},
		}
		Expect(v.validateEphemeralVolumeSource(cluster)).To(BeEmpty())
	})

	It("produces one error if conflicting ephemeral storage options are set", func() {
		onegi := resource.MustParse("1Gi")
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				EphemeralVolumeSource: &corev1.EphemeralVolumeSource{},
				EphemeralVolumesSizeLimit: &apiv1.EphemeralVolumesSizeLimitConfiguration{
					TemporaryData: &onegi,
				},
			},
		}
		Expect(v.validateEphemeralVolumeSource(cluster)).To(HaveLen(1))
	})
})

var _ = Describe("Role management validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("should succeed if there is no management stanza", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{},
		}
		Expect(v.validateManagedRoles(cluster)).To(BeEmpty())
	})

	It("should succeed if the role defined is not reserved", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name: "non-conflicting",
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(BeEmpty())
	})

	It("should produce an error on invalid connection limit", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name:            "non-conflicting",
							ConnectionLimit: -3,
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(HaveLen(1))
	})

	It("should produce an error if the role is reserved", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name: "postgres",
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(HaveLen(1))
	})

	It("should produce two errors if the role is reserved and the connection limit is invalid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name:            "postgres",
							ConnectionLimit: -3,
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(HaveLen(2))
	})

	It("should produce an error if we define two roles with the same name", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name:            "my_test",
							ConnectionLimit: -1,
						},
						{
							Name:            "my_test",
							Superuser:       true,
							BypassRLS:       true,
							ConnectionLimit: -1,
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(HaveLen(1))
	})
	It("should produce an error if we have a password secret AND DisablePassword in a role", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Roles: []apiv1.RoleConfiguration{
						{
							Name:            "my_test",
							Superuser:       true,
							BypassRLS:       true,
							DisablePassword: true,
							PasswordSecret: &apiv1.LocalObjectReference{
								Name: "myPassword",
							},
							ConnectionLimit: -1,
						},
					},
				},
			},
		}
		Expect(v.validateManagedRoles(cluster)).To(HaveLen(1))
	})
})

var _ = Describe("Managed Extensions validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("should succeed if no extension is enabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{},
		}
		Expect(v.validateManagedExtensions(cluster)).To(BeEmpty())
	})

	It("should fail if hot_standby_feedback is set to an invalid value", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":                     "foo",
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(HaveLen(1))
	})

	It("should succeed if hot_standby_feedback is enabled with a mixed-case name", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"Hot_Standby_Feedback":                     "on",
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(BeEmpty())
	})

	It("should succeed if pg_failover_slots and its prerequisites are enabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":                     "on",
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(BeEmpty())
	})

	It("should produce two errors if pg_failover_slots is enabled and its prerequisites are disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(HaveLen(2))
	})

	It("should produce an error if pg_failover_slots is enabled and HA slots are disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"hot_standby_feedback":                     "yes",
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(HaveLen(1))
	})

	It("should produce an error if pg_failover_slots is enabled and hot_standby_feedback is disabled", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ReplicationSlots: &apiv1.ReplicationSlotsConfiguration{
					HighAvailability: &apiv1.ReplicationSlotsHAConfiguration{
						Enabled: ptr.To(true),
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{
						"pg_failover_slots.synchronize_slot_names": "my_slot",
					},
				},
			},
		}
		Expect(v.validatePgFailoverSlots(cluster)).To(HaveLen(1))
	})
})

var _ = Describe("Recovery from volume snapshot validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	clusterFromRecovery := func(recovery *apiv1.BootstrapRecovery) *apiv1.Cluster {
		return &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: recovery,
				},
				WalStorage: &apiv1.StorageConfiguration{},
			},
		}
	}

	It("should produce an error when defining two recovery sources at the same time", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						Source:          "sourceName",
						Backup:          &apiv1.BackupSource{},
						VolumeSnapshots: &apiv1.DataSource{},
					},
				},
			},
		}
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(HaveLen(1))
	})

	It("should produce an error when defining a backupID while recovering using a DataSource", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						RecoveryTarget: &apiv1.RecoveryTarget{
							BackupID: "20220616T031500",
						},
						VolumeSnapshots: &apiv1.DataSource{
							Storage: corev1.TypedLocalObjectReference{
								APIGroup: ptr.To(""),
								Kind:     "PersistentVolumeClaim",
								Name:     "pgdata",
							},
						},
					},
				},
			},
		}
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(HaveLen(1))
	})

	It("should produce an error when asking to recovery WALs from a snapshot without having storage for it", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						VolumeSnapshots: &apiv1.DataSource{
							Storage: corev1.TypedLocalObjectReference{
								APIGroup: ptr.To(volumesnapshotv1.GroupName),
								Kind:     "VolumeSnapshot",
								Name:     "pgdata",
							},
							WalStorage: &corev1.TypedLocalObjectReference{
								APIGroup: ptr.To(volumesnapshotv1.GroupName),
								Kind:     "VolumeSnapshot",
								Name:     "pgwal",
							},
						},
					},
				},
			},
		}
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(HaveLen(1))
	})

	It("should not produce an error when the configuration is sound", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{
						VolumeSnapshots: &apiv1.DataSource{
							Storage: corev1.TypedLocalObjectReference{
								APIGroup: ptr.To(volumesnapshotv1.GroupName),
								Kind:     "VolumeSnapshot",
								Name:     "pgdata",
							},
							WalStorage: &corev1.TypedLocalObjectReference{
								APIGroup: ptr.To(volumesnapshotv1.GroupName),
								Kind:     "VolumeSnapshot",
								Name:     "pgwal",
							},
						},
					},
				},
				WalStorage: &apiv1.StorageConfiguration{},
			},
		}
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(BeEmpty())
	})

	It("accepts recovery from a VolumeSnapshot", func() {
		cluster := clusterFromRecovery(&apiv1.BootstrapRecovery{
			VolumeSnapshots: &apiv1.DataSource{
				Storage: corev1.TypedLocalObjectReference{
					APIGroup: ptr.To(volumesnapshotv1.GroupName),
					Kind:     apiv1.VolumeSnapshotKind,
					Name:     "pgdata",
				},
				WalStorage: &corev1.TypedLocalObjectReference{
					APIGroup: ptr.To(volumesnapshotv1.GroupName),
					Kind:     apiv1.VolumeSnapshotKind,
					Name:     "pgwal",
				},
			},
		})
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(BeEmpty())
	})

	It("accepts recovery from a VolumeSnapshot, while restoring WALs from an object store", func() {
		cluster := clusterFromRecovery(&apiv1.BootstrapRecovery{
			VolumeSnapshots: &apiv1.DataSource{
				Storage: corev1.TypedLocalObjectReference{
					APIGroup: ptr.To(volumesnapshotv1.GroupName),
					Kind:     apiv1.VolumeSnapshotKind,
					Name:     "pgdata",
				},
			},

			Source: "pg-cluster",
		})
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(BeEmpty())
	})

	Context("without a WAL storage snapshot", func() {
		var cluster *apiv1.Cluster

		BeforeEach(func() {
			cluster = clusterFromRecovery(&apiv1.BootstrapRecovery{
				VolumeSnapshots: &apiv1.DataSource{
					Storage: corev1.TypedLocalObjectReference{
						APIGroup: ptr.To(volumesnapshotv1.GroupName),
						Kind:     apiv1.VolumeSnapshotKind,
						Name:     "pgdata",
					},
				},
			})
		})

		It("requires a source for the WALs on creation", func() {
			Expect(v.validateBootstrapRecoveryWalSource(cluster)).To(ConsistOf(
				HaveField("Field", "spec.bootstrap.recovery.source")))
		})

		It("accepts a WAL storage added once the cluster is bootstrapped", func() {
			Expect(v.validate(cluster)).ToNot(ContainElement(
				HaveField("Field", "spec.bootstrap.recovery.source")))
		})
	})

	When("using an nil apiGroup", func() {
		It("accepts recovery from a PersistentVolumeClaim", func() {
			cluster := clusterFromRecovery(&apiv1.BootstrapRecovery{
				VolumeSnapshots: &apiv1.DataSource{
					Storage: corev1.TypedLocalObjectReference{
						APIGroup: ptr.To(volumesnapshotv1.GroupName),
						Kind:     "VolumeSnapshot",
						Name:     "pgdata",
					},
					WalStorage: &corev1.TypedLocalObjectReference{
						APIGroup: ptr.To(volumesnapshotv1.GroupName),
						Kind:     "VolumeSnapshot",
						Name:     "pgwal",
					},
				},
			})
			Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(BeEmpty())
		})
	})

	When("using an empty apiGroup", func() {
		It("accepts recovery from a PersistentVolumeClaim", func() {
			cluster := clusterFromRecovery(&apiv1.BootstrapRecovery{
				VolumeSnapshots: &apiv1.DataSource{
					Storage: corev1.TypedLocalObjectReference{
						APIGroup: ptr.To(volumesnapshotv1.GroupName),
						Kind:     "VolumeSnapshot",
						Name:     "pgdata",
					},
					WalStorage: &corev1.TypedLocalObjectReference{
						APIGroup: ptr.To(volumesnapshotv1.GroupName),
						Kind:     "VolumeSnapshot",
						Name:     "pgwal",
					},
				},
			})
			Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(BeEmpty())
		})
	})

	It("prevent recovery from other Objects", func() {
		cluster := clusterFromRecovery(&apiv1.BootstrapRecovery{
			VolumeSnapshots: &apiv1.DataSource{
				Storage: corev1.TypedLocalObjectReference{
					APIGroup: ptr.To(""),
					Kind:     "Secret",
					Name:     "pgdata",
				},
				WalStorage: &corev1.TypedLocalObjectReference{
					APIGroup: ptr.To(""),
					Kind:     "ConfigMap",
					Name:     "pgwal",
				},
			},
		})
		Expect(v.validateBootstrapRecoveryDataSource(cluster)).To(HaveLen(2))
	})
})

var _ = Describe("validateResources", func() {
	var cluster *apiv1.Cluster
	var v *ClusterCustomValidator

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Parameters: map[string]string{},
				},
				Resources: corev1.ResourceRequirements{
					Requests: map[corev1.ResourceName]resource.Quantity{},
					Limits:   map[corev1.ResourceName]resource.Quantity{},
				},
			},
		}
		v = &ClusterCustomValidator{}
	})

	It("returns an error when the CPU request is greater than CPU limit", func() {
		cluster.Spec.Resources.Requests["cpu"] = resource.MustParse("2")
		cluster.Spec.Resources.Limits["cpu"] = resource.MustParse("1")

		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("CPU request is greater than the limit"))
	})

	It("returns an error when the Memory request is greater than Memory limit", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("2Gi")
		cluster.Spec.Resources.Limits["memory"] = resource.MustParse("1Gi")

		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Memory request is greater than the limit"))
	})

	It("returns no error when the ephemeral storage request is correctly set", func() {
		cluster.Spec.Resources.Requests["ephemeral-storage"] = resource.MustParse("1")
		cluster.Spec.Resources.Limits["ephemeral-storage"] = resource.MustParse("1")

		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns an error when the ephemeral storage request is greater than ephemeral storage limit", func() {
		cluster.Spec.Resources.Requests["ephemeral-storage"] = resource.MustParse("2")
		cluster.Spec.Resources.Limits["ephemeral-storage"] = resource.MustParse("1")

		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Ephemeral storage request is greater than the limit"))
	})

	It("returns three errors when CPU, Memory, and ephemeral storage requests are greater than limits", func() {
		cluster.Spec.Resources.Requests["cpu"] = resource.MustParse("2")
		cluster.Spec.Resources.Limits["cpu"] = resource.MustParse("1")
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("2Gi")
		cluster.Spec.Resources.Limits["memory"] = resource.MustParse("1Gi")
		cluster.Spec.Resources.Requests["ephemeral-storage"] = resource.MustParse("2")
		cluster.Spec.Resources.Limits["ephemeral-storage"] = resource.MustParse("1")

		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(3))
		Expect(errors[0].Detail).To(Equal("CPU request is greater than the limit"))
		Expect(errors[1].Detail).To(Equal("Memory request is greater than the limit"))
		Expect(errors[2].Detail).To(Equal("Ephemeral storage request is greater than the limit"))
	})

	It("returns two errors when both CPU and Memory requests are greater than their limits", func() {
		cluster.Spec.Resources.Requests["cpu"] = resource.MustParse("2")
		cluster.Spec.Resources.Limits["cpu"] = resource.MustParse("1")
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("2Gi")
		cluster.Spec.Resources.Limits["memory"] = resource.MustParse("1Gi")

		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(2))
		Expect(errors[0].Detail).To(Equal("CPU request is greater than the limit"))
		Expect(errors[1].Detail).To(Equal("Memory request is greater than the limit"))
	})

	It("returns no errors when both CPU and Memory requests are less than or equal to their limits", func() {
		cluster.Spec.Resources.Requests["cpu"] = resource.MustParse("1")
		cluster.Spec.Resources.Limits["cpu"] = resource.MustParse("2")
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		cluster.Spec.Resources.Limits["memory"] = resource.MustParse("2Gi")

		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when CPU request is set but limit is nil", func() {
		cluster.Spec.Resources.Requests["cpu"] = resource.MustParse("1")
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when CPU limit is set but request is nil", func() {
		cluster.Spec.Resources.Limits["cpu"] = resource.MustParse("1")
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when Memory request is set but limit is nil", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when Memory limit is set but request is nil", func() {
		cluster.Spec.Resources.Limits["memory"] = resource.MustParse("1Gi")
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns an error when memoryRequest is less than a mixed-case shared_buffers", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["Shared_Buffers"] = "2000MB"
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Field).To(Equal("spec.resources.requests"))
		Expect(errors[0].Detail).To(Equal("Memory request is lower than PostgreSQL `shared_buffers` value"))
	})

	It("returns an error when memoryRequest is less than shared_buffers in kB", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "2000000kB"
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Memory request is lower than PostgreSQL `shared_buffers` value"))
	})

	It("returns an error when memoryRequest is less than shared_buffers in MB", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1000Mi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "2000MB"
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Memory request is lower than PostgreSQL `shared_buffers` value"))
	})

	It("returns no errors when no memoryRequest is set", func() {
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "1GB"
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when memoryRequest is greater than or equal to shared_buffers in GB", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("2Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "1GB"
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns an error when hugepages request is different than hugepages limits", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("2Gi")
		cluster.Spec.Resources.Requests["hugepages-1Gi"] = resource.MustParse("1Gi")
		cluster.Spec.Resources.Limits["hugepages-1Gi"] = resource.MustParse("2Gi")
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("HugePages requests must equal the limits"))
	})

	It("returns an error when hugepages request is present but no CPU or memory are", func() {
		cluster.Spec.Resources.Requests["hugepages-1Gi"] = resource.MustParse("1Gi")
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("HugePages require cpu or memory"))
	})

	It("returns an error when no request is enough to contain shared_buffers, even if the sum is", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		cluster.Spec.Resources.Requests["ugepages-1Gi"] = resource.MustParse("1Gi")
		cluster.Spec.Resources.Requests["hugepages-2Mi"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "2000000kB"
		errors := v.validateResources(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Detail).To(Equal("Memory request is lower than PostgreSQL `shared_buffers` value"))
	})

	It("returns no errors when hugepages-1Gi request is greater than or equal to shared_buffers in GB", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("256Mi")
		cluster.Spec.Resources.Requests["hugepages-1Gi"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "1GB"
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when hugepages-2Mi request is greater than or equal to shared_buffers in GB", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("256Mi")
		cluster.Spec.Resources.Limits["hugepages-2Mi"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "1GB"
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})

	It("returns no errors when shared_buffers is in a format that can't be parsed", func() {
		cluster.Spec.Resources.Requests["memory"] = resource.MustParse("1Gi")
		cluster.Spec.PostgresConfiguration.Parameters["shared_buffers"] = "invalid_value"
		errors := v.validateResources(cluster)
		Expect(errors).To(BeEmpty())
	})
})

var _ = Describe("Tablespaces validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	createFakeTemporaryTbsConf := func(name string) apiv1.TablespaceConfiguration {
		return apiv1.TablespaceConfiguration{
			Name: name,
			Storage: apiv1.StorageConfiguration{
				Size: "10Gi",
			},
		}
	}

	It("should succeed if there is no tablespaces section", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
			},
		}
		Expect(v.validate(cluster)).To(BeEmpty())
	})

	It("should succeed if the tablespaces are ok", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my_tablespace"),
				},
			},
		}
		Expect(v.validate(cluster)).To(BeEmpty())
	})

	It("should produce an error if the tablespace name is too long", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					// each repetition is 14 char long, so 5x14 = 70 char > postgres limit
					createFakeTemporaryTbsConf("my_tablespace1my_tablespace2my_tablespace3my_tablespace4my_tablespace5"),
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(1))
	})

	It("should produce an error if the tablespace name is reserved by Postgres", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("pg_foo"),
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(1))
	})

	It("should produce an error if the tablespace name is not valid", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					// each repetition is 14 char long, so 5x14 = 70 char > postgres limit
					createFakeTemporaryTbsConf("my-^&sdf;"),
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(1))
	})

	It("should produce an error if there are duplicate tablespaces", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my_tablespace"),
					createFakeTemporaryTbsConf("my_TAblespace"),
					createFakeTemporaryTbsConf("another"),
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(1))
	})

	It("should produce an error when tablespace names collide after sanitization", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("foo_bar"),
					createFakeTemporaryTbsConf("foo$bar"),
				},
			},
		}
		errors := v.validate(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(errors[0].Detail).To(ContainSubstring("duplicate volume name"))
	})

	It("should not produce an error when tablespace names are distinct after sanitization", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("foo_bar"),
					createFakeTemporaryTbsConf("baz_qux"),
				},
			},
		}
		Expect(v.validate(cluster)).To(BeEmpty())
	})

	It("should produce an error if the storage configured for the tablespace is invalid", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					// each repetition is 14 char long, so 5x14 = 70 char > postgres limit
					{
						Name: "my_tablespace1",
						Storage: apiv1.StorageConfiguration{
							Size: "10Gibberish",
						},
					},
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(1))
	})

	It("should produce two errors if two tablespaces have errors", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					// each repetition is 14 char long, so 5x14 = 70 char > postgres limit
					{
						Name: "my_tablespace1",
						Storage: apiv1.StorageConfiguration{
							Size: "10Gibberish",
						},
					},
					// each repetition is 14 char long, so 5x14 = 70 char > postgres limit
					createFakeTemporaryTbsConf("my_tablespace1my_tablespace2my_tablespace3my_tablespace4my_tablespace5"),
				},
			},
		}
		Expect(v.validate(cluster)).To(HaveLen(2))
	})

	It("should produce an error if the tablespaces section is deleted", func() {
		oldCluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my-tablespace1"),
				},
			},
		}
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
			},
		}
		Expect(v.validateClusterChanges(cluster, oldCluster)).To(HaveLen(1))
	})

	It("should produce an error if a tablespace is deleted", func() {
		oldCluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my-tablespace1"),
					createFakeTemporaryTbsConf("my-tablespace2"),
				},
			},
		}
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my-tablespace1"),
				},
			},
		}
		Expect(v.validateClusterChanges(cluster, oldCluster)).To(HaveLen(1))
	})

	It("should produce an error if a tablespace is reduced in size", func() {
		oldCluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					createFakeTemporaryTbsConf("my-tablespace1"),
				},
			},
		}
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					{
						Name: "my-tablespace1",
						Storage: apiv1.StorageConfiguration{
							Size: "9Gi",
						},
					},
				},
			},
		}
		Expect(v.validateClusterChanges(cluster, oldCluster)).To(HaveLen(1))
	})

	It("should not complain when the backup section refers to a tbs that is defined", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					{
						Name: "my-tablespace1",
						Storage: apiv1.StorageConfiguration{
							Size: "9Gi",
						},
					},
				},
				Backup: &apiv1.BackupConfiguration{
					VolumeSnapshot: &apiv1.VolumeSnapshotConfiguration{
						TablespaceClassName: map[string]string{
							"my-tablespace1": "random",
						},
					},
				},
			},
		}
		Expect(v.validateTablespaceBackupSnapshot(cluster)).To(BeEmpty())
	})

	It("should complain when the backup section refers to a tbs that is not defined", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "10Gi",
				},
				Tablespaces: []apiv1.TablespaceConfiguration{
					{
						Name: "my-tablespace1",
						Storage: apiv1.StorageConfiguration{
							Size: "9Gi",
						},
					},
				},
				Backup: &apiv1.BackupConfiguration{
					VolumeSnapshot: &apiv1.VolumeSnapshotConfiguration{
						TablespaceClassName: map[string]string{
							"not-present": "random",
						},
					},
				},
			},
		}
		Expect(v.validateTablespaceBackupSnapshot(cluster)).To(HaveLen(1))
	})
})

var _ = Describe("Validate hibernation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("should succeed if hibernation is set to 'on'", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.HibernationAnnotationName: string(utils.HibernationAnnotationValueOn),
				},
			},
		}
		Expect(v.validateHibernationAnnotation(cluster)).To(BeEmpty())
	})

	It("should succeed if hibernation is set to 'off'", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.HibernationAnnotationName: string(utils.HibernationAnnotationValueOff),
				},
			},
		}
		Expect(v.validateHibernationAnnotation(cluster)).To(BeEmpty())
	})

	It("should fail if hibernation is set to an invalid value", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.HibernationAnnotationName: "",
				},
			},
		}
		Expect(v.validateHibernationAnnotation(cluster)).To(HaveLen(1))
	})
})

var _ = Describe("Validate skipEmptyWalArchiveCheck", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	newCluster := func(value string) *apiv1.Cluster {
		return &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.SkipEmptyWalArchiveCheck: value,
				},
			},
		}
	}

	annotationPath := field.NewPath("metadata", "annotations", utils.SkipEmptyWalArchiveCheck).String()

	It("should not warn if the annotation is not set", func() {
		Expect(getSkipEmptyWalArchiveCheckWarnings(&apiv1.Cluster{})).To(BeEmpty())
	})

	DescribeTable("should not warn if the annotation has an allowed value",
		func(value utils.AnnotationStatus) {
			Expect(getSkipEmptyWalArchiveCheckWarnings(newCluster(string(value)))).To(BeEmpty())
		},
		Entry("enabled", utils.AnnotationStatusEnabled),
		Entry("disabled", utils.AnnotationStatusDisabled),
	)

	DescribeTable("should warn and list the allowed values if the annotation has any other value",
		func(value string) {
			warnings := getSkipEmptyWalArchiveCheckWarnings(newCluster(value))
			Expect(warnings).To(HaveLen(1))
			Expect(warnings[0]).To(ContainSubstring(annotationPath))
			Expect(warnings[0]).To(ContainSubstring(`%q`, value))
			Expect(warnings[0]).To(ContainSubstring(`"enabled"`))
			Expect(warnings[0]).To(ContainSubstring(`"disabled"`))
		},
		Entry("a misspelled value", "enable"),
		Entry("an empty value", ""),
	)

	// The reconciliation loop validates existing clusters as if they were being
	// created, and stops reconciling a cluster that fails validation.
	It("is a warning and not an error", func() {
		cluster := newCluster("enable")
		cluster.Name = "cluster-example"
		cluster.Spec.Instances = 3
		cluster.Spec.StorageConfiguration.Size = "1Gi"
		cluster.SetDefaults()

		warnings, err := v.ValidateCreate(context.Background(), cluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(warnings).To(ContainElement(ContainSubstring(annotationPath)))
	})
})

var _ = Describe("validateManagedServices", func() {
	var cluster *apiv1.Cluster
	var v *ClusterCustomValidator

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test",
			},
			Spec: apiv1.ClusterSpec{
				Managed: &apiv1.ManagedConfiguration{
					Services: &apiv1.ManagedServices{
						Additional: []apiv1.ManagedService{},
					},
				},
			},
		}
		v = &ClusterCustomValidator{}
	})

	Context("when Managed or Services is nil", func() {
		It("should return no errors", func() {
			cluster.Spec.Managed = nil
			Expect(v.validateManagedServices(cluster)).To(BeNil())

			cluster.Spec.Managed = &apiv1.ManagedConfiguration{}
			cluster.Spec.Managed.Services = nil
			Expect(v.validateManagedServices(cluster)).To(BeNil())
		})
	})

	Context("when there are no duplicate names", func() {
		It("should return no errors", func() {
			cluster.Spec.Managed.Services.Additional = []apiv1.ManagedService{
				{
					ServiceTemplate: apiv1.ServiceTemplateSpec{
						ObjectMeta: apiv1.Metadata{Name: "service1"},
					},
				},
				{
					ServiceTemplate: apiv1.ServiceTemplateSpec{
						ObjectMeta: apiv1.Metadata{Name: "service2"},
					},
				},
			}
			Expect(v.validateManagedServices(cluster)).To(BeNil())
		})
	})

	Context("when there are duplicate names", func() {
		It("should return an error", func() {
			cluster.Spec.Managed.Services.Additional = []apiv1.ManagedService{
				{
					ServiceTemplate: apiv1.ServiceTemplateSpec{
						ObjectMeta: apiv1.Metadata{Name: "service1"},
					},
				},
				{
					ServiceTemplate: apiv1.ServiceTemplateSpec{
						ObjectMeta: apiv1.Metadata{Name: "service1"},
					},
				},
			}
			errs := v.validateManagedServices(cluster)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(Equal("spec.managed.services.additional"))
			Expect(errs[0].Detail).To(ContainSubstring("contains services with the same .metadata.name"))
		})
	})

	Context("when service template validation fails", func() {
		It("should return an error", func() {
			cluster.Spec.Managed.Services.Additional = []apiv1.ManagedService{
				{
					ServiceTemplate: apiv1.ServiceTemplateSpec{
						ObjectMeta: apiv1.Metadata{Name: ""},
					},
				},
			}
			errs := v.validateManagedServices(cluster)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(Equal("spec.managed.services.additional[0]"))
		})

		It("should not allow reserved service names", func() {
			assertError := func(name string, index int, err *field.Error) {
				expectedDetail := fmt.Sprintf("the service name: '%s' is reserved for operator use", name)
				Expect(err.Type).To(Equal(field.ErrorTypeInvalid))
				Expect(err.Field).To(Equal(fmt.Sprintf("spec.managed.services.additional[%d]", index)))
				Expect(err.Detail).To(Equal(expectedDetail))
			}
			cluster.Spec.Managed.Services.Additional = []apiv1.ManagedService{
				{ServiceTemplate: apiv1.ServiceTemplateSpec{ObjectMeta: apiv1.Metadata{Name: cluster.GetServiceReadWriteName()}}},
				{ServiceTemplate: apiv1.ServiceTemplateSpec{ObjectMeta: apiv1.Metadata{Name: cluster.GetServiceReadName()}}},
				{ServiceTemplate: apiv1.ServiceTemplateSpec{ObjectMeta: apiv1.Metadata{Name: cluster.GetServiceReadOnlyName()}}},
				{ServiceTemplate: apiv1.ServiceTemplateSpec{ObjectMeta: apiv1.Metadata{Name: cluster.GetServiceAnyName()}}},
			}
			errs := v.validateManagedServices(cluster)
			Expect(errs).To(HaveLen(4))
			assertError("test-rw", 0, errs[0])
			assertError("test-r", 1, errs[1])
			assertError("test-ro", 2, errs[2])
			assertError("test-any", 3, errs[3])
		})
	})

	Context("disabledDefault service validation", func() {
		It("should allow the disablement of ro and r service", func() {
			cluster.Spec.Managed.Services.DisabledDefaultServices = []apiv1.ServiceSelectorType{
				apiv1.ServiceSelectorTypeR,
				apiv1.ServiceSelectorTypeRO,
			}
			errs := v.validateManagedServices(cluster)
			Expect(errs).To(BeEmpty())
		})

		It("should not allow the disablement of rw service", func() {
			cluster.Spec.Managed.Services.DisabledDefaultServices = []apiv1.ServiceSelectorType{
				apiv1.ServiceSelectorTypeRW,
			}
			errs := v.validateManagedServices(cluster)
			Expect(errs).To(HaveLen(1))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
			Expect(errs[0].Field).To(Equal("spec.managed.services.disabledDefaultServices"))
		})
	})
})

var _ = Describe("ServiceTemplate Validation", func() {
	var (
		path         *field.Path
		serviceSpecs apiv1.ServiceTemplateSpec
	)

	BeforeEach(func() {
		path = field.NewPath("spec")
	})

	Describe("validateServiceTemplate", func() {
		Context("when name is required", func() {
			It("should return an error if the name is empty", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: ""},
				}

				errs := validateServiceTemplate(path, true, serviceSpecs)
				Expect(errs).To(HaveLen(1))
				Expect(errs[0].Error()).To(ContainSubstring("name is required"))
			})

			It("should not return an error if the name is present", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: "valid-name"},
				}

				errs := validateServiceTemplate(path, true, serviceSpecs)
				Expect(errs).To(BeEmpty())
			})
		})

		Context("when name is not allowed", func() {
			It("should return an error if the name is present", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: "invalid-name"},
				}

				errs := validateServiceTemplate(path, false, serviceSpecs)
				Expect(errs).To(HaveLen(1))
				Expect(errs[0].Error()).To(ContainSubstring("name is not allowed"))
			})

			It("should not return an error if the name is empty", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: ""},
				}

				errs := validateServiceTemplate(path, false, serviceSpecs)
				Expect(errs).To(BeEmpty())
			})
		})

		Context("when selector is present", func() {
			It("should return an error if the selector is present", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: "valid-name"},
					Spec: corev1.ServiceSpec{
						Selector: map[string]string{"app": "test"},
					},
				}

				errs := validateServiceTemplate(path, true, serviceSpecs)
				Expect(errs).To(HaveLen(1))
				Expect(errs[0].Error()).To(ContainSubstring("selector field is managed by the operator"))
			})

			It("should not return an error if the selector is absent", func() {
				serviceSpecs = apiv1.ServiceTemplateSpec{
					ObjectMeta: apiv1.Metadata{Name: "valid-name"},
					Spec: corev1.ServiceSpec{
						Selector: map[string]string{},
					},
				}

				errs := validateServiceTemplate(path, true, serviceSpecs)
				Expect(errs).To(BeEmpty())
			})
		})
	})
})

var _ = Describe("validatePodPatchAnnotation", func() {
	var v *ClusterCustomValidator

	It("returns nil if the annotation is not present", func() {
		cluster := &apiv1.Cluster{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{}}}
		Expect(v.validatePodPatchAnnotation(cluster)).To(BeNil())
	})

	It("returns an error if decoding the JSON patch fails to decode", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.PodPatchAnnotationName: "invalid-json-patch",
				},
			},
		}

		errors := v.validatePodPatchAnnotation(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(errors[0].Field).To(Equal("metadata.annotations." + utils.PodPatchAnnotationName))
		Expect(errors[0].Detail).To(ContainSubstring("error decoding JSON patch"))
	})

	It("returns an error if decoding the JSON patch fails to apply", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.PodPatchAnnotationName: `[{"op": "replace", "path": "/spec/podInvalidSection", "value": "test"}]`,
				},
			},
		}

		errors := v.validatePodPatchAnnotation(cluster)
		Expect(errors).To(HaveLen(1))
		Expect(errors[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(errors[0].Field).To(Equal("metadata.annotations." + utils.PodPatchAnnotationName))
		Expect(errors[0].Detail).To(ContainSubstring("jsonpatch doesn't apply cleanly to the pod"))
	})

	It("returns nil if the JSON patch is decoded successfully", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.PodPatchAnnotationName: `[{"op": "replace", "path": "/metadata/name", "value": "test"}]`,
				},
			},
		}

		Expect(v.validatePodPatchAnnotation(cluster)).To(BeNil())
	})
})

var _ = Describe("validatePluginConfiguration", func() {
	var v *ClusterCustomValidator
	var cluster *apiv1.Cluster
	walPlugin1 := apiv1.PluginConfiguration{
		Name:          "walArchiverPlugin1",
		Enabled:       ptr.To(true),
		IsWALArchiver: ptr.To(true),
	}
	walPlugin2 := apiv1.PluginConfiguration{
		Name:          "walArchiverPlugin2",
		Enabled:       ptr.To(true),
		IsWALArchiver: ptr.To(true),
	}

	BeforeEach(func() {
		v = &ClusterCustomValidator{}
		cluster = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Plugins: []apiv1.PluginConfiguration{},
			},
		}
	})

	It("returns no errors if no plugins are enabled", func() {
		Expect(v.validatePluginConfiguration(cluster)).To(BeNil())
	})

	It("returns an error if a WAL archiver plugin is enabled when barmanObjectStore is configured", func() {
		cluster.Spec.Backup = &apiv1.BackupConfiguration{
			BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{},
		}
		cluster.Spec.Plugins = append(cluster.Spec.Plugins, walPlugin1)
		errs := v.validatePluginConfiguration(cluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring(
			"Cannot enable a WAL archiver plugin when barmanObjectStore is configured"))
	})

	It("returns an error if more than one WAL archiver plugin is enabled", func() {
		cluster.Spec.Plugins = append(cluster.Spec.Plugins, walPlugin1, walPlugin2)
		errs := v.validatePluginConfiguration(cluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring("Cannot enable more than one WAL archiver plugin"))
	})

	It("returns no errors when WAL archiver is enabled", func() {
		cluster.Spec.Plugins = append(cluster.Spec.Plugins, walPlugin1)
		Expect(v.validatePluginConfiguration(cluster)).To(BeNil())
	})

	It("returns an error if the same plugin is enabled more than once", func() {
		cluster.Spec.Plugins = []apiv1.PluginConfiguration{
			{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true)},
			{Name: "barman-cloud.cloudnative-pg.io"},
		}
		errs := v.validatePluginConfiguration(cluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(errs[0].Field).To(Equal("spec.plugins[1].name"))
	})

	It("allows the same plugin name when only one entry is enabled", func() {
		cluster.Spec.Plugins = []apiv1.PluginConfiguration{
			{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true)},
			{Name: "barman-cloud.cloudnative-pg.io", Enabled: ptr.To(false)},
		}
		Expect(v.validatePluginConfiguration(cluster)).To(BeNil())
	})
})

var _ = Describe("liveness probe validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("returns no errors if the liveness pinger annotation is not present", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{},
			},
		}
		Expect(v.validateLivenessPingerProbe(cluster)).To(BeNil())
	})

	It("returns no errors if the liveness pinger annotation is valid", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.LivenessPingerAnnotationName: `{"connectionTimeout": 1000, "requestTimeout": 5000, "enabled": true}`,
				},
			},
		}
		Expect(v.validateLivenessPingerProbe(cluster)).To(BeNil())
	})

	It("returns an error if the liveness pinger annotation is invalid", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.LivenessPingerAnnotationName: `{"requestTimeout": 5000}`,
				},
			},
		}
		errs := v.validateLivenessPingerProbe(cluster)
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring("error decoding liveness pinger config"))
	})
})

var _ = Describe("validateExtensions", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("returns no error when extensions are not specified", func() {
		cluster := &apiv1.Cluster{}
		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns no error if the specified extensions are unique", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
						},
						{
							Name: "extTwo",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns an error per duplicate extension name", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
						},
						{
							Name: "extTwo",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
						},
						{
							Name: "extTwo",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extTwo:1",
							},
						},
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne:1",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))
		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].BadValue).To(Equal("extTwo"))
		Expect(err[1].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[1].BadValue).To(Equal("extOne"))
	})

	It("returns multiple errors for both invalid ExtensionControlPath and DynamicLibraryPath", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/valid/path",
								"",
							},
							DynamicLibraryPath: []string{
								"",
								"/valid/lib/path",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].extension_control_path[1]"))
		Expect(err[1].Field).To(ContainSubstring("extensions[0].dynamic_library_path[0]"))
	})

	It("returns no error when ExtensionControlPath and DynamicLibraryPath are valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/usr/share/postgresql/extension",
								"/opt/custom/extensions",
							},
							DynamicLibraryPath: []string{
								"/usr/lib/postgresql/lib",
								"/opt/custom/lib",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns no error when LdLibraryPath and BinPath are valid", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							LdLibraryPath: []string{
								"/opt/custom/lib",
							},
							BinPath: []string{
								"/opt/custom/bin",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns errors for duplicate ExtensionControlPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/usr/share/postgresql/extension",
								"/opt/custom/extensions",
								"/usr/share/postgresql/extension", // duplicate
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].extension_control_path[2]"))
		Expect(err[0].BadValue).To(Equal("/usr/share/postgresql/extension"))
	})

	It("returns errors for duplicate DynamicLibraryPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							DynamicLibraryPath: []string{
								"/usr/lib/postgresql/lib",
								"/opt/custom/lib",
								"/usr/lib/postgresql/lib",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].dynamic_library_path[2]"))
		Expect(err[0].BadValue).To(Equal("/usr/lib/postgresql/lib"))
	})

	It("returns errors for duplicate LdLibraryPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							LdLibraryPath: []string{
								"/usr/lib/postgresql/lib",
								"/opt/custom/lib",
								"/usr/lib/postgresql/lib",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].ld_library_path[2]"))
		Expect(err[0].BadValue).To(Equal("/usr/lib/postgresql/lib"))
	})

	It("returns an error for empty LdLibraryPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							LdLibraryPath: []string{
								"/valid/path",
								"",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].ld_library_path[1]"))
	})

	It("returns errors for duplicate BinPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							BinPath: []string{
								"/usr/local/bin",
								"/opt/custom/bin",
								"/usr/local/bin",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].bin_path[2]"))
		Expect(err[0].BadValue).To(Equal("/usr/local/bin"))
	})

	It("returns an error for empty BinPath entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							BinPath: []string{
								"/valid/path",
								"",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Field).To(ContainSubstring("extensions[0].bin_path[1]"))
	})

	It("returns an error for path traversal in path lists", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"../../etc",
							},
							DynamicLibraryPath: []string{
								"../escape",
							},
							LdLibraryPath: []string{
								"lib/../../../secret",
							},
							BinPath: []string{
								"../bin",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(4))
		Expect(err[0].Field).To(ContainSubstring("extension_control_path[0]"))
		Expect(err[1].Field).To(ContainSubstring("dynamic_library_path[0]"))
		Expect(err[2].Field).To(ContainSubstring("ld_library_path[0]"))
		Expect(err[3].Field).To(ContainSubstring("bin_path[0]"))
	})

	It("returns an error for an absolute path with embedded traversal that escapes", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/a/../../../../etc",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Field).To(ContainSubstring("extension_control_path[0]"))
	})

	It("returns no error for a path traversal that does not escape", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/opt/custom/share",
							},
							DynamicLibraryPath: []string{
								"a/b/../../share",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns an error for a relative path that escapes via leading traversal", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"../../mount-evil",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Field).To(ContainSubstring("extension_control_path[0]"))
	})

	It("returns an error for a path that escapes only once joined under a deeper, realistic mount point", func() {
		// the Collect*Paths functions join these paths under a
		// multi-segment mount point at runtime (e.g. "/extensions/<name>"),
		// not a single-segment one. A containment check resolved against a
		// shallower placeholder base would wrongly accept these.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"../mount/lib",
							},
							DynamicLibraryPath: []string{
								"../../../mount/x",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))
		Expect(err[0].Field).To(ContainSubstring("extension_control_path[0]"))
		Expect(err[1].Field).To(ContainSubstring("dynamic_library_path[0]"))
	})

	It("returns errors for duplicates in both LdLibraryPath and BinPath", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							LdLibraryPath: []string{
								"/usr/lib/postgresql/lib",
								"/usr/lib/postgresql/lib",
							},
							BinPath: []string{
								"/usr/lib/postgresql/bin",
								"/usr/lib/postgresql/bin",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))

		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].BadValue).To(Equal("/usr/lib/postgresql/lib"))

		Expect(err[1].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[1].BadValue).To(Equal("/usr/lib/postgresql/bin"))
	})

	It("returns errors for duplicates in both ExtensionControlPath and DynamicLibraryPath", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							ExtensionControlPath: []string{
								"/usr/share/postgresql/extension",
								"/usr/share/postgresql/extension",
							},
							DynamicLibraryPath: []string{
								"/usr/lib/postgresql/lib",
								"/usr/lib/postgresql/lib",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))

		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].BadValue).To(Equal("/usr/share/postgresql/extension"))

		Expect(err[1].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[1].BadValue).To(Equal("/usr/lib/postgresql/lib"))
	})

	It("returns an error for forbidden env entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							Env: []apiv1.ExtensionEnvVar{
								{
									Name:  "PATH",
									Value: "/my/binary/path",
								},
								{
									Name:  "LD_LIBRARY_PATH",
									Value: "/my/library/path",
								},
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))

		Expect(err[0].Type).To(Equal(field.ErrorTypeForbidden))
		Expect(err[0].Field).To(Equal("spec.postgresql.extensions[0].env[0].name"))

		Expect(err[1].Type).To(Equal(field.ErrorTypeForbidden))
		Expect(err[1].Field).To(Equal("spec.postgresql.extensions[0].env[1].name"))
	})

	It("returns an error for reserved env entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							Env: []apiv1.ExtensionEnvVar{
								{
									Name:  "PGDATA",
									Value: "/some/path",
								},
								{
									Name:  "CNPG_SECRET",
									Value: "some_value",
								},
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(2))

		Expect(err[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(err[0].Field).To(Equal("spec.postgresql.extensions[0].env[0].name"))
		Expect(err[0].BadValue).To(Equal("PGDATA"))

		Expect(err[1].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(err[1].Field).To(Equal("spec.postgresql.extensions[0].env[1].name"))
		Expect(err[1].BadValue).To(Equal("CNPG_SECRET"))
	})

	It("returns an error for duplicate env entries", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							Env: []apiv1.ExtensionEnvVar{
								{
									Name:  "FOO",
									Value: "foo",
								},
								{
									Name:  "FOO",
									Value: "bar",
								},
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))

		Expect(err[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(err[0].BadValue).To(Equal("FOO"))
		Expect(err[0].Field).To(Equal("spec.postgresql.extensions[0].env[1].name"))
	})

	It("returns an error for unknown placeholders in env values", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							Env: []apiv1.ExtensionEnvVar{
								{
									Name:  "GOOD",
									Value: "${image_root}/lib",
								},
								{
									Name:  "BAD",
									Value: "${image_rot}/lib",
								},
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))

		Expect(err[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(err[0].Field).To(Equal("spec.postgresql.extensions[0].env[1].value"))
	})

	It("accepts escaped placeholders in env values", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "extOne",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "extOne",
							},
							Env: []apiv1.ExtensionEnvVar{
								{
									Name:  "LITERAL",
									Value: "$${not_a_placeholder}",
								},
								{
									Name:  "MIXED",
									Value: "$${escaped}/${image_root}/lib",
								},
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(BeEmpty())
	})

	It("returns an error when extension names collide after underscore sanitization", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "pg_ivm",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg_ivm:latest",
							},
						},
						{
							Name: "pg-ivm",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg-ivm:latest",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(err[0].Field).To(ContainSubstring("extensions[1].name"))
		Expect(err[0].BadValue).To(Equal("pg-ivm"))
		Expect(err[0].Detail).To(ContainSubstring("duplicate volume name"))
	})

	It("returns no error when extension names with underscores don't collide", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "pg_ivm",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg_ivm:latest",
							},
						},
						{
							Name: "pg_stat",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg_stat:latest",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns no error when extension names have mixed underscores and hyphens without collisions", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "pg_foo-bar",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg_foo-bar:latest",
							},
						},
						{
							Name: "pg-foo_baz",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg-foo_baz:latest",
							},
						},
					},
				},
			},
		}

		Expect(v.validateExtensions(cluster)).To(BeEmpty())
	})

	It("returns an error when three extensions collide after sanitization", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Extensions: []apiv1.ExtensionConfiguration{
						{
							Name: "pgstat",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pgstat:latest",
							},
						},
						{
							Name: "pg_stat",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg_stat:latest",
							},
						},
						{
							Name: "pg-stat",
							ImageVolumeSource: corev1.ImageVolumeSource{
								Reference: "pg-stat:latest",
							},
						},
					},
				},
			},
		}

		err := v.validateExtensions(cluster)
		Expect(err).To(HaveLen(1))
		Expect(err[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(err[0].Field).To(ContainSubstring("extensions[2].name"))
		Expect(err[0].BadValue).To(Equal("pg-stat"))
	})
})

var _ = Describe("getInTreeBarmanWarnings", func() {
	It("returns no warnings when BarmanObjectStore is not configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup:           nil,
				ExternalClusters: nil,
			},
		}
		Expect(getInTreeBarmanWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning when BarmanObjectStore is configured in backup", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{},
				},
			},
		}
		warnings := getInTreeBarmanWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("spec.backup.barmanObjectStore"))
		Expect(warnings[0]).To(ContainSubstring("removed in CloudNativePG 1.32.0"))
	})

	It("returns warnings for multiple external clusters with BarmanObjectStore", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{
					{BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{}},
					{BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{}},
				},
			},
		}
		warnings := getInTreeBarmanWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("spec.externalClusters.0.barmanObjectStore"))
		Expect(warnings[0]).To(ContainSubstring("spec.externalClusters.1.barmanObjectStore"))
	})

	It("returns warnings for both backup and external clusters with BarmanObjectStore", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{},
				},
				ExternalClusters: []apiv1.ExternalCluster{
					{BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{}},
				},
			},
		}
		warnings := getInTreeBarmanWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("spec.backup.barmanObjectStore"))
		Expect(warnings[0]).To(ContainSubstring("spec.externalClusters.0.barmanObjectStore"))
	})
})

var _ = Describe("native Barman Cloud support removal on clusters", func() {
	const barmanPath = "spec.backup.barmanObjectStore"

	v := &ClusterCustomValidator{}

	newCluster := func(inBackup, inExternalClusters bool, mutators ...func(*apiv1.Cluster)) *apiv1.Cluster {
		objectStore := &apiv1.BarmanObjectStoreConfiguration{
			DestinationPath: "s3://bucket/path",
			BarmanCredentials: apiv1.BarmanCredentials{
				AWS: &apiv1.S3Credentials{InheritFromIAMRole: true},
			},
		}
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: "default"},
			Spec: apiv1.ClusterSpec{
				Instances:            3,
				StorageConfiguration: apiv1.StorageConfiguration{Size: "1Gi"},
			},
		}
		if inBackup {
			cluster.Spec.Backup = &apiv1.BackupConfiguration{BarmanObjectStore: objectStore}
		}
		if inExternalClusters {
			cluster.Spec.ExternalClusters = []apiv1.ExternalCluster{
				{Name: "origin", BarmanObjectStore: objectStore},
			}
		}
		for _, mutate := range mutators {
			mutate(cluster)
		}
		Expect((&ClusterCustomDefaulter{}).Default(context.Background(), cluster)).To(Succeed())
		return cluster
	}

	It("rejects a new cluster using it for backups", func(ctx SpecContext) {
		_, err := v.ValidateCreate(ctx, newCluster(true, false))
		Expect(forbiddenFields(err)).To(ConsistOf(barmanPath))
	})

	It("admits a new cluster carrying it only in the external clusters", func(ctx SpecContext) {
		_, err := v.ValidateCreate(ctx, newCluster(false, true))
		Expect(err).ToNot(HaveOccurred())
	})

	DescribeTable("on a cluster recovering from an external cluster",
		func(ctx SpecContext, usePlugin, initialized, rejected bool) {
			cluster := newCluster(false, true, func(cluster *apiv1.Cluster) {
				cluster.Spec.Bootstrap = &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{Source: "origin"},
				}
				if usePlugin {
					cluster.Spec.ExternalClusters[0].PluginConfiguration = &apiv1.PluginConfiguration{
						Name: "barman-cloud.cloudnative-pg.io",
					}
				}
				if initialized {
					meta.SetStatusCondition(&cluster.Status.Conditions, metav1.Condition{
						Type:   string(apiv1.ConditionInitialized),
						Status: metav1.ConditionTrue,
						Reason: string(apiv1.BootstrapCompleted),
					})
				}
			})

			_, err := v.ValidateCreate(ctx, cluster)
			if rejected {
				Expect(forbiddenFields(err)).To(ConsistOf("spec.externalClusters[0].barmanObjectStore"))
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
		},
		Entry("rejects a new one using only the object store", false, false, true),
		Entry("admits a new one with a plugin in charge of the source", true, false, false),
		Entry("admits an initialized one, that kept the object store", false, true, false),
	)

	DescribeTable("on a new replica cluster",
		func(ctx SpecContext, canStream, rejected bool) {
			cluster := newCluster(false, true, func(cluster *apiv1.Cluster) {
				cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
					Source:  "origin",
				}
				cluster.Spec.Bootstrap = &apiv1.BootstrapConfiguration{
					Recovery: &apiv1.BootstrapRecovery{Source: "origin"},
				}
				if canStream {
					cluster.Spec.Bootstrap = &apiv1.BootstrapConfiguration{
						PgBaseBackup: &apiv1.BootstrapPgBaseBackup{Source: "origin"},
					}
					cluster.Spec.ExternalClusters[0].ConnectionParameters = map[string]string{
						"host": "origin-rw",
					}
				}
			})

			_, err := v.ValidateCreate(ctx, cluster)
			if rejected {
				Expect(forbiddenFields(err)).To(ConsistOf("spec.externalClusters[0].barmanObjectStore"))
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
		},
		Entry("rejects the one following its source only through it", false, true),
		Entry("admits the one that can also stream from its source", true, false),
	)

	DescribeTable("on update",
		func(ctx SpecContext, oldUsesIt, newUsesIt, rejected bool) {
			_, err := v.ValidateUpdate(ctx, newCluster(oldUsesIt, false), newCluster(newUsesIt, false))
			if rejected {
				Expect(forbiddenFields(err)).To(ConsistOf(barmanPath))
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
		},
		Entry("rejects a cluster that starts using it", false, true, true),
		Entry("admits a cluster that was already using it", true, true, false),
		Entry("admits a cluster that stops using it", true, false, false),
	)

	It("rejects an update that adds a new use of it to a cluster already using it", func(ctx SpecContext) {
		old := newCluster(true, true)
		updated := newCluster(true, true, func(cluster *apiv1.Cluster) {
			cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
				Enabled: ptr.To(true),
				Source:  "origin",
			}
		})

		_, err := v.ValidateUpdate(ctx, old, updated)
		Expect(forbiddenFields(err)).To(ConsistOf("spec.externalClusters[0].barmanObjectStore"))
	})

	DescribeTable("on a cluster stored before the upgrade",
		func(ctx SpecContext, inBackup, inExternalClusters, validationDisabled bool, expectedPhase string) {
			cluster := newCluster(inBackup, inExternalClusters)
			if validationDisabled {
				cluster.Annotations = map[string]string{
					utils.WebhookValidationAnnotationName: "disabled",
				}
			}
			cli := fake.NewClientBuilder().
				WithScheme(scheme.BuildWithAllKnownScheme()).
				WithObjects(cluster).
				WithStatusSubresource(&apiv1.Cluster{}).
				Build()

			_, err := NewClusterAdmissionGuard().EnsureResourceIsAdmitted(
				ctx,
				guard.AdmissionParams[*apiv1.Cluster]{Object: cluster, Client: cli, ApplyChanges: true},
			)
			if expectedPhase == "" {
				Expect(err).ToNot(HaveOccurred())
			} else {
				Expect(err).To(MatchError(reconcile.TerminalError(nil)))
			}

			var stored apiv1.Cluster
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), &stored)).To(Succeed())
			Expect(stored.Status.Phase).To(Equal(expectedPhase))
		},
		Entry("flags as invalid the one using it for backups", true, false, false, apiv1.PhaseDefinitionInvalid),
		Entry("admits the one carrying it only in the external clusters", false, true, false, ""),
		Entry("admits the one using it for backups with the validation disabled", true, false, true, ""),
	)

	It("flags as invalid a stored replica cluster following its source only through it", func(ctx SpecContext) {
		cluster := newCluster(false, true, func(cluster *apiv1.Cluster) {
			cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
				Enabled: ptr.To(true),
				Source:  "origin",
			}
		})
		cli := fake.NewClientBuilder().
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			WithStatusSubresource(&apiv1.Cluster{}).
			Build()

		_, err := NewClusterAdmissionGuard().EnsureResourceIsAdmitted(
			ctx,
			guard.AdmissionParams[*apiv1.Cluster]{Object: cluster, Client: cli, ApplyChanges: true},
		)
		Expect(err).To(MatchError(reconcile.TerminalError(nil)))

		var stored apiv1.Cluster
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), &stored)).To(Succeed())
		Expect(stored.Status.Phase).To(Equal(apiv1.PhaseDefinitionInvalid))
	})
})

var _ = Describe("getRetentionPolicyWarnings", func() {
	It("returns no warnings if the retention policy is used with the in-tree backup support", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					RetentionPolicy:   "this retention policy", //nolint:staticcheck // deprecated, still validated until removal
					BarmanObjectStore: &apiv1.BarmanObjectStoreConfiguration{},
				},
			},
		}

		warnings := getRetentionPolicyWarnings(cluster)
		Expect(warnings).To(BeEmpty())
	})

	It("return a warning when retention policies are declared and not used", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Backup: &apiv1.BackupConfiguration{
					RetentionPolicy: "this retention policy", //nolint:staticcheck // deprecated, still validated until removal
				},
			},
		}

		warnings := getRetentionPolicyWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
	})
})

var _ = Describe("getStorageWarnings", func() {
	It("returns no warnings when storage is properly configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "1Gi",
				},
			},
		}
		Expect(getStorageWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warnings when PVC template has storage configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("1Gi"),
							},
						},
					},
				},
			},
		}
		Expect(getStorageWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning when both storageClass and storageClassName are specified", func() {
		storageClass := "fast-ssd"
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					StorageClass: &storageClass,
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						StorageClassName: &storageClass,
					},
				},
			},
		}
		warnings := getStorageWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.storageClass"))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.pvcTemplate.storageClassName"))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.storageClass value will be used"))
	})

	It("returns a warning when both size and storage requests are specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "1Gi",
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("2Gi"),
							},
						},
					},
				},
			},
		}
		warnings := getStorageWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.size"))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.pvcTemplate.resources.requests.storage"))
		Expect(warnings[0]).To(ContainSubstring("spec.storage.size value will be used"))
	})

	It("returns multiple warnings when both storage conflicts exist", func() {
		storageClass := "fast-ssd"
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size:         "1Gi",
					StorageClass: &storageClass,
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						StorageClassName: &storageClass,
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("2Gi"),
							},
						},
					},
				},
			},
		}
		warnings := getStorageWarnings(cluster)
		Expect(warnings).To(HaveLen(2))
		Expect(warnings[0]).To(ContainSubstring("storageClass"))
		Expect(warnings[1]).To(ContainSubstring("size"))
	})

	It("returns warnings for WAL storage configuration conflicts", func() {
		storageClass := "fast-ssd"
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				WalStorage: &apiv1.StorageConfiguration{
					Size:         "500Mi",
					StorageClass: &storageClass,
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						StorageClassName: &storageClass,
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("1Gi"),
							},
						},
					},
				},
			},
		}
		warnings := getStorageWarnings(cluster)
		Expect(warnings).To(HaveLen(2))
		Expect(warnings[0]).To(ContainSubstring("spec.walStorage.storageClass"))
		Expect(warnings[1]).To(ContainSubstring("spec.walStorage.size"))
	})

	It("returns warnings for both storage and WAL storage conflicts", func() {
		storageClass := "fast-ssd"
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size:         "1Gi",
					StorageClass: &storageClass,
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						StorageClassName: &storageClass,
					},
				},
				WalStorage: &apiv1.StorageConfiguration{
					Size: "500Mi",
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("1Gi"),
							},
						},
					},
				},
			},
		}
		warnings := getStorageWarnings(cluster)
		Expect(warnings).To(HaveLen(2))
		Expect(warnings[0]).To(ContainSubstring("spec.storage"))
		Expect(warnings[1]).To(ContainSubstring("spec.walStorage"))
	})

	It("returns no warnings when WAL storage is nil", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "1Gi",
				},
				WalStorage: nil,
			},
		}
		Expect(getStorageWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warnings when PVC template is nil", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size:                          "1Gi",
					PersistentVolumeClaimTemplate: nil,
				},
			},
		}
		Expect(getStorageWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warnings when storage requests are zero", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				StorageConfiguration: apiv1.StorageConfiguration{
					Size: "1Gi",
					PersistentVolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{},
						},
					},
				},
			},
		}
		Expect(getStorageWarnings(cluster)).To(BeEmpty())
	})
})

var _ = Describe("failoverQuorum annotation validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("fails if the annotation value is wrong", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.FailoverQuorumAnnotationName: "toast",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
			},
		}

		errList := v.validateFailoverQuorumAlphaAnnotation(cluster)
		Expect(errList).To(HaveLen(1))
	})

	It("fails if the annotation is active but no synchronous replication is configured", func() {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.FailoverQuorumAnnotationName: "t",
				},
			},
			Spec: apiv1.ClusterSpec{
				Instances: 3,
			},
		}

		errList := v.validateFailoverQuorumAlphaAnnotation(cluster)
		Expect(errList).To(HaveLen(1))
	})
})

var _ = Describe("failoverQuorum validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("accepts two or more instances", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 2,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Number:         1,
						FailoverQuorum: true,
					},
				},
			},
		}

		errList := v.validateFailoverQuorum(cluster)
		Expect(errList).To(BeEmpty())

		cluster.Spec.Instances = 3
		errList = v.validateFailoverQuorum(cluster)
		Expect(errList).To(BeEmpty())
	})

	It("check if the number of external synchronous replicas is coherent", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Number: 1,
						StandbyNamesPre: []string{
							"one",
							"two",
						},
						StandbyNamesPost: []string{
							"three",
							"four",
						},
						FailoverQuorum: true,
					},
				},
			},
		}

		errList := v.validateFailoverQuorum(cluster)
		Expect(errList).To(HaveLen(1))
	})

	Context("with the wildcard in the standby names", func() {
		newCluster := func(pre, post []string, failoverQuorum bool) *apiv1.Cluster {
			return &apiv1.Cluster{
				Spec: apiv1.ClusterSpec{
					Instances: 3,
					PostgresConfiguration: apiv1.PostgresConfiguration{
						Synchronous: &apiv1.SynchronousReplicaConfiguration{
							Number:           2,
							StandbyNamesPre:  pre,
							StandbyNamesPost: post,
							FailoverQuorum:   failoverQuorum,
						},
					},
				},
			}
		}

		initialized := []metav1.Condition{{
			Type:   string(apiv1.ConditionInitialized),
			Status: metav1.ConditionTrue,
		}}

		DescribeTable("rejects the wildcard on a cluster that is not initialized",
			func(pre, post []string) {
				Expect(v.validateFailoverQuorum(newCluster(pre, post, false))).To(BeEmpty())
				Expect(v.validateFailoverQuorum(newCluster(pre, post, true))).To(HaveLen(1))
			},
			Entry("in standbyNamesPre", []string{"*"}, nil),
			Entry("in standbyNamesPost", nil, []string{"*"}),
		)

		It("accepts the wildcard on an initialized cluster and warns about it", func() {
			cluster := newCluster([]string{"*"}, nil, true)
			cluster.Status.Conditions = initialized

			Expect(v.validateFailoverQuorum(cluster)).To(BeEmpty())
			Expect(v.getAdmissionWarnings(cluster)).To(ContainElement(ContainSubstring(`"*"`)))
			Expect(v.getAdmissionWarnings(newCluster([]string{"*"}, nil, false))).
				ToNot(ContainElement(ContainSubstring(`"*"`)))
		})

		It("rejects an update that introduces it", func() {
			running := func(pre []string, failoverQuorum bool) *apiv1.Cluster {
				cluster := newCluster(pre, nil, failoverQuorum)
				cluster.Status.Conditions = initialized
				return cluster
			}

			Expect(v.validateClusterChanges(running([]string{"*"}, true), running([]string{"*"}, true))).
				To(BeEmpty())
			Expect(v.validateClusterChanges(running([]string{"*"}, false), running(nil, true))).
				To(BeEmpty())
			Expect(v.validateClusterChanges(running([]string{"*"}, true), running(nil, true))).
				To(HaveLen(1))
			Expect(v.validateClusterChanges(running([]string{"*"}, true), running([]string{"*"}, false))).
				To(HaveLen(1))
		})

		It("reports the wildcard error once on a cluster that is not initialized", func() {
			updated := newCluster([]string{"*"}, nil, true)
			errs := append(v.validate(updated), v.validateClusterChanges(updated, newCluster(nil, nil, true))...)
			var wildcardErrs field.ErrorList
			for _, err := range errs {
				if strings.Contains(err.Detail, `"*"`) {
					wildcardErrs = append(wildcardErrs, err)
				}
			}
			Expect(wildcardErrs).To(HaveLen(1))
		})
	})
})

var _ = Describe("podSelectorRefs validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("accepts a valid configuration", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSelectorRefs: []apiv1.PodSelectorRef{
					{
						Name: "app-pods",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "myapp"},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					PgHBA: []string{
						"hostssl mydb myuser ${podselector:app-pods} scram-sha-256",
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(BeEmpty())
	})

	It("accepts an empty configuration", func() {
		cluster := &apiv1.Cluster{}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(BeEmpty())
	})

	It("rejects undefined pod selector in pg_hba", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PostgresConfiguration: apiv1.PostgresConfiguration{
					PgHBA: []string{
						"hostssl mydb myuser ${podselector:undefined-ref} scram-sha-256",
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeInvalid))
		Expect(result[0].Detail).To(ContainSubstring("undefined-ref"))
	})

	It("rejects duplicate podSelectorRefs names", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSelectorRefs: []apiv1.PodSelectorRef{
					{
						Name: "app-pods",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "myapp"},
						},
					},
					{
						Name: "app-pods",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "other"},
						},
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeDuplicate))
	})

	It("rejects invalid label selector", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSelectorRefs: []apiv1.PodSelectorRef{
					{
						Name: "bad-selector",
						Selector: metav1.LabelSelector{
							MatchExpressions: []metav1.LabelSelectorRequirement{
								{
									Key:      "app",
									Operator: "InvalidOperator",
								},
							},
						},
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).ToNot(BeEmpty())
	})

	It("rejects multiple podselector references in a single pg_hba line", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSelectorRefs: []apiv1.PodSelectorRef{
					{
						Name: "app1",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "one"},
						},
					},
					{
						Name: "app2",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "two"},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					PgHBA: []string{
						"host all all ${podselector:app1} ${podselector:app2} md5",
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeInvalid))
	})

	It("accepts defined but unreferenced selectors", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				PodSelectorRefs: []apiv1.PodSelectorRef{
					{
						Name: "app-pods",
						Selector: metav1.LabelSelector{
							MatchLabels: map[string]string{"app": "myapp"},
						},
					},
				},
				PostgresConfiguration: apiv1.PostgresConfiguration{
					PgHBA: []string{
						"host all all 10.0.0.0/8 md5",
					},
				},
			},
		}
		result := v.validatePodSelectorRefs(cluster)
		Expect(result).To(BeEmpty())
	})
})

var _ = Describe("ServiceAccount configuration validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	It("accepts cluster without serviceAccountName or serviceAccountTemplate", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{},
		}
		result := v.validateServiceAccountConfig(cluster)
		Expect(result).To(BeEmpty())
	})

	It("accepts cluster with only serviceAccountName specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ServiceAccountName: "shared-sa",
			},
		}
		result := v.validateServiceAccountConfig(cluster)
		Expect(result).To(BeEmpty())
	})

	It("accepts cluster with only serviceAccountTemplate specified", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ServiceAccountTemplate: &apiv1.ServiceAccountTemplate{},
			},
		}
		result := v.validateServiceAccountConfig(cluster)
		Expect(result).To(BeEmpty())
	})

	It("rejects cluster with both serviceAccountName and serviceAccountTemplate", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ServiceAccountName:     "shared-sa",
				ServiceAccountTemplate: &apiv1.ServiceAccountTemplate{},
			},
		}
		result := v.validateServiceAccountConfig(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.serviceAccountName"))
		Expect(result[0].Detail).To(ContainSubstring("mutually exclusive"))
	})
})

var _ = Describe("getPrimaryIsolationTimingWarnings", func() {
	clusterWith := func(enabled *bool, requestTimeout int, lease *apiv1.PrimaryLeaseConfiguration) *apiv1.Cluster {
		return &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances:    3,
				PrimaryLease: lease,
				Probes: &apiv1.ProbesConfiguration{
					Liveness: &apiv1.LivenessProbe{
						IsolationCheck: &apiv1.IsolationCheckConfiguration{
							Enabled:        enabled,
							RequestTimeout: requestTimeout,
						},
					},
				},
			},
		}
	}

	It("returns no warning with the default timings", func() {
		Expect(getPrimaryIsolationTimingWarnings(clusterWith(ptr.To(true), 1000, nil))).To(BeEmpty())
	})

	DescribeTable("warns when the step-down bound is not below the lease duration",
		func(requestTimeout int, renewDeadline int32) {
			cluster := clusterWith(ptr.To(true), requestTimeout, &apiv1.PrimaryLeaseConfiguration{
				RenewDeadlineSeconds: ptr.To(renewDeadline),
			})
			warnings := getPrimaryIsolationTimingWarnings(cluster)
			Expect(warnings).To(HaveLen(1))
			Expect(warnings[0]).To(ContainSubstring("15s"))
		},
		// 12s + 2s + 1s = 15s: a replica may promote at the same instant the
		// isolated primary asks for its shutdown, so there is no margin left.
		Entry("exactly at the lease duration", 1000, int32(12)),
		Entry("past it through the request timeout alone", 3000, int32(10)),
	)

	It("returns no warning when the isolation check is disabled", func() {
		cluster := clusterWith(ptr.To(false), 1000, &apiv1.PrimaryLeaseConfiguration{
			RenewDeadlineSeconds: ptr.To(int32(14)),
		})
		Expect(getPrimaryIsolationTimingWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warning when the isolation check has not been defaulted", func() {
		cluster := clusterWith(nil, 1000, &apiv1.PrimaryLeaseConfiguration{
			RenewDeadlineSeconds: ptr.To(int32(14)),
		})
		Expect(getPrimaryIsolationTimingWarnings(cluster)).To(BeEmpty())
		Expect(getPrimaryIsolationTimingWarnings(&apiv1.Cluster{})).To(BeEmpty())
	})

	It("is reported through the admission warnings", func() {
		cluster := clusterWith(ptr.To(true), 1000, &apiv1.PrimaryLeaseConfiguration{
			RenewDeadlineSeconds: ptr.To(int32(14)),
		})
		v := &ClusterCustomValidator{}
		Expect(v.getAdmissionWarnings(cluster)).To(ContainElement(ContainSubstring("isolated primary")))
	})
})

var _ = Describe("getLivenessProbeGracePeriodWarnings", func() {
	clusterWith := func(leaseDuration *int32, gracePeriod *int64) *apiv1.Cluster {
		cluster := &apiv1.Cluster{Spec: apiv1.ClusterSpec{Instances: 3}}
		if leaseDuration != nil {
			cluster.Spec.PrimaryLease = &apiv1.PrimaryLeaseConfiguration{LeaseDurationSeconds: leaseDuration}
		}
		if gracePeriod != nil {
			cluster.Spec.Probes = &apiv1.ProbesConfiguration{
				Liveness: &apiv1.LivenessProbe{Probe: apiv1.Probe{TerminationGracePeriodSeconds: gracePeriod}},
			}
		}
		return cluster
	}

	It("returns no warning with the default timings", func() {
		Expect(getLivenessProbeGracePeriodWarnings(&apiv1.Cluster{})).To(BeEmpty())
	})

	DescribeTable("checks the default grace period derived from the lease",
		func(leaseDuration int32, expectWarning bool) {
			warnings := getLivenessProbeGracePeriodWarnings(clusterWith(ptr.To(leaseDuration), nil))
			if expectWarning {
				Expect(warnings).To(HaveLen(1))
				return
			}
			Expect(warnings).To(BeEmpty())
		},
		// The default is a third of the lease: 2s for 7s and 6s, against a
		// limit of 2s and 1s.
		Entry("at the shortest lease the default fits", int32(7), false),
		Entry("below it", int32(6), true),
		Entry("with a long lease", int32(60), false),
	)

	DescribeTable("checks the grace period set by the user",
		func(leaseDuration *int32, gracePeriod int64, expectWarning bool) {
			warnings := getLivenessProbeGracePeriodWarnings(clusterWith(leaseDuration, ptr.To(gracePeriod)))
			if expectWarning {
				Expect(warnings).To(HaveLen(1))
				Expect(warnings[0]).To(ContainSubstring("%ds", gracePeriod))
				return
			}
			Expect(warnings).To(BeEmpty())
		},
		Entry("at the limit of the default lease", nil, int64(10), false),
		Entry("past the limit of the default lease", nil, int64(11), true),
		Entry("a short lease with a value that fits", ptr.To(int32(6)), int64(1), false),
		Entry("a long lease with a value past its limit", ptr.To(int32(30)), int64(26), true),
	)

	It("is reported through the admission warnings", func() {
		v := &ClusterCustomValidator{}
		Expect(v.getAdmissionWarnings(clusterWith(nil, ptr.To(int64(30))))).
			To(ContainElement(ContainSubstring("stuck primary")))
	})
})

var _ = Describe("getSynchronousReplicationWarnings", func() {
	It("returns no warning for a single-instance cluster", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{Instances: 1},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning for a multi-instance cluster with no synchronous replication", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{Instances: 3},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(HaveLen(1))
	})

	It("returns no warning when the current synchronous replication API is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Method: apiv1.SynchronousReplicaConfigurationMethodAny,
						Number: 1,
					},
				},
			},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warning when the legacy synchronous replication API is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
				MinSyncReplicas: 1,
			},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning when only maxSyncReplicas is set", func() {
		// minSyncReplicas is the floor that self-healing can't erase: with it
		// left at zero, a transient shortfall of ready replicas collapses the
		// effective synchronous requirement to zero (see getSyncReplicasData
		// in pkg/postgres/replication/legacy.go), so maxSyncReplicas alone does
		// not guarantee durability.
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
				MaxSyncReplicas: 2,
			},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(HaveLen(1))
	})

	It("returns no warning for a replica cluster", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				ReplicaCluster: &apiv1.ReplicaClusterConfiguration{
					Enabled: ptr.To(true),
				},
			},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning for a two-instance cluster with no synchronous replication", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{Instances: 2},
		}
		Expect(getSynchronousReplicationWarnings(cluster)).To(HaveLen(1))
	})

	It("is raised on both creation and update", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{Instances: 3},
		}
		v := &ClusterCustomValidator{}

		createWarnings, _ := v.ValidateCreate(context.Background(), cluster)
		Expect(createWarnings).To(ContainElement(ContainSubstring("no synchronous replication configured")))

		updateWarnings, _ := v.ValidateUpdate(context.Background(), cluster, cluster)
		Expect(updateWarnings).To(ContainElement(ContainSubstring("no synchronous replication configured")))
	})
})

var _ = Describe("getLegacySynchronousReplicationWarnings", func() {
	It("returns no warning when only the current synchronous replication API is configured", func() {
		cluster := &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Instances: 3,
				PostgresConfiguration: apiv1.PostgresConfiguration{
					Synchronous: &apiv1.SynchronousReplicaConfiguration{
						Method: apiv1.SynchronousReplicaConfigurationMethodAny,
						Number: 1,
					},
				},
			},
		}
		Expect(getLegacySynchronousReplicationWarnings(cluster)).To(BeEmpty())
	})

	DescribeTable("lists the legacy fields in use in a single warning",
		func(configure func(*apiv1.Cluster), expectedPaths string) {
			cluster := &apiv1.Cluster{Spec: apiv1.ClusterSpec{Instances: 3}}
			configure(cluster)

			warnings := getLegacySynchronousReplicationWarnings(cluster)
			Expect(warnings).To(HaveLen(1))
			Expect(warnings[0]).To(ContainSubstring("Found usage in: " + expectedPaths + "."))
		},
		Entry("minSyncReplicas", func(c *apiv1.Cluster) {
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.MinSyncReplicas = 1
		}, "spec.minSyncReplicas"),
		Entry("maxSyncReplicas", func(c *apiv1.Cluster) {
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.MaxSyncReplicas = 2
		}, "spec.maxSyncReplicas"),
		Entry("syncReplicaElectionConstraint", func(c *apiv1.Cluster) {
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.PostgresConfiguration.SyncReplicaElectionConstraint.Enabled = true
		}, "spec.postgresql.syncReplicaElectionConstraint"),
		Entry("all of them", func(c *apiv1.Cluster) {
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.MinSyncReplicas = 1
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.MaxSyncReplicas = 2
			//nolint:staticcheck // legacy synchronous replication, deprecated but still supported until 1.33
			c.Spec.PostgresConfiguration.SyncReplicaElectionConstraint.Enabled = true
		}, "spec.minSyncReplicas, spec.maxSyncReplicas, spec.postgresql.syncReplicaElectionConstraint"),
	)
})

var _ = Describe("getFailureDomainTopologyWarnings", func() {
	makeCluster := func(failureDomainKeys []string, conditions []metav1.Condition) *apiv1.Cluster {
		cluster := &apiv1.Cluster{}
		cluster.Spec.PostgresConfiguration.Synchronous = &apiv1.SynchronousReplicaConfiguration{
			Method:                apiv1.SynchronousReplicaConfigurationMethodAny,
			Number:                1,
			NodeFailureDomainKeys: failureDomainKeys,
		}
		cluster.Status.Conditions = conditions
		return cluster
	}

	It("returns no warning when no failure domain keys are set", func() {
		cluster := makeCluster(nil, []metav1.Condition{
			{
				Type:    string(apiv1.ConditionSyncReplicationTopologySatisfied),
				Status:  metav1.ConditionFalse,
				Reason:  string(apiv1.ConditionReasonInsufficientCrossDomainReplicas),
				Message: "No cross-domain replica exists.",
			},
		})
		Expect(getFailureDomainTopologyWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warning when the condition is True", func() {
		cluster := makeCluster([]string{"topology.kubernetes.io/zone"}, []metav1.Condition{
			{
				Type:    string(apiv1.ConditionSyncReplicationTopologySatisfied),
				Status:  metav1.ConditionTrue,
				Reason:  string(apiv1.ConditionReasonTopologySatisfied),
				Message: "Enough electable synchronous standbys are in a different failure domain than the primary.",
			},
		})
		Expect(getFailureDomainTopologyWarnings(cluster)).To(BeEmpty())
	})

	It("returns no warning when the condition is absent", func() {
		cluster := makeCluster([]string{"topology.kubernetes.io/zone"}, nil)
		Expect(getFailureDomainTopologyWarnings(cluster)).To(BeEmpty())
	})

	It("returns a warning when the condition is False due to insufficient cross-domain replicas", func() {
		cluster := makeCluster([]string{"topology.kubernetes.io/zone"}, []metav1.Condition{
			{
				Type:    string(apiv1.ConditionSyncReplicationTopologySatisfied),
				Status:  metav1.ConditionFalse,
				Reason:  string(apiv1.ConditionReasonInsufficientCrossDomainReplicas),
				Message: "Not enough electable synchronous standbys in a different failure domain than the primary.",
			},
		})
		warnings := getFailureDomainTopologyWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("topology constraint is not currently satisfied"))
		Expect(warnings[0]).To(ContainSubstring("Not enough electable synchronous standbys"))
	})

	It("returns a warning when the condition is False due to topology not extracted", func() {
		cluster := makeCluster([]string{"topology.kubernetes.io/zone"}, []metav1.Condition{
			{
				Type:    string(apiv1.ConditionSyncReplicationTopologySatisfied),
				Status:  metav1.ConditionFalse,
				Reason:  string(apiv1.ConditionReasonTopologyNotExtracted),
				Message: "Topology labels could not be extracted from pods or nodes.",
			},
		})
		warnings := getFailureDomainTopologyWarnings(cluster)
		Expect(warnings).To(HaveLen(1))
		Expect(warnings[0]).To(ContainSubstring("topology constraint is not currently satisfied"))
		Expect(warnings[0]).To(ContainSubstring("Topology labels could not be extracted"))
	})
})

var _ = Describe("pg_basebackup tablespaceMapping validation", func() {
	var v *ClusterCustomValidator
	BeforeEach(func() {
		v = &ClusterCustomValidator{}
	})

	clusterWithMapping := func(entries ...apiv1.TablespaceMappingEntry) *apiv1.Cluster {
		return &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				ExternalClusters: []apiv1.ExternalCluster{{Name: "origin"}},
				Tablespaces: []apiv1.TablespaceConfiguration{
					{Name: "fast"},
					{Name: "archive"},
				},
				Bootstrap: &apiv1.BootstrapConfiguration{
					PgBaseBackup: &apiv1.BootstrapPgBaseBackup{
						Source:            "origin",
						TablespaceMapping: entries,
					},
				},
			},
		}
	}

	It("accepts a valid mapping", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: "/data/pg/fast"},
			apiv1.TablespaceMappingEntry{Name: "archive", SourceLocation: "/data/pg/archive"},
		)
		Expect(v.validateBootstrapPgBaseBackupSource(cluster)).To(BeEmpty())
	})

	It("accepts a missing mapping", func() {
		Expect(v.validateBootstrapPgBaseBackupSource(clusterWithMapping())).To(BeEmpty())
	})

	It("rejects a tablespace not declared in spec.tablespaces", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "unknown", SourceLocation: "/data/pg/unknown"})
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[0].name"))
	})

	It("rejects a relative source location", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: "data/pg/fast"})
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[0].sourceLocation"))
	})

	It("rejects a source location containing '='", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: "/data/pg=fast"})
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[0].sourceLocation"))
	})

	It("rejects a source location containing a backslash", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: `/data/pg\fast`})
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[0].sourceLocation"))
	})

	It("rejects a duplicated source location", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: "/data/pg/ts"},
			apiv1.TablespaceMappingEntry{Name: "archive", SourceLocation: "/data/pg/ts"},
		)
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[1].sourceLocation"))
	})

	// pg_basebackup canonicalizes the paths before matching them
	It("rejects the same source location written in a different way", func() {
		cluster := clusterWithMapping(
			apiv1.TablespaceMappingEntry{Name: "fast", SourceLocation: "/data/pg/ts"},
			apiv1.TablespaceMappingEntry{Name: "archive", SourceLocation: "/data//pg/./ts/"},
		)
		result := v.validateBootstrapPgBaseBackupSource(cluster)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Type).To(Equal(field.ErrorTypeDuplicate))
		Expect(result[0].Field).To(Equal("spec.bootstrap.pg_basebackup.tablespaceMapping[1].sourceLocation"))
	})
})
