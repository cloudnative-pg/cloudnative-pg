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

package postgres

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL configuration creation", func() {
	settings := map[string]string{
		"shared_buffers": "1024MB",
	}

	It("apply the default settings", func() {
		info := ConfigurationInfo{
			Settings:           CnpgConfigurationSettings,
			MajorVersion:       17,
			UserSettings:       settings,
			IncludingMandatory: true,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(len(config.configs)).To(BeNumerically(">", 1))
		Expect(config.GetConfig("hot_standby")).To(Equal("true"))
	})

	It("enforce the mandatory values", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 17,
			UserSettings: map[string]string{
				"hot_standby": "off",
			},
			IncludingMandatory: true,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig("hot_standby")).To(Equal("true"))
	})

	It("generate a config file", func() {
		info := ConfigurationInfo{
			Settings:           CnpgConfigurationSettings,
			MajorVersion:       17,
			UserSettings:       settings,
			IncludingMandatory: true,
		}
		conf := CreatePostgresqlConfiguration(info)
		confFile, sha256 := CreatePostgresqlConfFile(conf)
		Expect(sha256).NotTo(BeEmpty())
		Expect(confFile).To(Not(BeEmpty()))
		Expect(len(strings.Split(confFile, "\n"))).To(BeNumerically(">", 2))
	})

	It("ignores internal configs in config hash", func() {
		info := ConfigurationInfo{
			Settings:           CnpgConfigurationSettings,
			MajorVersion:       17,
			UserSettings:       settings,
			IncludingMandatory: true,
		}
		conf := CreatePostgresqlConfiguration(info)
		confFile, sha256 := CreatePostgresqlConfFile(conf)
		Expect(sha256).NotTo(BeEmpty())
		Expect(confFile).To(Not(BeEmpty()))

		conf.OverwriteConfig("cnpg.some_internal_setting", "some_value")
		newConfFile, newSha256 := CreatePostgresqlConfFile(conf)
		Expect(newSha256).NotTo(BeEmpty())
		Expect(newConfFile).To(Not(BeEmpty()))
		Expect(newSha256).To(Equal(sha256))
		Expect(newConfFile).To(Not(BeEquivalentTo(confFile)))
	})

	It("is sorted by parameter name", func() {
		settings := map[string]string{
			"shared_buffers":  "128KB",
			"log_destination": "stderr",
		}
		confFile, sha256 := CreatePostgresqlConfFile(&PgConfiguration{settings})
		Expect(sha256).NotTo(BeEmpty())
		Expect(confFile).To(ContainSubstring("log_destination = 'stderr'\nshared_buffers = '128KB'\n"))
	})

	It("escapes backslashes, quotes and control characters in parameter values", func() {
		settings := map[string]string{
			"log_line_prefix": `%m [%p] \'%u\'` + "\n",
		}
		confFile, _ := CreatePostgresqlConfFile(&PgConfiguration{settings})
		Expect(confFile).To(ContainSubstring(
			`log_line_prefix = '%m [%p] \\''%u\\''\n'` + "\n",
		))
	})

	It("produces a byte-exact, reproducible layout", func() {
		// Lock the on-disk layout of postgresql.conf:
		//   1. non-cnpg keys sorted alphabetically
		//   2. cnpg.* keys (other than the sha256) sorted alphabetically
		//   3. cnpg.config_sha256 ALWAYS last
		// The sha256 hash is computed over (1) only. Any deviation from this
		// layout changes every cluster's config-file bytes on upgrade and
		// must be done deliberately. cnpg.synchronous_standby_names_metadata
		// is included to anchor the sha256-last invariant: alphabetically it
		// would sort after cnpg.config_sha256, and reordering would rewrite
		// every sync-replication cluster's postgresql.conf on upgrade.
		settings := map[string]string{
			"max_connections":                         "100",
			"shared_buffers":                          "128MB",
			"cnpg.some_internal":                      "value",
			"cnpg.synchronous_standby_names_metadata": "ANY 1 (a, b)",
		}
		confFile, sum := CreatePostgresqlConfFile(&PgConfiguration{settings})

		const expectedHash = "61d267eaf0cf58ed4279ce5fdd3866b1d9874ff4f63539f6933df62450933d8a"
		expected := "max_connections = '100'\n" +
			"shared_buffers = '128MB'\n" +
			"cnpg.some_internal = 'value'\n" +
			"cnpg.synchronous_standby_names_metadata = 'ANY 1 (a, b)'\n" +
			"cnpg.config_sha256 = '" + expectedHash + "'\n"

		Expect(sum).To(Equal(expectedHash))
		Expect(confFile).To(Equal(expected))
	})

	When("version is 13", func() {
		It("will use appropriate settings", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       13,
				UserSettings:       settings,
				IncludingMandatory: true,
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("wal_keep_size")).To(Equal("512MB"))
			Expect(config.GetConfig("wal_level")).To(Equal("logical"))
			Expect(config.GetConfig("shared_memory_type")).To(Equal("mmap"))
		})
	})

	When("replica cluster is being configured", func() {
		It("will set archive_mode to always", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       13,
				UserSettings:       settings,
				IncludingMandatory: true,
				IsReplicaCluster:   true,
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("archive_mode")).To(Equal("always"))
		})
	})

	When("a primary cluster is configured", func() {
		It("will set archive_mode to on", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       13,
				UserSettings:       settings,
				IncludingMandatory: true,
				IsReplicaCluster:   false,
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("archive_mode")).To(Equal("on"))
		})
	})

	It("adds shared_preload_library correctly", func() {
		info := ConfigurationInfo{
			Settings:                         CnpgConfigurationSettings,
			MajorVersion:                     13,
			IncludingMandatory:               true,
			IncludingSharedPreloadLibraries:  true,
			AdditionalSharedPreloadLibraries: []string{"some_library", "another_library", ""},
		}
		config := CreatePostgresqlConfiguration(info)
		libraries := strings.Split(config.GetConfig(SharedPreloadLibraries), ",")
		Expect(len(info.AdditionalSharedPreloadLibraries)).To(BeNumerically(">", len(libraries)))
		Expect(libraries).Should(SatisfyAll(
			ContainElements("some_library", "another_library"), Not(ContainElement(""))))
	})

	It("checks if PreserveFixedSettingsFromUser works properly", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 13,
			UserSettings: map[string]string{
				"ssl":                     "off",
				"recovery_target_name":    "test",
				"Archive_Cleanup_Command": "/bin/true",
			},
		}
		By("making sure it enforces fixed parameters if false", func() {
			info.PreserveFixedSettingsFromUser = false
			info.IncludingMandatory = false
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("ssl")).To(Equal(""))
			Expect(config.GetConfig("recovery_target_name")).To(Equal(""))
			Expect(config.GetConfig("Archive_Cleanup_Command")).To(Equal(""))
		})

		By("making sure it doesn't enforce fixed parameters if true", func() {
			info.PreserveFixedSettingsFromUser = true
			info.IncludingMandatory = false
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("ssl")).To(Equal("off"))
			Expect(config.GetConfig("recovery_target_name")).To(Equal("test"))
		})
		By("making sure it enforces fixed parameters if IncludingMandatory is true too", func() {
			info.PreserveFixedSettingsFromUser = true
			info.IncludingMandatory = true
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("ssl")).To(Equal("on"))
			Expect(config.GetConfig("recovery_target_name")).To(Equal(""))
		})
		By("making sure it enforces fixed parameters if IncludingMandatory is true, "+
			"but PreserveFixedSettingsFromUser is false ", func() {
			info.PreserveFixedSettingsFromUser = false
			info.IncludingMandatory = true
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig("ssl")).To(Equal("on"))
			Expect(config.GetConfig("recovery_target_name")).To(Equal(""))
		})
	})

	Context("allow_alter_system", func() {
		When("PostgreSQL >= 17", func() {
			It("can properly set allow_alter_system to on", func() {
				info := ConfigurationInfo{
					IsAlterSystemEnabled: true,
					MajorVersion:         17,
					IncludingMandatory:   true,
				}
				config := CreatePostgresqlConfiguration(info)
				Expect(config.GetConfig("allow_alter_system")).To(Equal("on"))
			})

			It("can properly set allow_alter_system to off", func() {
				info := ConfigurationInfo{
					IsAlterSystemEnabled: false,
					MajorVersion:         18,
					IncludingMandatory:   true,
				}
				config := CreatePostgresqlConfiguration(info)
				Expect(config.GetConfig("allow_alter_system")).To(Equal("off"))
			})
		})

		When("PostgreSQL <17", func() {
			It("should not set allow_alter_system", func() {
				info := ConfigurationInfo{
					IsAlterSystemEnabled: false,
					MajorVersion:         14,
					IncludingMandatory:   true,
				}
				config := CreatePostgresqlConfiguration(info)
				value, ok := config.configs["allow_alter_system"]
				Expect(ok).To(BeFalse())
				Expect(value).To(BeEmpty())
			})
			It("should not set allow_alter_system", func() {
				info := ConfigurationInfo{
					IsAlterSystemEnabled: true,
					MajorVersion:         14,
					IncludingMandatory:   true,
				}
				config := CreatePostgresqlConfiguration(info)
				value, ok := config.configs["allow_alter_system"]
				Expect(ok).To(BeFalse())
				Expect(value).To(BeEmpty())
			})
		})
	})
})

