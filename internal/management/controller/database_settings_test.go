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

package controller

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/DATA-DOG/go-sqlmock"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The SQL is copied here on purpose, so that changing the query of
// database_settings.go by mistake makes the tests fail.
const expectedSettingsQuery = `SELECT pg_catalog.unnest(s.setconfig)
		FROM pg_catalog.pg_db_role_setting s
		JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
		WHERE d.datname = $1 AND s.setrole = 0`

var _ = Describe("Database settings", func() {
	present := func(name, value string) apiv1.SettingSpec {
		return apiv1.SettingSpec{Name: name, Value: value, Ensure: apiv1.EnsurePresent}
	}
	absent := func(name string) apiv1.SettingSpec {
		return apiv1.SettingSpec{Name: name, Ensure: apiv1.EnsureAbsent}
	}

	// stored builds the settings of a database from the entries that
	// PostgreSQL keeps in its catalog, as `name`, `value` pairs
	stored := func(entries ...string) map[string]databaseSetting {
		result := make(map[string]databaseSetting)
		for i := 0; i < len(entries); i += 2 {
			result[strings.ToLower(entries[i])] = databaseSetting{name: entries[i], value: entries[i+1]}
		}
		return result
	}

	DescribeTable("splitSettingList",
		func(value string, identifiers bool, expected []string) {
			Expect(splitSettingList(value, identifiers)).To(Equal(expected))
		},
		Entry("an empty value", "", true, nil),
		Entry("only separators and spaces", " , ,, ", true, nil),
		Entry("a single element", "public", true, []string{"public"}),
		Entry("spaces around the elements", "  app ,\tpublic\n", true, []string{"app", "public"}),
		Entry("no space after the comma", `"$user",public`, true, []string{"$user", "public"}),
		Entry("a trailing comma", "app, public,", true, []string{"app", "public"}),
		Entry("unquoted identifiers are folded to lower case", "App, PUBLIC", true, []string{"app", "public"}),
		Entry("only the ASCII letters are folded", "ÄRGER", true, []string{"Ärger"}),
		Entry("quoted identifiers are kept as they are", `"App", "my schema"`, true, []string{"App", "my schema"}),
		Entry("a comma inside the quotes", `"a,b", c`, true, []string{"a,b", "c"}),
		Entry("a doubled quote inside the quotes", `"q""uote"`, true, []string{`q"uote`}),
		Entry("an empty quoted element", `""`, true, nil),
		Entry("a quote that is never closed", `"app, public`, true, []string{"app, public"}),
		Entry("file names are not folded", `Auto_Explain, "$libdir/Foo"`, false, []string{"Auto_Explain", "$libdir/Foo"}),
	)

	Describe("planDatabaseSetting", func() {
		It("sets a parameter that is not set", func() {
			Expect(planDatabaseSetting("my-db", present("statement_timeout", "30s"), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "statement_timeout" TO '30s'`))
		})

		It("sets a parameter whose value differs", func() {
			Expect(planDatabaseSetting("my-db", present("statement_timeout", "30s"),
				stored("statement_timeout", "10s"))).
				To(Equal(`ALTER DATABASE "my-db" SET "statement_timeout" TO '30s'`))
		})

		It("does nothing when the value is the same", func() {
			Expect(planDatabaseSetting("my-db", present("statement_timeout", "30s"),
				stored("statement_timeout", "30s"))).To(BeEmpty())
		})

		It("defaults to present", func() {
			Expect(planDatabaseSetting("my-db", apiv1.SettingSpec{Name: "work_mem", Value: "4MB"}, nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "work_mem" TO '4MB'`))
		})

		It("finds a parameter whatever the case of its name", func() {
			Expect(planDatabaseSetting("my-db", present("timezone", "UTC"),
				stored("TimeZone", "UTC"))).To(BeEmpty())
			Expect(planDatabaseSetting("my-db", present("TIMEZONE", "UTC"),
				stored("TimeZone", "UTC"))).To(BeEmpty())
		})

		It("compares the value of a plain parameter as it is", func() {
			Expect(planDatabaseSetting("my-db", present("datestyle", "ISO,MDY"),
				stored("DateStyle", "ISO, MDY"))).
				To(Equal(`ALTER DATABASE "my-db" SET "DateStyle" TO 'ISO,MDY'`))
		})

		It("resets a parameter that is set", func() {
			Expect(planDatabaseSetting("my-db", absent("statement_timeout"),
				stored("statement_timeout", "30s"))).
				To(Equal(`ALTER DATABASE "my-db" RESET "statement_timeout"`))
		})

		It("does not reset a parameter that is not set", func() {
			Expect(planDatabaseSetting("my-db", absent("statement_timeout"),
				stored("work_mem", "4MB"))).To(BeEmpty())
		})

		It("ignores the value of a parameter to reset", func() {
			setting := absent("statement_timeout")
			setting.Value = "30s"
			Expect(planDatabaseSetting("my-db", setting, stored("statement_timeout", "30s"))).
				To(Equal(`ALTER DATABASE "my-db" RESET "statement_timeout"`))
		})

		It("uses the name PostgreSQL stored when the parameter is set", func() {
			current := stored("my_ext.Track", "1")
			Expect(planDatabaseSetting("my-db", present("MY_EXT.TRACK", "2"), current)).
				To(Equal(`ALTER DATABASE "my-db" SET "my_ext"."Track" TO '2'`))
			Expect(planDatabaseSetting("my-db", absent("MY_EXT.TRACK"), current)).
				To(Equal(`ALTER DATABASE "my-db" RESET "my_ext"."Track"`))
		})

		It("passes every element of a list on its own", func() {
			Expect(planDatabaseSetting("my-db", present("search_path", `"$user", App, "App"`), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "search_path" TO '$user', 'app', 'App'`))
			Expect(planDatabaseSetting("my-db",
				present("session_preload_libraries", "auto_explain, $libdir/Foo"), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "session_preload_libraries" TO 'auto_explain', '$libdir/Foo'`))
		})

		It("recognizes a list parameter whatever the case of its name", func() {
			Expect(planDatabaseSetting("my-db", present("Search_Path", "app, public"), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "Search_Path" TO 'app', 'public'`))
		})

		It("compares a list with the format PostgreSQL stores it in", func() {
			setting := present("search_path", `"$user",App,"App",user,"my schema"`)
			Expect(planDatabaseSetting("my-db", setting,
				stored("search_path", `"$user", app, "App", "user", "my schema"`))).To(BeEmpty())
		})

		It("fixes a list that was stored as a single element", func() {
			Expect(planDatabaseSetting("my-db", present("search_path", "app, public"),
				stored("search_path", `"app, public"`))).
				To(Equal(`ALTER DATABASE "my-db" SET "search_path" TO 'app', 'public'`))
		})

		It("notices a list whose order changed", func() {
			Expect(planDatabaseSetting("my-db", present("search_path", "public, app"),
				stored("search_path", "app, public"))).
				To(Equal(`ALTER DATABASE "my-db" SET "search_path" TO 'public', 'app'`))
		})

		It("sets an empty list, and recognizes it once stored", func() {
			Expect(planDatabaseSetting("my-db", present("search_path", ""), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "search_path" TO ''`))
			Expect(planDatabaseSetting("my-db", present("search_path", ""),
				stored("search_path", `""`))).To(BeEmpty())
		})

		It("sets an empty value, and recognizes it once stored", func() {
			Expect(planDatabaseSetting("my-db", present("application_name", ""), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "application_name" TO ''`))
			Expect(planDatabaseSetting("my-db", present("application_name", ""),
				stored("application_name", ""))).To(BeEmpty())
		})

		It("quotes the database, the parameter and the value", func() {
			Expect(planDatabaseSetting(`my"db`, present("pg_stat_statements.track", "it's"), nil)).
				To(Equal(`ALTER DATABASE "my""db" SET "pg_stat_statements"."track" TO 'it''s'`))
			Expect(planDatabaseSetting("my-db", present("search_path", `"it's"`), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "search_path" TO 'it''s'`))
		})

		It("quotes a name that is not a parameter name, as the webhook could have been bypassed", func() {
			Expect(planDatabaseSetting("my-db", present(`work_mem" TO '1'; DROP DATABASE "x`, "4MB"), nil)).
				To(Equal(`ALTER DATABASE "my-db" SET "work_mem"" TO '1'; DROP DATABASE ""x" TO '4MB'`))
		})
	})

	Describe("reconcileDatabaseSettings", func() {
		var (
			dbMock sqlmock.Sqlmock
			db     *sql.DB
		)

		reconcile := func(ctx SpecContext, settings ...apiv1.SettingSpec) []apiv1.DatabaseObjectStatus {
			return reconcileDatabaseSettings(ctx, db, &apiv1.Database{
				Spec: apiv1.DatabaseSpec{Name: "my-db", Settings: settings},
			})
		}

		BeforeEach(func() {
			var err error
			db, dbMock, err = sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			Expect(err).ToNot(HaveOccurred())
		})

		AfterEach(func() {
			Expect(dbMock.ExpectationsWereMet()).To(Succeed())
		})

		expectSettings := func(entries ...string) {
			rows := sqlmock.NewRows([]string{"unnest"})
			for _, entry := range entries {
				rows.AddRow(entry)
			}
			dbMock.ExpectQuery(expectedSettingsQuery).WithArgs("my-db").WillReturnRows(rows)
		}

		It("does not touch the database without settings", func(ctx SpecContext) {
			// without a connection, any statement would panic
			db = nil
			Expect(reconcile(ctx)).To(BeEmpty())
		})

		It("applies the changes and reports every entry", func(ctx SpecContext) {
			expectSettings("statement_timeout=10s", "work_mem=4MB", "TimeZone=UTC")
			dbMock.ExpectExec(`ALTER DATABASE "my-db" SET "search_path" TO 'app', 'public'`).
				WillReturnResult(sqlmock.NewResult(0, 0))
			dbMock.ExpectExec(`ALTER DATABASE "my-db" SET "statement_timeout" TO '30s'`).
				WillReturnResult(sqlmock.NewResult(0, 0))
			dbMock.ExpectExec(`ALTER DATABASE "my-db" RESET "work_mem"`).
				WillReturnResult(sqlmock.NewResult(0, 0))

			statuses := reconcile(ctx,
				present("search_path", "app, public"),
				present("statement_timeout", "30s"),
				absent("work_mem"),
				present("timezone", "UTC"),
			)
			Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "search_path", Applied: true},
				{Name: "statement_timeout", Applied: true},
				{Name: "work_mem", Applied: true},
				{Name: "timezone", Applied: true},
			}))
		})

		It("leaves untouched the parameters that are not listed", func(ctx SpecContext) {
			expectSettings("work_mem=4MB", "statement_timeout=30s")

			statuses := reconcile(ctx, present("statement_timeout", "30s"))
			Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "statement_timeout", Applied: true},
			}))
		})

		It("reads a value that contains the equals sign", func(ctx SpecContext) {
			expectSettings("application_name=a=b")

			statuses := reconcile(ctx, present("application_name", "a=b"))
			Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "application_name", Applied: true},
			}))
		})

		It("reports a failing statement against its entry only", func(ctx SpecContext) {
			expectSettings()
			dbMock.ExpectExec(`ALTER DATABASE "my-db" SET "max_connections" TO '10'`).
				WillReturnError(errors.New("boom"))
			dbMock.ExpectExec(`ALTER DATABASE "my-db" SET "statement_timeout" TO '30s'`).
				WillReturnResult(sqlmock.NewResult(0, 0))

			statuses := reconcile(ctx,
				present("max_connections", "10"),
				present("statement_timeout", "30s"),
			)
			Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "max_connections", Applied: false, Message: "boom"},
				{Name: "statement_timeout", Applied: true},
			}))
		})

		It("reports the failure to read the settings against every entry", func(ctx SpecContext) {
			dbMock.ExpectQuery(expectedSettingsQuery).WithArgs("my-db").
				WillReturnError(errors.New("no connection"))

			statuses := reconcile(ctx, present("statement_timeout", "30s"), absent("work_mem"))
			Expect(statuses).To(HaveLen(2))
			for _, status := range statuses {
				Expect(status.Applied).To(BeFalse())
				Expect(status.Message).To(ContainSubstring("no connection"))
			}
		})
	})
})
