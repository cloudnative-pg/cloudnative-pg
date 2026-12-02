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

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("lifting the fence of an instance", func() {
	const podName = "cluster-example-1"

	// fakeControldata puts on PATH a pg_controldata that prints the given
	// output, or fails when it is empty
	fakeControldata := func(output string) {
		dir := GinkgoT().TempDir()
		script := "#!/bin/sh\nexit 1\n"
		if output != "" {
			script = "#!/bin/sh\ncat <<'EOT'\n" + output + "\nEOT\n"
		}
		//nolint:gosec // the fake pg_controldata must be executable
		Expect(os.WriteFile(filepath.Join(dir, "pg_controldata"), []byte(script), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	state := func(value string) string {
		return "Database cluster state:               " + value
	}

	// newFencedInstance returns a fenced instance with a PGDATA of the given
	// role, whose cluster has the given current and target primary
	newFencedInstance := func(primary bool, currentPrimary, targetPrimary string) *Instance {
		instance := NewInstance().WithPodName(podName)
		instance.PgData = GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(instance.PgData, "pg_wal", "archive_status"), 0o700)).To(Succeed())
		if !primary {
			Expect(os.WriteFile(filepath.Join(instance.PgData, "standby.signal"), nil, 0o600)).To(Succeed())
		}
		instance.SetCluster(&apiv1.Cluster{Status: apiv1.ClusterStatus{
			CurrentPrimary: currentPrimary,
			TargetPrimary:  targetPrimary,
		}})
		instance.SetFencing(true)
		return instance
	}

	expectExit := func(ctx SpecContext, instance *Instance) {
		restartNeeded, err := instance.HandleInstanceCommandRequests(ctx, fenceOff)
		Expect(err).To(MatchError(ErrExitAfterLiftingFence))
		Expect(restartNeeded).To(BeFalse())
		Expect(instance.IsFenced()).To(BeTrue())
	}
	expectRestart := func(ctx SpecContext, instance *Instance) {
		restartNeeded, err := instance.HandleInstanceCommandRequests(ctx, fenceOff)
		Expect(err).ToNot(HaveOccurred())
		Expect(restartNeeded).To(BeTrue())
		Expect(instance.IsFenced()).To(BeFalse())
	}

	It("exits on a cleanly shut down former primary when another instance is the target", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		expectExit(ctx, newFencedInstance(true, podName, "cluster-example-2"))
	})

	It("exits on a cleanly shut down former primary while a failover has no target yet", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		expectExit(ctx, newFencedInstance(true, podName, apiv1.PendingFailoverMarker))
	})

	It("restarts in place when this instance is still the target primary", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		expectRestart(ctx, newFencedInstance(true, podName, podName))
	})

	It("restarts in place after a canceled switchover back to this instance", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		expectRestart(ctx, newFencedInstance(true, "cancel", podName))
	})

	It("restarts a replica in place whatever the target primary", func(ctx SpecContext) {
		fakeControldata(state("shut down in recovery"))
		expectRestart(ctx, newFencedInstance(false, "cluster-example-2", "cluster-example-3"))
	})

	// A primary demoted while stopped has standby.signal, and pg_controldata
	// still reports the clean shutdown of the primary
	It("restarts a demoted, not yet started instance in place", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		expectRestart(ctx, newFencedInstance(false, podName, "cluster-example-2"))
	})

	DescribeTable("restarts a former primary in place when its shutdown is not known to be clean",
		func(ctx SpecContext, output string) {
			fakeControldata(output)
			expectRestart(ctx, newFencedInstance(true, podName, "cluster-example-2"))
		},
		Entry("in production", state("in production")),
		Entry("shutting down", state("shutting down")),
		Entry("no state in the output", "pg_control version number:            1700"),
		Entry("pg_controldata fails", ""),
	)

	It("restarts in place when the role of PGDATA cannot be read", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		instance := newFencedInstance(true, podName, "cluster-example-2")
		// A regular file as PGDATA makes reading the signal files fail
		notADir := filepath.Join(GinkgoT().TempDir(), "pgdata")
		Expect(os.WriteFile(notADir, nil, 0o600)).To(Succeed())
		instance.PgData = notADir

		expectRestart(ctx, instance)
	})

	It("restarts in place, and keeps the PID file, when a PID file exists", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		instance := newFencedInstance(true, podName, "cluster-example-2")
		pidFile := filepath.Join(instance.PgData, PostgresqlPidFile)
		Expect(os.WriteFile(pidFile, []byte("not a pid"), 0o600)).To(Succeed())

		expectRestart(ctx, instance)
		Expect(pidFile).To(BeAnExistingFile())
	})

	It("restarts in place when WAL files are waiting to be archived", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		instance := newFencedInstance(true, podName, "cluster-example-2")
		archiveStatus := filepath.Join(instance.PgData, "pg_wal", "archive_status")
		Expect(os.WriteFile(filepath.Join(archiveStatus, "000000010000000000000007.ready"), nil, 0o600)).To(Succeed())

		expectRestart(ctx, instance)
	})

	It("restarts in place when the WAL archive status cannot be read", func(ctx SpecContext) {
		fakeControldata(state("shut down"))
		instance := newFencedInstance(true, podName, "cluster-example-2")
		archiveStatus := filepath.Join(instance.PgData, "pg_wal", "archive_status")
		Expect(os.Remove(archiveStatus)).To(Succeed())
		Expect(os.WriteFile(archiveStatus, nil, 0o600)).To(Succeed())

		expectRestart(ctx, instance)
	})

	It("restarts in place when pg_controldata does not answer in time", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		//nolint:gosec // the fake pg_controldata must be executable
		Expect(os.WriteFile(filepath.Join(dir, "pg_controldata"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		previous := pgControldataTimeout
		pgControldataTimeout = 200 * time.Millisecond
		DeferCleanup(func() { pgControldataTimeout = previous })

		start := time.Now()
		expectRestart(ctx, newFencedInstance(true, podName, "cluster-example-2"))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})

	It("restarts in place when pg_control fails its CRC check", func(ctx SpecContext) {
		fakeControldata("WARNING: Calculated CRC checksum does not match value stored in file.\n" +
			"Either the file is corrupt, or it has a different layout than this program\n" +
			"is expecting.  The results below are untrustworthy.\n\n" + state("shut down"))
		expectRestart(ctx, newFencedInstance(true, podName, "cluster-example-2"))
	})

	It("reads pg_controldata in the C locale", func() {
		dir := GinkgoT().TempDir()
		//nolint:gosec // the fake pg_controldata must be executable
		Expect(os.WriteFile(filepath.Join(dir, "pg_controldata"),
			[]byte("#!/bin/sh\necho \"LC_ALL=$LC_ALL\"\n"), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		GinkgoT().Setenv("LC_ALL", "de_DE.UTF-8")

		output, err := NewInstance().GetPgControldata()
		Expect(err).ToNot(HaveOccurred())
		Expect(output).To(ContainSubstring("LC_ALL=C\n"))
	})

	It("stops waiting to lift the fence when its context ends and nothing receives the request", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		go func() { done <- NewInstance().RequestAndWaitFencingOff(ctx, time.Second, nil) }()
		Eventually(done, 5*time.Second).Should(Receive(HaveOccurred()))
	})

	It("keeps the fence and does not restart when the instance manager stops during the checks", func() {
		dir := GinkgoT().TempDir()
		//nolint:gosec // the fake pg_controldata must be executable
		Expect(os.WriteFile(filepath.Join(dir, "pg_controldata"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		instance := newFencedInstance(true, podName, "cluster-example-2")
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		restartNeeded, err := instance.HandleInstanceCommandRequests(ctx, fenceOff)
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(restartNeeded).To(BeFalse())
		Expect(instance.IsFenced()).To(BeTrue())
	})
})