var _ = Describe("pg_hba.conf generation", func() {
	specRules := []string{
		"one",
		"two",
		"three",
	}

	It("insert the spec configuration between an header and a footer when the version can not be parsed", func() {
		Expect(CreateHBARules(specRules, HBAOptions{DefaultAuthenticationMethod: "md5"})).To(
			ContainSubstring("\ntwo\n"))
	})

	It("really use the passed default authentication method", func() {
		Expect(CreateHBARules(specRules, HBAOptions{DefaultAuthenticationMethod: "this-one"})).To(
			ContainSubstring("\nhost all all all this-one\n"))
	})

	It("really uses the ldapConfigString", func() {
		Expect(CreateHBARules(specRules, HBAOptions{
			DefaultAuthenticationMethod: "defaultAuthenticationMethod",
			LDAPConfigString:            "ldapConfigString",
		})).To(
			ContainSubstring("\nldapConfigString\n"))
	})

	It("expands podselector references inline", func() {
		rules := []string{
			"hostssl mydb myuser ${podselector:app} scram-sha-256",
			"host all all 10.244.0.0/16 md5",
		}
		result, err := CreateHBARules(rules, HBAOptions{
			DefaultAuthenticationMethod: "md5",
			SelectorIPs: map[string][]string{
				"app": {"10.0.0.5", "10.0.0.12"},
			},
		})
		Expect(err).ShouldNot(HaveOccurred())
		Expect(result).To(ContainSubstring("\nhostssl mydb myuser 10.0.0.5/32 scram-sha-256\n"))
		Expect(result).To(ContainSubstring("\nhostssl mydb myuser 10.0.0.12/32 scram-sha-256\n"))
		Expect(result).To(ContainSubstring("\nhost all all 10.244.0.0/16 md5\n"))
	})

	It("omits podselector lines when selector matches no pods", func() {
		rules := []string{
			"hostssl mydb myuser ${podselector:empty} scram-sha-256",
			"host all all 10.244.0.0/16 md5",
		}
		result, err := CreateHBARules(rules, HBAOptions{
			DefaultAuthenticationMethod: "md5",
			SelectorIPs: map[string][]string{
				"empty": {},
			},
		})
		Expect(err).ShouldNot(HaveOccurred())
		Expect(result).NotTo(ContainSubstring("podselector"))
		Expect(result).To(ContainSubstring("\nhost all all 10.244.0.0/16 md5\n"))
	})
})

