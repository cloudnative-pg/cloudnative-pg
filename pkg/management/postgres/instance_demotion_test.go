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
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("verifyCleanShutdown", func() {
	controlData := func(state string) string {
		return "pg_control version number:            1700\n" +
			"Database cluster state:               " + state + "\n" +
			"Latest checkpoint's TimeLineID:       3\n"
	}

	It("accepts a primary that shut down and has nothing left to archive", func() {
		Expect(verifyCleanShutdown(controlData("shut down"), 0)).To(Succeed())
	})

	It("refuses a primary with WAL files that were not archived, even if it shut down", func() {
		err := verifyCleanShutdown(controlData("shut down"), 1)
		Expect(err).To(MatchError(ErrNotCleanlyShutDown))
		Expect(err).To(MatchError(ContainSubstring("not been archived")))
	})

	DescribeTable("refuses any other state",
		func(state string) {
			Expect(verifyCleanShutdown(controlData(state), 0)).To(MatchError(ErrNotCleanlyShutDown))
		},
		Entry("in production, as after an immediate shutdown", "in production"),
		Entry("shutting down", "shutting down"),
		Entry("in crash recovery", "in crash recovery"),
		Entry("a replica", "shut down in recovery"),
		Entry("no state at all", ""),
	)
})

var _ = Describe("checkCleanShutdownOf", func() {
	const shutDown = "Database cluster state:               shut down\n"

	var instance *Instance
	var archiveStatus string

	BeforeEach(func() {
		instance = NewInstance()
		instance.PgData = GinkgoT().TempDir()
		archiveStatus = filepath.Join(instance.PgData, "pg_wal", "archive_status")
		Expect(os.MkdirAll(archiveStatus, 0o700)).To(Succeed())
	})

	It("accepts a shut down primary whose WAL files were all archived", func(ctx context.Context) {
		Expect(os.WriteFile(filepath.Join(archiveStatus, "000000010000000000000001.done"), nil, 0o600)).To(Succeed())

		Expect(instance.checkCleanShutdownOf(ctx, shutDown)).To(Succeed())
	})

	DescribeTable("refuses a shut down primary with something waiting to be archived",
		func(ctx context.Context, name string) {
			Expect(os.WriteFile(filepath.Join(archiveStatus, name), nil, 0o600)).To(Succeed())

			Expect(instance.checkCleanShutdownOf(ctx, shutDown)).To(MatchError(ErrNotCleanlyShutDown))
		},
		Entry("a WAL segment", "000000010000000000000001.ready"),
		Entry("a timeline history file", "00000002.history.ready"),
		Entry("a backup history file", "000000010000000000000002.00000028.backup.ready"),
	)
})

var _ = Describe("handleDemotion", func() {
	var instance *Instance

	BeforeEach(func() {
		instance = NewInstance().WithPodName("cluster-1").WithClusterName("cluster")
		instance.PgData = GinkgoT().TempDir()
		// A primary: no standby.signal
		instance.SetMightBeUnavailable(true)
		instance.releasePrimaryLease = func(context.Context) error {
			Fail("the primary lease must not be released when PostgreSQL did not stop")
			return nil
		}
	})

	It("gives up without touching the lease or the signal files when PostgreSQL cannot be stopped",
		func(ctx context.Context) {
			restart, err := instance.handleDemotion(ctx)

			Expect(err).To(HaveOccurred())
			Expect(restart).To(BeFalse())
			// So that the lifecycle manager exits when the postmaster is gone
			Expect(instance.MightBeUnavailable()).To(BeFalse())
			Expect(filepath.Join(instance.PgData, "standby.signal")).ToNot(BeAnExistingFile())
			isPrimary, err := instance.IsPrimary()
			Expect(err).ToNot(HaveOccurred())
			Expect(isPrimary).To(BeTrue())
		})
})

var _ = Describe("RequestAndWaitDemotion", func() {
	It("sends the command, expects the instance to be down meanwhile, and restores the flags",
		func(ctx context.Context) {
			instance := NewInstance().WithPodName("cluster-1").WithClusterName("cluster")
			instance.PgData = GinkgoT().TempDir()
			Expect(os.MkdirAll(instance.PgData, 0o700)).To(Succeed())

			seen := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				Expect(<-instance.GetInstanceCommandChan()).To(BeEquivalentTo("Demote"))
				Expect(instance.MightBeUnavailable()).To(BeTrue())
				Expect(instance.IsDemoting()).To(BeTrue())
				close(seen)
			}()

			// Nothing runs PostgreSQL, so this ends when its context does
			waitCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			err := instance.RequestAndWaitDemotion(waitCtx, time.Minute)

			Eventually(seen).Should(BeClosed())
			Expect(err).To(HaveOccurred())
			Expect(instance.MightBeUnavailable()).To(BeFalse())
			Expect(instance.IsDemoting()).To(BeFalse())
		})
})
