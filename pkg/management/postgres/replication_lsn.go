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
	"context"
	"database/sql"
	"fmt"

	"github.com/lib/pq"
)

// GetCurrentWALInsertLSN returns the current WAL insert position of the
// primary instance.
//
// The insert position is never lower than a commit record already inserted in
// the WAL, flushed or not. The standby check caps it to the flush position,
// which covers only the flushed ones: see CountStandbysFlushedAtLeast before
// changing either side.
func (instance *Instance) GetCurrentWALInsertLSN(ctx context.Context) (string, error) {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return "", err
	}

	return getCurrentWALInsertLSN(ctx, db)
}

// CountStandbysFlushedAtLeast returns how many of the given standbys are
// streaming from this primary and have durably flushed the WAL up to the
// passed LSN (included), or up to the primary's own flush position if that is
// lower.
//
// The cap matters when the last WAL record ends exactly on a page boundary:
// the insert position is then after the header of the next page, and a
// standby reaches it only when more WAL is written, which may never happen on
// an idle cluster.
//
// The cap is safe. A backend checks if it must wait for the standbys only
// after it flushed its commit record. The ones that skipped the wait did so
// before the LSN was read, so their records are below the flush position of
// the primary. The others wait for the standbys.
func (instance *Instance) CountStandbysFlushedAtLeast(
	ctx context.Context,
	standbyNames []string,
	lsn string,
) (int, error) {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return 0, err
	}

	return countStandbysFlushedAtLeast(ctx, db, standbyNames, lsn)
}

func getCurrentWALInsertLSN(ctx context.Context, db *sql.DB) (string, error) {
	var lsn string
	if err := db.QueryRowContext(
		ctx,
		"SELECT pg_catalog.pg_current_wal_insert_lsn()::text",
	).Scan(&lsn); err != nil {
		return "", fmt.Errorf("while reading the current WAL insert LSN: %w", err)
	}

	return lsn, nil
}

func countStandbysFlushedAtLeast(
	ctx context.Context,
	db *sql.DB,
	standbyNames []string,
	lsn string,
) (int, error) {
	if len(standbyNames) == 0 {
		return 0, nil
	}

	// The standbys are matched by application name only. PostgreSQL does not
	// look at the role a synchronous standby connects with, and a listed
	// standby that is not an instance of this cluster can use any role.
	// The names are compared ignoring their case: PostgreSQL waits for a
	// standby whose application name differs from the listed one only by
	// case. The C collation keeps the comparison independent of the locale
	// of the database, where lower() can map a letter to a different one.
	// Only streaming standbys count (and stopping ones, at shutdown):
	// PostgreSQL does not use the others for synchronous replication.
	var count int
	if err := db.QueryRowContext(
		ctx,
		`SELECT count(DISTINCT lower(application_name COLLATE "C"))
		FROM pg_catalog.pg_stat_replication
		WHERE lower(application_name COLLATE "C") IN (SELECT lower(name COLLATE "C") FROM unnest($1::text[]) AS name)
		  AND state = 'streaming'
		  AND flush_lsn >= LEAST($2::pg_catalog.pg_lsn, pg_catalog.pg_current_wal_flush_lsn())`,
		pq.Array(standbyNames),
		lsn,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("while counting the standbys that flushed LSN %s: %w", lsn, err)
	}

	return count, nil
}

// RequestCheckpoint requests a checkpoint and waits for it to complete.
//
// A requested checkpoint is fast: it completes much sooner than a paced one.
// If the context expires the checkpoint is not interrupted, it keeps running
// on the server.
func (instance *Instance) RequestCheckpoint(ctx context.Context) error {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return err
	}

	return requestCheckpoint(ctx, db)
}

// HasCheckpointCompletedWithRedoAtOrAfter returns true if the last completed
// checkpoint has its redo location at or after the passed LSN, that is a
// position of the WAL insert pointer read before requesting a checkpoint.
// The redo location is where a checkpoint starts: the checkpoint that was
// already running when the request was made started before it, and it doesn't
// count. Before PostgreSQL 17 it can count, when no WAL was written since it
// started: see the limits listed by the caller of this function.
func (instance *Instance) HasCheckpointCompletedWithRedoAtOrAfter(
	ctx context.Context,
	lsn string,
) (bool, error) {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return false, err
	}

	return hasCheckpointCompletedWithRedoAtOrAfter(ctx, db, lsn)
}

func hasCheckpointCompletedWithRedoAtOrAfter(ctx context.Context, db *sql.DB, lsn string) (bool, error) {
	var result bool
	if err := db.QueryRowContext(
		ctx,
		"SELECT redo_lsn >= $1::pg_catalog.pg_lsn FROM pg_catalog.pg_control_checkpoint()",
		lsn,
	).Scan(&result); err != nil {
		return false, fmt.Errorf("while checking the last checkpoint against LSN %s: %w", lsn, err)
	}

	return result, nil
}

func requestCheckpoint(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "CHECKPOINT"); err != nil {
		return fmt.Errorf("while requesting a checkpoint: %w", err)
	}

	return nil
}