var _ = Describe("pg_ident.conf generation", func() {
	specRules := []string{
		"test someone else",
	}

	It("contains the default map when no mappings are added", func() {
		Expect(CreateIdentRules(make([]string, 0), "someone")).To(
			ContainSubstring("\nlocal someone postgres\n"))
	})

	It("contains the default map and additional mappings when added", func() {
		rules, _ := CreateIdentRules(specRules, "someone")
		Expect(rules).To(ContainSubstring("\nlocal someone postgres\n"))
		Expect(rules).To(ContainSubstring("\ntest someone else\n"))
	})
})

var _ = Describe("pgaudit", func() {
	var pgaudit *ManagedExtension
	BeforeEach(func() {
		pgaudit = nil
		for i, ext := range ManagedExtensions {
			if ext.Name == "pgaudit" {
				pgaudit = &ManagedExtensions[i]
				break
			}
		}
		Expect(pgaudit).ToNot(BeNil())
	})

	It("is enabled", func() {
		userConfigsWithPgAudit := make(map[string]string, 1)
		userConfigsWithPgAudit["pgaudit.xxx"] = "test"
		Expect(pgaudit.IsUsed(userConfigsWithPgAudit)).To(BeTrue())
	})

	It("is not enabled", func() {
		userConfigsWithNoPgAudit := make(map[string]string, 1)
		Expect(pgaudit.IsUsed(userConfigsWithNoPgAudit)).To(BeFalse())
	})

	It("adds pgaudit to shared_preload_library", func() {
		info := ConfigurationInfo{
			Settings:                        CnpgConfigurationSettings,
			MajorVersion:                    13,
			UserSettings:                    map[string]string{"pgaudit.something": "something"},
			IncludingSharedPreloadLibraries: true,
			IncludingMandatory:              true,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig(SharedPreloadLibraries)).To(Equal("pgaudit"))
		info.AdditionalSharedPreloadLibraries = []string{"other_library"}
		config2 := CreatePostgresqlConfiguration(info)
		libraries := strings.Split(config2.GetConfig(SharedPreloadLibraries), ",")
		Expect(libraries).ToNot(ContainElement(""))
		Expect(libraries).To(ContainElements("pgaudit", "other_library"))
	})

	It("adds pg_stat_statements to shared_preload_library", func() {
		info := ConfigurationInfo{
			Settings:                        CnpgConfigurationSettings,
			MajorVersion:                    13,
			UserSettings:                    map[string]string{"pg_stat_statements.something": "something"},
			IncludingMandatory:              true,
			IncludingSharedPreloadLibraries: true,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig(SharedPreloadLibraries)).To(Equal("pg_stat_statements"))
		info.AdditionalSharedPreloadLibraries = []string{"other_library"}
		config2 := CreatePostgresqlConfiguration(info)
		libraries := strings.Split(config2.GetConfig(SharedPreloadLibraries), ",")
		Expect(libraries).ToNot(ContainElement(""))
		Expect(libraries).To(ContainElements("pg_stat_statements", "other_library"))
	})

	It("adds pg_stat_statements and pgaudit to shared_preload_library", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 13,
			UserSettings: map[string]string{
				"pg_stat_statements.something": "something",
				"pgaudit.somethingelse":        "somethingelse",
			},
			IncludingMandatory:              true,
			IncludingSharedPreloadLibraries: true,
		}
		config := CreatePostgresqlConfiguration(info)
		libraries := strings.Split(config.GetConfig(SharedPreloadLibraries), ",")
		Expect(libraries).To(HaveLen(2))
		Expect(libraries).ToNot(ContainElement(""))
		Expect(libraries).To(ContainElements("pg_stat_statements", "pgaudit"))
	})
})

