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
	"errors"

	"github.com/DATA-DOG/go-sqlmock"

	pgpostgres "github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("replication LSN helpers", func() {
	var (
		db   *sql.DB
		mock sqlmock.Sqlmock
	)

	BeforeEach(func() {
		var err error
		db, mock, err = sqlmock.New()
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		Expect(mock.ExpectationsWereMet()).To(Succeed())
	})

	Describe("getCurrentWALInsertLSN", func() {
		It("returns the insert LSN", func(ctx context.Context) {
			mock.ExpectQuery("pg_current_wal_insert_lsn").
				WillReturnRows(sqlmock.NewRows([]string{"lsn"}).AddRow("0/5000060"))

			lsn, err := getCurrentWALInsertLSN(ctx, db)
			Expect(err).ToNot(HaveOccurred())
			Expect(lsn).To(Equal("0/5000060"))
		})

		It("wraps the query errors", func(ctx context.Context) {
			mock.ExpectQuery("pg_current_wal_insert_lsn").WillReturnError(errors.New("boom"))

			_, err := getCurrentWALInsertLSN(ctx, db)
			Expect(err).To(MatchError(ContainSubstring("boom")))
		})
	})

	Describe("querySynchronousReplicationMetadata", func() {
		const query = "SELECT metadata($1)"

		It("decodes the metadata of the setting", func(ctx context.Context) {
			mock.ExpectQuery("SELECT metadata").
				WithArgs("cnpg.synchronous_standby_names_metadata").
				WillReturnRows(sqlmock.NewRows([]string{"metadata"}).
					AddRow(`{"method":"FIRST","number":1,"standbyNames":["cluster-2","cluster-3","cluster-1"]}`))

			metadata, err := querySynchronousReplicationMetadata(ctx, db, query)
			Expect(err).ToNot(HaveOccurred())
			Expect(metadata).To(Equal(&pgpostgres.SynchronousStandbyNamesConfig{
				Method:       "FIRST",
				NumSync:      1,
				StandbyNames: []string{"cluster-2", "cluster-3", "cluster-1"},
			}))
		})

		It("returns nil when the setting is empty", func(ctx context.Context) {
			mock.ExpectQuery("SELECT metadata").
				WillReturnRows(sqlmock.NewRows([]string{"metadata"}).AddRow(""))

			metadata, err := querySynchronousReplicationMetadata(ctx, db, query)
			Expect(err).ToNot(HaveOccurred())
			Expect(metadata).To(BeNil())
		})

		It("fails when the metadata can't be decoded", func(ctx context.Context) {
			mock.ExpectQuery("SELECT metadata").
				WillReturnRows(sqlmock.NewRows([]string{"metadata"}).AddRow("ANY 1 (a, b)"))

			_, err := querySynchronousReplicationMetadata(ctx, db, query)
			Expect(err).To(MatchError(ContainSubstring("while decoding synchronous_standby_names metadata")))
		})
	})

	Describe("countStandbysFlushedAtLeast", func() {
		It("does not query the database when there are no standbys", func(ctx context.Context) {
			count, err := countStandbysFlushedAtLeast(ctx, db, nil, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(BeZero())
		})

		It("returns the number of aligned standbys, whatever role they connect with", func(ctx context.Context) {
			mock.ExpectQuery("FROM pg_catalog.pg_stat_replication").
				WithArgs(sqlmock.AnyArg(), "0/5000060").
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

			count, err := countStandbysFlushedAtLeast(ctx, db, []string{"c-2", "c-3", "c-4"}, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(Equal(2))
		})

		It("compares the standby names ignoring their case", func(ctx context.Context) {
			mock.ExpectQuery(`lower\(application_name COLLATE "C"\) IN \(SELECT lower\(name COLLATE "C"\)`).
				WithArgs(sqlmock.AnyArg(), "0/5000060").
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

			count, err := countStandbysFlushedAtLeast(ctx, db, []string{"C-2"}, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(Equal(1))
		})

		It("caps the LSN to compare with the flush position of the primary", func(ctx context.Context) {
			mock.ExpectQuery(`flush_lsn >= LEAST\(\$2::pg_catalog.pg_lsn, pg_catalog.pg_current_wal_flush_lsn\(\)\)`).
				WithArgs(sqlmock.AnyArg(), "0/5000060").
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

			count, err := countStandbysFlushedAtLeast(ctx, db, []string{"c-2"}, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(count).To(Equal(1))
		})

		It("wraps the query errors", func(ctx context.Context) {
			mock.ExpectQuery("FROM pg_catalog.pg_stat_replication").
				WillReturnError(errors.New("boom"))

			_, err := countStandbysFlushedAtLeast(ctx, db, []string{"c-2"}, "0/5000060")
			Expect(err).To(MatchError(ContainSubstring("boom")))
		})
	})

	Describe("requestCheckpoint", func() {
		It("executes a checkpoint", func(ctx context.Context) {
			mock.ExpectExec("CHECKPOINT").WillReturnResult(sqlmock.NewResult(0, 0))

			Expect(requestCheckpoint(ctx, db)).To(Succeed())
		})

		It("wraps the errors", func(ctx context.Context) {
			mock.ExpectExec("CHECKPOINT").WillReturnError(errors.New("boom"))

			Expect(requestCheckpoint(ctx, db)).To(MatchError(ContainSubstring("boom")))
		})
	})

	Describe("hasCheckpointCompletedWithRedoAtOrAfter", func() {
		It("returns the comparison made by the database", func(ctx context.Context) {
			mock.ExpectQuery("FROM pg_catalog.pg_control_checkpoint").
				WithArgs("0/5000060").
				WillReturnRows(sqlmock.NewRows([]string{"completed"}).AddRow(true))

			completed, err := hasCheckpointCompletedWithRedoAtOrAfter(ctx, db, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(completed).To(BeTrue())
		})

		It("returns false when the last checkpoint is older", func(ctx context.Context) {
			mock.ExpectQuery("FROM pg_catalog.pg_control_checkpoint").
				WithArgs("0/5000060").
				WillReturnRows(sqlmock.NewRows([]string{"completed"}).AddRow(false))

			completed, err := hasCheckpointCompletedWithRedoAtOrAfter(ctx, db, "0/5000060")
			Expect(err).ToNot(HaveOccurred())
			Expect(completed).To(BeFalse())
		})

		It("wraps the query errors", func(ctx context.Context) {
			mock.ExpectQuery("FROM pg_catalog.pg_control_checkpoint").WillReturnError(errors.New("boom"))

			_, err := hasCheckpointCompletedWithRedoAtOrAfter(ctx, db, "0/5000060")
			Expect(err).To(MatchError(ContainSubstring("boom")))
		})
	})
})
