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

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/jackc/pgx/v5"
	"github.com/lib/pq"
)

// DisableSuperuserPassword disables the password for the `postgres` user
func DisableSuperuserPassword(db *sql.DB) error {
	var hasPassword bool
	passwordCheck := `SELECT rolpassword IS NOT NULL
		FROM pg_catalog.pg_authid
		WHERE rolname='postgres'`
	err := db.QueryRow(passwordCheck).Scan(&hasPassword)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !hasPassword {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// we don't want to be stuck here if synchronous replicas are still not alive
	// and kicking
	_, err = tx.Exec("ALTER ROLE postgres WITH PASSWORD NULL")
	if err != nil {
		return fmt.Errorf("while running ALTER ROLE %v WITH PASSWORD: %w", "postgres", err)
	}

	return tx.Commit()
}

// ExecWithSuppressedLogging executes a SQL statement within a transaction that
// suppresses PostgreSQL statement, error statement, duration, sampled statement
// and parse tree logging, preventing passwords from appearing in server logs.
func ExecWithSuppressedLogging(ctx context.Context, db *sql.DB, statement string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// database/sql can reuse the connection, and settings made with SET
		// survive until it closes, so undo the SET below
		if _, resetErr := conn.ExecContext(ctx, "RESET log_transaction_sample_rate"); resetErr != nil {
			log.FromContext(ctx).Error(resetErr, "while resetting log_transaction_sample_rate")
		}
		_ = conn.Close()
	}()

	// Transaction sampling is decided when the transaction starts, so a
	// SET LOCAL inside it would come too late
	if _, err = conn.ExecContext(ctx, "SET log_transaction_sample_rate = 0"); err != nil {
		return err
	}

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, setting := range []string{
		"SET LOCAL log_statement = 'none'",
		"SET LOCAL log_min_error_statement = 'PANIC'",
		"SET LOCAL log_min_duration_statement = -1",
		"SET LOCAL log_min_duration_sample = -1",
		"SET LOCAL debug_print_parse = off",
		"SET LOCAL debug_print_rewritten = off",
		// debug_print_raw_parse exists only from PostgreSQL 19, and SET LOCAL
		// on an unknown setting fails. set_config runs only if the setting exists
		"SELECT pg_catalog.set_config('debug_print_raw_parse', 'off', true) " +
			"FROM pg_catalog.pg_settings WHERE name = 'debug_print_raw_parse'",
	} {
		if _, err = tx.ExecContext(ctx, setting); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, statement); err != nil {
		return err
	}
	return tx.Commit()
}

// SetUserPassword changes the password of a user in the PostgreSQL database.
// Cleartext passwords are SCRAM-SHA-256 encoded before being sent so the
// literal in the ALTER ROLE statement is never cleartext, unless
// passthrough is true, in which case the value is forwarded verbatim and
// PostgreSQL encodes it according to its own password_encryption setting.
func SetUserPassword(
	ctx context.Context,
	username string,
	password string,
	passthrough bool,
	db *sql.DB,
) error {
	literal := password
	if !passthrough {
		encoded, err := EnsureEncryptedPassword(password)
		if err != nil {
			return err
		}
		literal = encoded
	}
	return ExecWithSuppressedLogging(ctx, db, fmt.Sprintf("ALTER ROLE %v WITH PASSWORD %v",
		pgx.Identifier{username}.Sanitize(),
		pq.QuoteLiteral(literal)))
}