var _ = Describe("pg_failover_slots", func() {
	It("adds pg_failover_slots to shared_preload_library", func() {
		info := ConfigurationInfo{
			Settings:                        CnpgConfigurationSettings,
			MajorVersion:                    13,
			UserSettings:                    map[string]string{"pg_failover_slots.something": "something"},
			IncludingMandatory:              true,
			IncludingSharedPreloadLibraries: true,
		}
		config := CreatePostgresqlConfiguration(info)
		libraries := strings.Split(config.GetConfig(SharedPreloadLibraries), ",")
		Expect(libraries).To(HaveLen(1))
		Expect(libraries).ToNot(ContainElement(""))
		Expect(libraries).To(ContainElements("pg_failover_slots"))
	})
})

var _ = Describe("recovery_min_apply_delay", func() {
	It("is not added when zero", func() {
		info := ConfigurationInfo{
			Settings:                        CnpgConfigurationSettings,
			MajorVersion:                    13,
			UserSettings:                    map[string]string{"pg_failover_slots.something": "something"},
			IncludingMandatory:              true,
			IncludingSharedPreloadLibraries: true,
			RecoveryMinApplyDelay:           0,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig(ParameterRecoveryMinApplyDelay)).To(BeEmpty())
	})

	It("is added to the configuration when specified", func() {
		info := ConfigurationInfo{
			Settings:                        CnpgConfigurationSettings,
			MajorVersion:                    13,
			UserSettings:                    map[string]string{"pg_failover_slots.something": "something"},
			IncludingMandatory:              true,
			IncludingSharedPreloadLibraries: true,
			RecoveryMinApplyDelay:           1 * time.Hour,
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig(ParameterRecoveryMinApplyDelay)).To(Equal("3600s"))
	})
})

