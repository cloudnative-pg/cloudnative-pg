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
	"k8s.io/apimachinery/pkg/util/validation/field"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Database validation", func() {
	var v *DatabaseCustomValidator

	createExtensionSpec := func(name string) apiv1.ExtensionSpec {
		return apiv1.ExtensionSpec{
			DatabaseObjectSpec: apiv1.DatabaseObjectSpec{
				Name:   name,
				Ensure: apiv1.EnsurePresent,
			},
		}
	}
	createSchemaSpec := func(name string) apiv1.SchemaSpec {
		return apiv1.SchemaSpec{
			DatabaseObjectSpec: apiv1.DatabaseObjectSpec{
				Name:   name,
				Ensure: apiv1.EnsurePresent,
			},
		}
	}
	createFDWSpec := func(name string) apiv1.FDWSpec {
		return apiv1.FDWSpec{
			DatabaseObjectSpec: apiv1.DatabaseObjectSpec{
				Name:   name,
				Ensure: apiv1.EnsurePresent,
			},
		}
	}

	// helper to extract the field paths (e.g. spec.extensions[1].name) from the error list
	extractErrorFields := func(errs field.ErrorList) []string {
		res := make([]string, 0, len(errs))
		for _, e := range errs {
			res = append(res, e.Field)
		}
		return res
	}

	// expectDuplicateErrors validates that we have exactly the expected duplicate errors with correct bad values
	expectDuplicateErrors := func(errs field.ErrorList, expected map[string]string) {
		Expect(errs).To(HaveLen(len(expected)))
		for path, val := range expected {
			var found *field.Error
			for i := range errs {
				if errs[i].Field == path {
					found = errs[i]
					break
				}
			}
			Expect(found).To(HaveOccurred(), "missing duplicate error for %s", path)
			Expect(found.Type).To(Equal(field.ErrorTypeDuplicate), "expected duplicate error type for %s", path)
			Expect(found.BadValue).To(Equal(val), "unexpected bad value for %s", path)
		}
	}

	BeforeEach(func() {
		v = &DatabaseCustomValidator{}
	})

	It("doesn't complain when extensions and schemas are null", func() {
		db := &apiv1.Database{Spec: apiv1.DatabaseSpec{}}
		errs := v.validate(db)
		Expect(errs).To(BeEmpty())
	})

	It("doesn't complain if there are no duplicate extensions and no duplicate schemas", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Extensions: []apiv1.ExtensionSpec{
					createExtensionSpec("postgis"),
				},
				Schemas: []apiv1.SchemaSpec{
					createSchemaSpec("test_schema"),
				},
			},
		}
		errs := v.validate(db)
		Expect(errs).To(BeEmpty())
	})

	It("complains if there are duplicate extensions", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Extensions: []apiv1.ExtensionSpec{
					createExtensionSpec("postgis"),
					createExtensionSpec("postgis"),
					createExtensionSpec("cube"),
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.extensions[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.extensions[1].name": "postgis"})
	})

	It("complains if there are duplicate schemas", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					createSchemaSpec("test_one"),
					createSchemaSpec("test_two"),
					createSchemaSpec("test_two"),
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.schemas[2].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.schemas[2].name": "test_two"})
	})

	It("doesn't complain with distinct schema permissions usage and create names", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "analytics", Ensure: apiv1.EnsurePresent},
						Permissions: &apiv1.SchemaPermissionsSpec{
							Usage:  []apiv1.UsageSpec{{Name: "reader"}, {Name: "writer"}},
							Create: []apiv1.UsageSpec{{Name: "app_owner"}},
						},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(errs).To(BeEmpty())
	})

	It("complains if there are duplicate names within schema permissions usage", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "analytics", Ensure: apiv1.EnsurePresent},
						Permissions: &apiv1.SchemaPermissionsSpec{
							Usage: []apiv1.UsageSpec{
								{Name: "reader", Type: apiv1.GrantUsageSpecType},
								{Name: "reader", Type: apiv1.RevokeUsageSpecType},
							},
						},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.schemas[0].permissions.usage[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.schemas[0].permissions.usage[1].name": "reader"})
	})

	It("complains if there are duplicate names within schema permissions create", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "analytics", Ensure: apiv1.EnsurePresent},
						Permissions: &apiv1.SchemaPermissionsSpec{
							Create: []apiv1.UsageSpec{{Name: "app_owner"}, {Name: "app_owner"}},
						},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.schemas[0].permissions.create[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.schemas[0].permissions.create[1].name": "app_owner"})
	})

	It("complains when the PUBLIC pseudo-role is named twice with a different case", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "analytics", Ensure: apiv1.EnsurePresent},
						Permissions: &apiv1.SchemaPermissionsSpec{
							Usage: []apiv1.UsageSpec{
								{Name: "public", Type: apiv1.GrantUsageSpecType},
								{Name: "PUBLIC", Type: apiv1.RevokeUsageSpecType},
							},
						},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.schemas[0].permissions.usage[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.schemas[0].permissions.usage[1].name": "PUBLIC"})
	})

	It("doesn't fold role names that only differ in case", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Schemas: []apiv1.SchemaSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "analytics", Ensure: apiv1.EnsurePresent},
						Permissions: &apiv1.SchemaPermissionsSpec{
							Usage: []apiv1.UsageSpec{{Name: "reader"}, {Name: "Reader"}},
						},
					},
				},
			},
		}
		Expect(v.validate(db)).To(BeEmpty())
	})

	It("doesn't complain with distinct FDWs and usage names", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1", Ensure: apiv1.EnsurePresent},
						Usages:             []apiv1.UsageSpec{{Name: "usage1"}, {Name: "usage2"}},
						Options:            []apiv1.OptionSpec{{Name: "option1"}, {Name: "option2"}},
					},
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw2", Ensure: apiv1.EnsurePresent},
						Usages:             []apiv1.UsageSpec{{Name: "usage3"}, {Name: "usage4"}},
						Options:            []apiv1.OptionSpec{{Name: "option3"}, {Name: "option4"}},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(errs).To(BeEmpty())
	})

	It("complains if there are duplicate FDWs", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{
					createFDWSpec("postgres_fdw"),
					createFDWSpec("mysql_fdw"),
					createFDWSpec("postgres_fdw"),
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.fdws[2].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.fdws[2].name": "postgres_fdw"})
	})

	It("complains if there are duplicate usage names within an FDW", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "postgre_fdw", Ensure: apiv1.EnsurePresent},
						Usages:             []apiv1.UsageSpec{{Name: "usage1"}, {Name: "usage2"}, {Name: "usage1"}},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.fdws[0].usages[2].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.fdws[0].usages[2].name": "usage1"})
	})

	It("complains for duplicate FDW and duplicate usage and option names", func() { // consolidated wording
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "duplicate_fdw", Ensure: apiv1.EnsurePresent},
						Usages:             []apiv1.UsageSpec{{Name: "dup_usage"}, {Name: "dup_usage"}},
						Options:            []apiv1.OptionSpec{{Name: "dup_option"}, {Name: "dup_option"}},
					},
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "duplicate_fdw", Ensure: apiv1.EnsurePresent},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf(
			"spec.fdws[0].options[1].name",
			"spec.fdws[0].usages[1].name",
			"spec.fdws[1].name",
		))
		expectDuplicateErrors(errs, map[string]string{
			"spec.fdws[0].options[1].name": "dup_option",
			"spec.fdws[0].usages[1].name":  "dup_usage",
			"spec.fdws[1].name":            "duplicate_fdw",
		})
	})

	It("doesn't complain with distinct foreign servers", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1"},
					},
					{
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw2"},
					},
				},
				Servers: []apiv1.ServerSpec{
					{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server1", Ensure: apiv1.EnsurePresent}, FdwName: "fdw1"},
					{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server2", Ensure: apiv1.EnsurePresent}, FdwName: "fdw2"},
				},
			},
		}
		errs := v.validate(db)
		Expect(errs).To(BeEmpty())
	})

	It("complains for duplicate foreign servers", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1"}}},
				Servers: []apiv1.ServerSpec{
					{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "dup_server", Ensure: apiv1.EnsurePresent}, FdwName: "fdw1"},
					{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "dup_server", Ensure: apiv1.EnsurePresent}, FdwName: "fdw1"},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.servers[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.servers[1].name": "dup_server"})
	})

	It("complains for duplicate options within a single foreign server", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1"}}},
				Servers: []apiv1.ServerSpec{
					{
						FdwName:            "fdw1",
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server1", Ensure: apiv1.EnsurePresent},
						Options:            []apiv1.OptionSpec{{Name: "duplicate_option"}, {Name: "duplicate_option"}},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.servers[0].options[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.servers[0].options[1].name": "duplicate_option"})
	})

	It("complains for duplicate usages within a single foreign server", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1"}}},
				Servers: []apiv1.ServerSpec{
					{
						FdwName:            "fdw1",
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server1", Ensure: apiv1.EnsurePresent},
						Usages:             []apiv1.UsageSpec{{Name: "duplicate_usage"}, {Name: "duplicate_usage"}},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf("spec.servers[0].usages[1].name"))
		expectDuplicateErrors(errs, map[string]string{"spec.servers[0].usages[1].name": "duplicate_usage"})
	})

	It("complains for a combination of duplicate servers, options, and usages", func() {
		db := &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				FDWs: []apiv1.FDWSpec{{DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "fdw1"}}},
				Servers: []apiv1.ServerSpec{
					{
						FdwName:            "fdw1",
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server1", Ensure: apiv1.EnsurePresent},
						Options:            []apiv1.OptionSpec{{Name: "dup_option"}, {Name: "dup_option"}},
						Usages:             []apiv1.UsageSpec{{Name: "dup_usage"}, {Name: "dup_usage"}},
					},
					{
						FdwName:            "fdw1",
						DatabaseObjectSpec: apiv1.DatabaseObjectSpec{Name: "server1", Ensure: apiv1.EnsurePresent},
					},
				},
			},
		}
		errs := v.validate(db)
		Expect(extractErrorFields(errs)).To(ConsistOf(
			"spec.servers[0].options[1].name",
			"spec.servers[0].usages[1].name",
			"spec.servers[1].name",
		))
		expectDuplicateErrors(errs, map[string]string{
			"spec.servers[0].options[1].name": "dup_option",
			"spec.servers[0].usages[1].name":  "dup_usage",
			"spec.servers[1].name":            "server1",
		})
	})

	Context("database permissions", func() {
		withPermissions := func(p *apiv1.DatabasePermissionsSpec) *apiv1.Database {
			return &apiv1.Database{Spec: apiv1.DatabaseSpec{Permissions: p}}
		}

		It("accepts a database without permissions", func() {
			Expect(v.validate(withPermissions(nil))).To(BeEmpty())
		})

		It("accepts the hardening use case", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{
					{Name: "app", Type: apiv1.GrantUsageSpecType},
					{Name: "public", Type: apiv1.RevokeUsageSpecType},
				},
				Create:    []apiv1.UsageSpec{{Name: "app", Type: apiv1.GrantUsageSpecType}},
				Temporary: []apiv1.UsageSpec{{Name: "public", Type: apiv1.RevokeUsageSpecType}},
			})
			Expect(v.validate(db)).To(BeEmpty())
		})

		It("rejects the same entry repeated in a list", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{{Name: "app"}, {Name: "app", Type: apiv1.GrantUsageSpecType}},
			})
			errs := v.validate(db)
			expectDuplicateErrors(errs, map[string]string{"spec.permissions.connect[1].name": "app"})
		})

		It("rejects an entry repeated through all", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{{Name: "app", Type: apiv1.GrantUsageSpecType}},
				All:     []apiv1.UsageSpec{{Name: "app", Type: apiv1.GrantUsageSpecType}},
			})
			errs := v.validate(db)
			expectDuplicateErrors(errs, map[string]string{"spec.permissions.all[0].name": "app"})
		})

		It("rejects a role granted and revoked the same privilege", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{
					{Name: "app", Type: apiv1.GrantUsageSpecType},
					{Name: "app", Type: apiv1.RevokeUsageSpecType},
				},
			})
			errs := v.validate(db)
			Expect(extractErrorFields(errs)).To(ConsistOf("spec.permissions.connect[1].name"))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
		})

		It("rejects a conflict between all and a single privilege", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{{Name: "app", Type: apiv1.RevokeUsageSpecType}},
				All:     []apiv1.UsageSpec{{Name: "app", Type: apiv1.GrantUsageSpecType}},
			})
			errs := v.validate(db)
			Expect(extractErrorFields(errs)).To(ConsistOf("spec.permissions.all[0].name"))
			Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
		})

		It("treats every spelling of public as the PUBLIC pseudo-role", func() {
			db := withPermissions(&apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{
					{Name: "public", Type: apiv1.RevokeUsageSpecType},
					{Name: "PUBLIC", Type: apiv1.GrantUsageSpecType},
					{Name: "Public", Type: apiv1.RevokeUsageSpecType},
				},
			})
			Expect(extractErrorFields(v.validate(db))).To(ConsistOf(
				"spec.permissions.connect[1].name",
				"spec.permissions.connect[2].name",
			))
		})
	})

	Context("database settings", func() {
		withSettings := func(settings ...apiv1.SettingSpec) *apiv1.Database {
			return &apiv1.Database{Spec: apiv1.DatabaseSpec{Settings: settings}}
		}

		It("accepts a database without settings", func() {
			Expect(v.validate(withSettings())).To(BeEmpty())
		})

		It("accepts settings to set and to reset", func() {
			db := withSettings(
				apiv1.SettingSpec{Name: "search_path", Value: "app, public"},
				apiv1.SettingSpec{Name: "pg_stat_statements.track", Value: "all"},
				apiv1.SettingSpec{Name: "TimeZone", Value: "UTC"},
				apiv1.SettingSpec{Name: "application_name", Value: ""},
				apiv1.SettingSpec{Name: "statement_timeout", Ensure: apiv1.EnsureAbsent},
			)
			Expect(v.validate(db)).To(BeEmpty())
		})

		DescribeTable("rejects a name that is not a parameter name",
			func(name string) {
				errs := v.validate(withSettings(apiv1.SettingSpec{Name: name, Value: "1"}))
				Expect(extractErrorFields(errs)).To(ConsistOf("spec.settings[0].name"))
				Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
				Expect(errs[0].BadValue).To(Equal(name))
			},
			Entry("empty", ""),
			Entry("with a space", "work mem"),
			Entry("with a quote", `work_mem"`),
			Entry("with a statement", "work_mem; DROP DATABASE app"),
			Entry("starting with a digit", "1work_mem"),
			Entry("with two dots", "a.b.c"),
			Entry("ending with a dot", "pg_stat_statements."),
		)

		DescribeTable("rejects a parameter managed by the operator, whatever its case",
			func(name string, ensure apiv1.EnsureOption) {
				errs := v.validate(withSettings(apiv1.SettingSpec{Name: name, Value: "1", Ensure: ensure}))
				Expect(extractErrorFields(errs)).To(ConsistOf("spec.settings[0].name"))
				Expect(errs[0].Type).To(Equal(field.ErrorTypeInvalid))
				Expect(errs[0].BadValue).To(Equal(name))
			},
			Entry("a fixed one", "temp_tablespaces", apiv1.EnsurePresent),
			Entry("a blocked one", "allow_system_table_mods", apiv1.EnsurePresent),
			Entry("in upper case", "ARCHIVE_COMMAND", apiv1.EnsurePresent),
			Entry("in mixed case", "Temp_Tablespaces", apiv1.EnsurePresent),
			Entry("namespaced", "pg_failover_slots.primary_dsn", apiv1.EnsurePresent),
			Entry("to reset", "temp_tablespaces", apiv1.EnsureAbsent),
		)

		It("rejects a parameter listed twice, whatever its case", func() {
			db := withSettings(
				apiv1.SettingSpec{Name: "timezone", Value: "UTC"},
				apiv1.SettingSpec{Name: "work_mem", Value: "4MB"},
				apiv1.SettingSpec{Name: "TimeZone", Ensure: apiv1.EnsureAbsent},
			)
			errs := v.validate(db)
			expectDuplicateErrors(errs, map[string]string{"spec.settings[2].name": "TimeZone"})
		})

		It("reports every invalid entry", func() {
			db := withSettings(
				apiv1.SettingSpec{Name: "work mem", Value: "4MB"},
				apiv1.SettingSpec{Name: "port", Value: "1"},
				apiv1.SettingSpec{Name: "work_mem", Value: "4MB"},
			)
			Expect(extractErrorFields(v.validate(db))).To(ConsistOf(
				"spec.settings[0].name",
				"spec.settings[1].name",
			))
		})
	})
})
