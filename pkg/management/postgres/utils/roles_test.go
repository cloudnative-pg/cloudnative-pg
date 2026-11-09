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

package utils

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/DATA-DOG/go-sqlmock"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Credentials management functions", func() {
	var (
		db   *sql.DB
		mock sqlmock.Sqlmock
	)

	BeforeEach(func() {
		var err error
		db, mock, err = sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	It("will not disable the password if the PostgreSQL user has no password", func() {
		rowsHasPassword := sqlmock.NewRows([]string{""}).
			AddRow(false)
		mock.ExpectQuery(`SELECT rolpassword IS NOT NULL
		FROM pg_catalog.pg_authid
		WHERE rolname='postgres'`).WillReturnRows(rowsHasPassword)

		Expect(DisableSuperuserPassword(db)).To(Succeed())
	})

	It("will not disable the password if the PostgreSQL user doesn't exist", func() {
		rowsHasPassword := sqlmock.NewRows([]string{""})
		mock.ExpectQuery(`SELECT rolpassword IS NOT NULL
		FROM pg_catalog.pg_authid
		WHERE rolname='postgres'`).WillReturnRows(rowsHasPassword)

		Expect(DisableSuperuserPassword(db)).To(Succeed())
	})

	It("can disable the password for the PostgreSQL user", func() {
		rowsHasPassword := sqlmock.NewRows([]string{""}).
			AddRow(true)
		mock.ExpectQuery(`SELECT rolpassword IS NOT NULL
		FROM pg_catalog.pg_authid
		WHERE rolname='postgres'`).WillReturnRows(rowsHasPassword)
		mock.ExpectBegin()
		mock.ExpectExec("ALTER ROLE postgres WITH PASSWORD NULL").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		Expect(DisableSuperuserPassword(db)).To(Succeed())
	})

	It("forwards an already encrypted password unchanged", func(ctx context.Context) {
		const scramHash = "SCRAM-SHA-256$4096:Y2F2YWxjYW50aQ==$" +
			"eCIyo2QEZvwlcMThm1zwQDPnw0jOHlCapCE+QFpHsGs=:" +
			"YKhSEcd4QiX3SBzmtTOHHA/9yaTBGJWAMMw7+92OyHM="

		expectSuppressedLogging(mock)
		mock.ExpectExec(fmt.Sprintf("ALTER ROLE \"testuser\" WITH PASSWORD '%s'", scramHash)).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()
		mock.ExpectExec("RESET log_transaction_sample_rate").WillReturnResult(sqlmock.NewResult(0, 0))
		Expect(SetUserPassword(ctx, "testuser", scramHash, false, db)).To(Succeed())
	})

	It("will rollback setting of the password if there is an error", func(ctx context.Context) {
		const scramHash = "SCRAM-SHA-256$4096:Y2F2YWxjYW50aQ==$" +
			"eCIyo2QEZvwlcMThm1zwQDPnw0jOHlCapCE+QFpHsGs=:" +
			"YKhSEcd4QiX3SBzmtTOHHA/9yaTBGJWAMMw7+92OyHM="

		expectSuppressedLogging(mock)
		dbError := errors.New("kaboom")
		mock.ExpectExec(fmt.Sprintf("ALTER ROLE \"testuser\" WITH PASSWORD '%s'", scramHash)).
			WillReturnError(dbError)
		mock.ExpectRollback()
		mock.ExpectExec("RESET log_transaction_sample_rate").WillReturnResult(sqlmock.NewResult(0, 0))
		err := SetUserPassword(ctx, "testuser", scramHash, false, db)
		Expect(err).To(HaveOccurred())
		Expect(err).To(MatchError(dbError))
	})

	It("SCRAM-encodes a plaintext password before sending it", func(ctx context.Context) {
		// The shared helper expects literal statements, the password one is a regexp
		literalOrRegexp := sqlmock.QueryMatcherFunc(func(expectedSQL, actualSQL string) error {
			if err := sqlmock.QueryMatcherEqual.Match(expectedSQL, actualSQL); err == nil {
				return nil
			}
			return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
		})
		regexDB, regexMock, err := sqlmock.New(sqlmock.QueryMatcherOption(literalOrRegexp))
		Expect(err).ToNot(HaveOccurred())

		expectSuppressedLogging(regexMock)
		regexMock.ExpectExec(`ALTER ROLE "testuser" WITH PASSWORD 'SCRAM-SHA-256\$.+'`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		regexMock.ExpectCommit()
		regexMock.ExpectExec("RESET log_transaction_sample_rate").WillReturnResult(sqlmock.NewResult(0, 0))
		regexMock.ExpectClose()

		Expect(SetUserPassword(ctx, "testuser", "hunter2", false, regexDB)).To(Succeed())
		Expect(regexDB.Close()).To(Succeed())
		Expect(regexMock.ExpectationsWereMet()).To(Succeed())
	})

	It("forwards the password literal unchanged when passthrough is enabled", func(ctx context.Context) {
		const cleartext = "hunter2"

		expectSuppressedLogging(mock)
		mock.ExpectExec(fmt.Sprintf("ALTER ROLE \"testuser\" WITH PASSWORD '%s'", cleartext)).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()
		mock.ExpectExec("RESET log_transaction_sample_rate").WillReturnResult(sqlmock.NewResult(0, 0))
		Expect(SetUserPassword(ctx, "testuser", cleartext, true, db)).To(Succeed())
	})
})

// expectSuppressedLogging expects the statements that ExecWithSuppressedLogging
// runs before the statement it protects
func expectSuppressedLogging(mock sqlmock.Sqlmock) {
	mock.ExpectExec("SET log_transaction_sample_rate = 0").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	for _, setting := range []string{
		"SET LOCAL log_statement = 'none'",
		"SET LOCAL log_min_error_statement = 'PANIC'",
		"SET LOCAL log_min_duration_statement = -1",
		"SET LOCAL log_min_duration_sample = -1",
		"SET LOCAL debug_print_parse = off",
		"SET LOCAL debug_print_rewritten = off",
		"SELECT pg_catalog.set_config('debug_print_raw_parse', 'off', true) " +
			"FROM pg_catalog.pg_settings WHERE name = 'debug_print_raw_parse'",
	} {
		mock.ExpectExec(setting).WillReturnResult(sqlmock.NewResult(0, 0))
	}
}