var _ = Describe("PostgreSQL Extensions", func() {
	Context("configuring extension_control_path and dynamic_library_path", func() {
		const (
			share1 = ExtensionsBaseDirectory + "/postgis/share"
			share2 = ExtensionsBaseDirectory + "/pgvector/share"
			lib1   = ExtensionsBaseDirectory + "/postgis/lib"
			lib2   = ExtensionsBaseDirectory + "/pgvector/lib"
		)
		sharePaths := strings.Join([]string{share1, share2}, ":")
		libPaths := strings.Join([]string{lib1, lib2}, ":")

		It("both empty when there are no Extensions defined", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       18,
				IncludingMandatory: true,
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig(ExtensionControlPath)).To(BeEmpty())
			Expect(config.GetConfig(DynamicLibraryPath)).To(BeEmpty())
		})

		It("configures them when an Extension is defined", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       18,
				IncludingMandatory: true,
				AdditionalExtensions: &AdditionalExtensionConfiguration{
					ExtensionControlPath: []string{share1, share2},
					DynamicLibraryPath:   []string{lib1, lib2},
				},
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig(ExtensionControlPath)).To(BeEquivalentTo("$system:" + sharePaths))
			Expect(config.GetConfig(DynamicLibraryPath)).To(BeEquivalentTo("$libdir:" + libPaths))
		})

		It("keeps only the defaults when the Extensions contribute no directory", func() {
			info := ConfigurationInfo{
				Settings:             CnpgConfigurationSettings,
				MajorVersion:         18,
				IncludingMandatory:   true,
				AdditionalExtensions: &AdditionalExtensionConfiguration{},
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig(ExtensionControlPath)).To(BeEquivalentTo("$system"))
			Expect(config.GetConfig(DynamicLibraryPath)).To(BeEquivalentTo("$libdir"))
		})

		It("correctly merges the configuration with UserSettings", func() {
			info := ConfigurationInfo{
				Settings:           CnpgConfigurationSettings,
				MajorVersion:       18,
				IncludingMandatory: true,
				UserSettings: map[string]string{
					ExtensionControlPath: "/my/extension/path",
					DynamicLibraryPath:   "/my/library/path",
				},
				AdditionalExtensions: &AdditionalExtensionConfiguration{
					ExtensionControlPath: []string{share1, share2},
					DynamicLibraryPath:   []string{lib1, lib2},
				},
			}
			config := CreatePostgresqlConfiguration(info)
			Expect(config.GetConfig(ExtensionControlPath)).To(BeEquivalentTo("$system:" + sharePaths + ":/my/extension/path"))
			Expect(config.GetConfig(DynamicLibraryPath)).To(BeEquivalentTo("$libdir:" + libPaths + ":/my/library/path"))
		})
	})
})

