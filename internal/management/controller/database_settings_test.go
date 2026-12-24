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
	"fmt"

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

// The SQL is copied here on purpose, so that changing the statement of
// database_settings.go by mistake makes the tests fail.
const expectedSetConfig = "SELECT pg_catalog.set_config($1, $2, true)"

var _ = Describe("Database settings", func() {
	present := func(name, value string) apiv1.SettingSpec {
		return apiv1.SettingSpec{Name: name, Value: value, Ensure: apiv1.EnsurePresent}
	}
	absent := func(name string) apiv1.SettingSpec {
		return apiv1.SettingSpec{Name: name, Ensure: apiv1.EnsureAbsent}
	}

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

	// expectParsedValue expects the parameter to be set in a transaction, with
	// PostgreSQL answering with the form in which it keeps the value
	expectParsedValue := func(name, value, parsed string) {
		dbMock.ExpectBegin()
		dbMock.ExpectQuery(expectedSetConfig).WithArgs(name, value).
			WillReturnRows(sqlmock.NewRows([]string{"set_config"}).AddRow(parsed))
	}

	// expectStored expects the parsed value to be stored in the database
	expectStored := func(parameter string) {
		dbMock.ExpectExec(fmt.Sprintf(`ALTER DATABASE "my-db" SET %s FROM CURRENT`, parameter)).
			WillReturnResult(sqlmock.NewResult(0, 0))
		dbMock.ExpectCommit()
	}

	It("does not touch the database without settings", func(ctx SpecContext) {
		// without a connection, any statement would panic
		db = nil
		Expect(reconcile(ctx)).To(BeEmpty())
	})

	It("stores the value in the form PostgreSQL parses it", func(ctx SpecContext) {
		expectSettings()
		expectParsedValue("search_path", "app, public", "app, public")
		expectStored(`"search_path"`)

		Expect(reconcile(ctx, present("search_path", "app, public"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "search_path", Applied: true},
		}))
	})

	It("stores a value that differs from the current one", func(ctx SpecContext) {
		expectSettings("statement_timeout=10s")
		expectParsedValue("statement_timeout", "30s", "30s")
		expectStored(`"statement_timeout"`)

		Expect(reconcile(ctx, present("statement_timeout", "30s"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "statement_timeout", Applied: true},
		}))
	})

	It("does nothing when the parsed value is the current one", func(ctx SpecContext) {
		// the value is written in another unit than the stored one
		expectSettings("work_mem=64MB")
		expectParsedValue("work_mem", "65536kB", "64MB")
		dbMock.ExpectRollback()

		Expect(reconcile(ctx, present("work_mem", "65536kB"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "work_mem", Applied: true},
		}))
	})

	It("finds a parameter whatever the case of its name, using the stored one", func(ctx SpecContext) {
		expectSettings("my_ext.Track=1")
		expectParsedValue("my_ext.Track", "2", "2")
		expectStored(`"my_ext"."Track"`)

		Expect(reconcile(ctx, present("MY_EXT.TRACK", "2"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "MY_EXT.TRACK", Applied: true},
		}))
	})

	It("stores an empty list that was stored as a list of one empty element", func(ctx SpecContext) {
		expectSettings(`session_preload_libraries=""`)
		expectParsedValue("session_preload_libraries", "", "")
		expectStored(`"session_preload_libraries"`)

		Expect(reconcile(ctx, present("session_preload_libraries", ""))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "session_preload_libraries", Applied: true},
		}))
	})

	It("reads a value that contains the equals sign", func(ctx SpecContext) {
		expectSettings("application_name=a=b")
		expectParsedValue("application_name", "a=b", "a=b")
		dbMock.ExpectRollback()

		Expect(reconcile(ctx, present("application_name", "a=b"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "application_name", Applied: true},
		}))
	})

	It("quotes the database and the parameter", func(ctx SpecContext) {
		db, dbMock, _ = sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		dbMock.ExpectQuery(expectedSettingsQuery).WithArgs(`my"db`).
			WillReturnRows(sqlmock.NewRows([]string{"unnest"}))
		dbMock.ExpectBegin()
		dbMock.ExpectQuery(expectedSetConfig).WithArgs(`pg_stat_statements.track`, "it's").
			WillReturnRows(sqlmock.NewRows([]string{"set_config"}).AddRow("it's"))
		dbMock.ExpectExec(`ALTER DATABASE "my""db" SET "pg_stat_statements"."track" FROM CURRENT`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		dbMock.ExpectCommit()

		statuses := reconcileDatabaseSettings(ctx, db, &apiv1.Database{
			Spec: apiv1.DatabaseSpec{
				Name:     `my"db`,
				Settings: []apiv1.SettingSpec{present("pg_stat_statements.track", "it's")},
			},
		})
		Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "pg_stat_statements.track", Applied: true},
		}))
	})

	It("quotes a name that is not a parameter name, as the webhook could have been bypassed", func(ctx SpecContext) {
		expectSettings()
		expectParsedValue(`work_mem" FROM CURRENT; DROP DATABASE "x`, "4MB", "4MB")
		expectStored(`"work_mem"" FROM CURRENT; DROP DATABASE ""x"`)

		Expect(reconcile(ctx, present(`work_mem" FROM CURRENT; DROP DATABASE "x`, "4MB"))).To(HaveLen(1))
	})

	It("resets a parameter that is set", func(ctx SpecContext) {
		expectSettings("statement_timeout=30s")
		dbMock.ExpectExec(`ALTER DATABASE "my-db" RESET "statement_timeout"`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		Expect(reconcile(ctx, absent("statement_timeout"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "statement_timeout", Applied: true},
		}))
	})

	It("does not reset a parameter that is not set", func(ctx SpecContext) {
		expectSettings("work_mem=4MB")

		Expect(reconcile(ctx, absent("statement_timeout"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "statement_timeout", Applied: true},
		}))
	})

	It("leaves untouched the parameters that are not listed", func(ctx SpecContext) {
		expectSettings("work_mem=4MB", "statement_timeout=30s")
		expectParsedValue("statement_timeout", "30s", "30s")
		dbMock.ExpectRollback()

		Expect(reconcile(ctx, present("statement_timeout", "30s"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "statement_timeout", Applied: true},
		}))
	})

	It("reports the value rejected by PostgreSQL against its entry only", func(ctx SpecContext) {
		expectSettings()
		dbMock.ExpectBegin()
		dbMock.ExpectQuery(expectedSetConfig).WithArgs("max_connections", "10").
			WillReturnError(errors.New("boom"))
		dbMock.ExpectRollback()
		expectParsedValue("statement_timeout", "30s", "30s")
		expectStored(`"statement_timeout"`)

		statuses := reconcile(ctx,
			present("max_connections", "10"),
			present("statement_timeout", "30s"),
		)
		Expect(statuses).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "max_connections", Applied: false, Message: "boom"},
			{Name: "statement_timeout", Applied: true},
		}))
	})

	It("does not commit a value that can't be stored", func(ctx SpecContext) {
		expectSettings()
		expectParsedValue("work_mem", "4MB", "4MB")
		dbMock.ExpectExec(`ALTER DATABASE "my-db" SET "work_mem" FROM CURRENT`).
			WillReturnError(errors.New("denied"))
		dbMock.ExpectRollback()

		Expect(reconcile(ctx, present("work_mem", "4MB"))).To(Equal([]apiv1.DatabaseObjectStatus{
			{Name: "work_mem", Applied: false, Message: "denied"},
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
