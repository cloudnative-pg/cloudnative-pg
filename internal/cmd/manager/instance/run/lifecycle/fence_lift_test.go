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

package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/concurrency"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// These specs run Start with fake PostgreSQL commands, driven by files in
// $LIFECYCLE_EVENTS:
//   - postgres appends a line to "starts", creates "pid" (the server runs) and
//     runs until "exit" exists;
//   - pg_ctl status reports a running server while "pid" exists; pg_ctl stop
//     removes "pid" and creates "exit";
//   - pg_controldata counts its calls in "ctl-calls" and reports a clean
//     shutdown. The call whose number is in "hold-at" creates "held" and
//     waits until "release" exists, and then creates "released".
//
// Each wait of a fake command ends after up to 600 polls of 50 ms.
var _ = Describe("PostgresLifecycle.Start when the fence of a former primary is lifted", func() {
	var (
		events    string
		instance  *postgres.Instance
		lifecycle *PostgresLifecycle
		returned  chan error
		lifted    chan struct{}
	)

	const waitFor = `
wait_for() {
	n=0
	while [ ! -f "$LIFECYCLE_EVENTS/$1" ] && [ $n -lt 600 ]; do sleep 0.05; n=$((n+1)); done
}
`
	writeScript := func(dir, name, body string) string {
		path := filepath.Join(dir, name)
		//nolint:gosec // the fake commands must be executable
		Expect(os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700)).To(Succeed())
		return path
	}
	exists := func(name string) func() bool {
		return func() bool {
			_, err := os.Stat(filepath.Join(events, name))
			return err == nil
		}
	}
	touch := func(name string) {
		Expect(os.WriteFile(filepath.Join(events, name), nil, 0o600)).To(Succeed())
	}
	lines := func(name string) func() int {
		return func() int {
			content, err := os.ReadFile(filepath.Join(events, name)) //nolint:gosec // a file of the test
			if err != nil {
				return 0
			}
			return strings.Count(string(content), "\n")
		}
	}

	// start runs Start for the former primary cluster-1, while cluster-2 is
	// the target primary
	start := func(ctx context.Context, holdAt ...string) {
		bin := GinkgoT().TempDir()
		events = GinkgoT().TempDir()
		pgData := filepath.Join(GinkgoT().TempDir(), "pgdata")
		Expect(os.MkdirAll(filepath.Join(pgData, "pg_wal", "archive_status"), 0o700)).To(Succeed())
		if len(holdAt) > 0 {
			Expect(os.WriteFile(filepath.Join(events, "hold-at"), []byte(holdAt[0]), 0o600)).To(Succeed())
		}
		writeScript(bin, "pg_controldata", waitFor+`
while ! mkdir "$LIFECYCLE_EVENTS/ctl-lock" 2>/dev/null; do sleep 0.01; done
echo >> "$LIFECYCLE_EVENTS/ctl-calls"
n=$(wc -l < "$LIFECYCLE_EVENTS/ctl-calls" | tr -d ' ')
rmdir "$LIFECYCLE_EVENTS/ctl-lock"
if [ -f "$LIFECYCLE_EVENTS/hold-at" ] && [ "$n" = "$(cat "$LIFECYCLE_EVENTS/hold-at")" ]; then
	touch "$LIFECYCLE_EVENTS/held"
	wait_for release
	touch "$LIFECYCLE_EVENTS/released"
fi
echo "Database cluster state:               shut down"
echo "Bytes per WAL segment:                16777216"
`)
		writeScript(bin, "pg_ctl", `
case "$*" in
*status*) [ -f "$LIFECYCLE_EVENTS/pid" ] && exit 0; exit 3 ;;
*stop*) rm -f "$LIFECYCLE_EVENTS/pid"; touch "$LIFECYCLE_EVENTS/exit"; exit 0 ;;
esac
`)
		postgresPath := writeScript(bin, "postgres", waitFor+`
touch "$LIFECYCLE_EVENTS/pid"
echo >> "$LIFECYCLE_EVENTS/starts"
wait_for exit
rm -f "$LIFECYCLE_EVENTS/pid"
`)
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		GinkgoT().Setenv("POSTGRES_NAME", postgresPath)
		GinkgoT().Setenv("PGHOST", GinkgoT().TempDir())
		GinkgoT().Setenv("LIFECYCLE_EVENTS", events)

		instance = postgres.NewInstance().WithPodName("cluster-1")
		instance.PgData = pgData
		instance.SetCluster(&apiv1.Cluster{
			Spec:   apiv1.ClusterSpec{MaxStopDelay: 30},
			Status: apiv1.ClusterStatus{CurrentPrimary: "cluster-1", TargetPrimary: "cluster-2"},
		})
		initialized := concurrency.NewExecuted()
		initialized.Broadcast()

		runCtx, cancelRun := context.WithCancel(ctx)
		lifecycle = NewPostgres(runCtx, instance, concurrency.MultipleExecuted{initialized})
		returned = make(chan error, 1)
		lifted = make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			returned <- lifecycle.Start(runCtx)
		}()
		DeferCleanup(func() {
			touch("release")
			touch("exit")
			cancelRun()
			Eventually(done, 30*time.Second).Should(BeClosed())
			// The fake commands end before their directory is removed
			if exists("held")() {
				Eventually(exists("released"), 10*time.Second).Should(BeTrue())
			}
			Eventually(lifted, 10*time.Second).Should(BeClosed())
			instance.ShutdownConnections()
		})
	}

	// startHeld starts with the first pg_controldata call, the free space
	// check of the start, held until "release" exists
	startHeld := func(ctx context.Context) {
		start(ctx, "1")
	}

	// fence stops PostgreSQL with a fence, lift lifts the fence
	fence := func() {
		Eventually(lines("starts"), 10*time.Second).Should(Equal(1))
		instance.RequestFencingOn(context.Background())
		Eventually(exists("exit"), 10*time.Second).Should(BeTrue())
	}
	lift := func(ctx context.Context) {
		go func() {
			defer close(lifted)
			_ = instance.RequestAndWaitFencingOff(ctx, 2*time.Second, nil)
		}()
	}

	// pendingStart fences the instance while its first start waits in the
	// free space check, and then lifts the fence
	pendingStart := func(ctx context.Context) {
		Eventually(exists("held"), 10*time.Second).Should(BeTrue())
		Expect(instance.RequestFencingOn(ctx)).To(BeTrue())
		Eventually(instance.IsFenced, 10*time.Second).Should(BeTrue())
		lift(ctx)
	}

	It("keeps the fence and exits when the fence is lifted during a pending start", func(ctx SpecContext) {
		startHeld(ctx)
		pendingStart(ctx)
		// The exit waits for the start, which goes on now and must not start
		// the postmaster
		Consistently(returned, 6*time.Second).ShouldNot(Receive())
		touch("release")

		Eventually(returned, 15*time.Second).Should(Receive(BeNil()))
		Expect(lines("starts")()).To(Equal(0))
	})

	It("does not exit when the fence is set again during the pending start", func(ctx SpecContext) {
		startHeld(ctx)
		pendingStart(ctx)
		Consistently(returned, 6*time.Second).ShouldNot(Receive())
		// The reconciler sees the fence again: the lift is revoked
		instance.ObserveFence()
		touch("release")

		Consistently(returned, 5*time.Second).ShouldNot(Receive())
		Expect(lines("starts")()).To(Equal(0))
		Expect(instance.IsFenced()).To(BeTrue())
	})

	It("exits instead of starting the former primary again", func(ctx SpecContext) {
		start(ctx)
		fence()
		lift(ctx)

		Eventually(returned, 15*time.Second).Should(Receive(BeNil()))
		Expect(lines("starts")()).To(Equal(1))
	})

	It("exits also when the cleanup of the stopped session is slow", func(ctx SpecContext) {
		start(ctx)
		Eventually(lines("starts"), 10*time.Second).Should(Equal(1))
		// The next pg_controldata call is the log of the session after the
		// postmaster exited: it waits until the end of the spec
		held := lines("ctl-calls")() + 1
		Expect(os.WriteFile(filepath.Join(events, "hold-at"), []byte(strconv.Itoa(held)), 0o600)).To(Succeed())
		fence()
		// The deferred log of the session after the postmaster exited waits in
		// its cleanup; only then the fence is lifted, so the clean-shutdown
		// check of the lift is the next pg_controldata call
		Eventually(exists("held"), 10*time.Second).Should(BeTrue())
		lift(ctx)

		Eventually(returned, 15*time.Second).Should(Receive(BeNil()))
		Expect(lines("starts")()).To(Equal(1))
	})
})