var _ = Describe("PostgreSQL parameter names", func() {
	DescribeTable("NormalizeParameterName folds only ASCII letters",
		func(name, expected string) {
			Expect(NormalizeParameterName(name)).To(Equal(expected))
		},
		Entry("lowercase", "work_mem", "work_mem"),
		Entry("mixed case", "Work_Mem", "work_mem"),
		Entry("extension namespace", "PGAudit.Log", "pgaudit.log"),
		Entry("Kelvin sign is not a K", "wor\u212A_mem", "wor\u212A_mem"),
	)

	DescribeTable("GetParameter ignores the case of the names",
		func(parameters map[string]string, expected string, expectedFound bool) {
			for _, name := range []string{"work_mem", "Work_Mem", "WORK_MEM"} {
				value, found := GetParameter(parameters, name)
				Expect(found).To(Equal(expectedFound), name)
				Expect(value).To(Equal(expected), name)
			}
		},
		Entry("nil map", nil, "", false),
		Entry("not present", map[string]string{"shared_buffers": "1GB"}, "", false),
		Entry("lowercase", map[string]string{"work_mem": "8MB"}, "8MB", true),
		Entry("mixed case", map[string]string{"Work_Mem": "8MB"}, "8MB", true),
		Entry("lowercase wins", map[string]string{"Work_Mem": "8MB", "work_mem": "16MB"}, "16MB", true),
		Entry("last spelling wins", map[string]string{"WORK_MEM": "8MB", "Work_Mem": "16MB"}, "16MB", true),
		Entry("Kelvin sign is another name", map[string]string{"wor\u212A_mem": "8MB"}, "", false),
	)

	DescribeTable("GetParameter returns the value that PostgreSQL reads from the rendered file",
		func(parameters map[string]string, expected string) {
			confFile, _ := CreatePostgresqlConfFile(CreatePostgresqlConfiguration(ConfigurationInfo{
				Settings:     CnpgConfigurationSettings,
				MajorVersion: 17,
				UserSettings: parameters,
			}))

			// PostgreSQL uses the last line setting a parameter
			var rendered []string
			for line := range strings.SplitSeq(confFile, "\n") {
				if key, value, ok := strings.Cut(line, " = "); ok && strings.EqualFold(key, "work_mem") {
					rendered = append(rendered, value)
				}
			}
			Expect(rendered).To(HaveLen(len(parameters)))

			value, found := GetParameter(parameters, "work_mem")
			Expect(found).To(BeTrue())
			Expect(value).To(Equal(expected))
			Expect(rendered[len(rendered)-1]).To(Equal("'" + value + "'"))
		},
		Entry("without the lowercase name", map[string]string{"Work_Mem": "8MB", "WORK_MEM": "16MB"}, "8MB"),
		Entry("with the lowercase name",
			map[string]string{"Work_Mem": "8MB", "WORK_MEM": "16MB", "work_mem": "4MB"}, "4MB"),
	)

	It("merges the mixed-case extension_control_path and dynamic_library_path of the user", func() {
		info := ConfigurationInfo{
			Settings:           CnpgConfigurationSettings,
			MajorVersion:       18,
			IncludingMandatory: true,
			UserSettings: map[string]string{
				"Extension_Control_Path": "/my/extension/path",
				"Dynamic_Library_Path":   "/my/library/path",
			},
			AdditionalExtensions: &AdditionalExtensionConfiguration{
				ExtensionControlPath: []string{"/extensions/share"},
				DynamicLibraryPath:   []string{"/extensions/lib"},
			},
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfigurationParameters()).To(And(
			HaveKeyWithValue(ExtensionControlPath, "$system:/extensions/share:/my/extension/path"),
			HaveKeyWithValue(DynamicLibraryPath, "$libdir:/extensions/lib:/my/library/path"),
			Not(HaveKey("Extension_Control_Path")),
			Not(HaveKey("Dynamic_Library_Path")),
		))
	})

	It("detects a managed extension whatever the case of its parameters", func() {
		Expect(IsManagedExtensionUsed("pgaudit", map[string]string{"PGAudit.log": "all"})).To(BeTrue())
		Expect(IsManagedExtensionUsed("pgaudit", map[string]string{"work_mem": "8MB"})).To(BeFalse())
	})

	It("reads sync_replication_slots whatever the case of its name", func() {
		info := ConfigurationInfo{
			Settings:                 CnpgConfigurationSettings,
			MajorVersion:             17,
			IncludingMandatory:       true,
			SynchronizedStandbySlots: []string{"_cnpg_slot"},
			UserSettings:             map[string]string{"Sync_Replication_Slots": "on"},
		}
		config := CreatePostgresqlConfiguration(info)
		Expect(config.GetConfig("synchronized_standby_slots")).To(Equal("_cnpg_slot"))
	})

	It("overrides a default whatever the case of the name", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 17,
			UserSettings: map[string]string{"Archive_Timeout": "1min"},
		}
		Expect(CreatePostgresqlConfiguration(info).GetConfigurationParameters()).To(And(
			HaveKeyWithValue("Archive_Timeout", "1min"),
			Not(HaveKey("archive_timeout")),
		))
	})

	It("keeps a lowercase name already in the user settings", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 17,
			UserSettings: map[string]string{"Archive_Timeout": "1min", "archive_timeout": "5min"},
		}
		config := CreatePostgresqlConfiguration(info).GetConfigurationParameters()
		Expect(config).To(HaveKeyWithValue("Archive_Timeout", "1min"))
		Expect(config).To(HaveKeyWithValue("archive_timeout", "5min"))
	})

	It("ignores the case of the fixed parameter names", func() {
		info := ConfigurationInfo{
			Settings:     CnpgConfigurationSettings,
			MajorVersion: 17,
			UserSettings: map[string]string{"Archive_Command": "/bin/true"},
		}
		Expect(CreatePostgresqlConfiguration(info).GetConfig("Archive_Command")).To(BeEmpty())
	})
})
