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
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a fence that is set again while it is being lifted", func() {
	It("keeps the fence when the lift was revoked before the lifecycle cleared it", func() {
		instance := NewInstance()
		instance.SetFencing(true)

		liftCtx, cancelLift := context.WithCancel(context.Background())
		lifted := make(chan error, 1)
		go func() { lifted <- instance.RequestAndWaitFencingOff(liftCtx, time.Minute, nil) }()

		// The lifecycle received the request; the fence is set again before it decides
		var req InstanceCommand
		Eventually(instance.instanceCommandChan).Should(Receive(&req))
		Expect(req).To(Equal(fenceOff))
		cancelLift()
		Eventually(lifted, 10*time.Second).Should(Receive())
		// What the reconciler does when the wait was canceled by a fence set again
		Expect(instance.FenceAgainAfterCanceledLift()).To(BeFalse())

		restart, err := instance.HandleInstanceCommandRequests(context.Background(), req)
		Expect(err).ToNot(HaveOccurred())
		Expect(restart).To(BeFalse())
		Expect(instance.IsFenced()).To(BeTrue())
	})

	It("keeps tolerating a stopped instance when the lift was not delivered", func() {
		instance := NewInstance()
		instance.SetFencing(true)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(instance.RequestAndWaitFencingOff(ctx, time.Minute, nil)).ToNot(Succeed())
		Expect(instance.IsFenced()).To(BeTrue())
		Expect(instance.MightBeUnavailable()).To(BeTrue())
	})

	It("does not commit a lift that was revoked, when a later lift is pending", func() {
		instance := NewInstance()
		instance.SetFencing(true)
		// The lifecycle received lift A, which is then revoked by a fence set again
		instance.lastLift = &FenceLift{}
		instance.takeLift()
		Expect(instance.FenceAgainAfterCanceledLift()).To(BeFalse())
		// The fence is lifted again: lift B is requested while A is still checked
		instance.lastLift = &FenceLift{}

		Expect(instance.CommitFenceLift()).To(BeFalse())
		Expect(instance.IsFenced()).To(BeTrue())
	})

	It("commits a lift whose wait timed out, without a fence set again", func() {
		instance := NewInstance()
		instance.SetFencing(true)
		instance.lastLift = &FenceLift{waitEnded: true}
		instance.takeLift()

		Expect(instance.CommitFenceLift()).To(BeTrue())
		Expect(instance.IsFenced()).To(BeFalse())
		Expect(instance.MightBeUnavailable()).To(BeFalse())
	})

	It("does not commit a lift whose wait ended, after the reconciler saw the fence again", func() {
		instance := NewInstance()
		instance.SetFencing(true)
		instance.lastLift = &FenceLift{waitEnded: true}
		instance.takeLift()
		// The next reconcile reads the Cluster fenced again; the local flag is still set
		instance.ObserveFence()

		Expect(instance.CommitFenceLift()).To(BeFalse())
		Expect(instance.LiftRevoked()).To(BeTrue())
		Expect(instance.IsFenced()).To(BeTrue())
	})

	It("does not repeat a shutdown that pg_ctl attempted and that failed", func() {
		bin := GinkgoT().TempDir()
		state := GinkgoT().TempDir()
		script := "#!/bin/sh\ncase \"$*\" in\n*status*) exit 0;;\n" +
			"*stop*) echo stop >> " + state + "/calls; exit 1;;\nesac\nexit 0\n"
		// #nosec G306 -- the fake must be executable
		Expect(os.WriteFile(filepath.Join(bin, "pg_ctl"), []byte(script), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+":"+os.Getenv("PATH"))
		GinkgoT().Setenv("PGHOST", GinkgoT().TempDir())

		instance := NewInstance()
		instance.PgData = GinkgoT().TempDir()
		child := exec.Command("sleep", "60")
		Expect(child.Start()).To(Succeed())
		DeferCleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
		instance.startedPostmaster.Store(child.Process)
		instance.SetPostmasterPID(child.Process.Pid)

		_, err := instance.HandleInstanceCommandRequests(context.Background(), fenceOn)
		Expect(err).To(HaveOccurred())
		calls, _ := os.ReadFile(filepath.Join(state, "calls")) // #nosec G304 -- a test directory
		// One fast and one immediate shutdown
		Expect(strings.Count(string(calls), "stop")).To(Equal(2))
	})

	It("revokes a lift when the fence is seen before the request is sent", func() {
		instance := NewInstance()
		instance.SetFencing(true)
		lift := instance.NewFenceLift()
		// The first poll sees the fence before the lift is sent
		instance.ObserveFence()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go instance.requestFencingOff(ctx, lift)
		Eventually(instance.instanceCommandChan).Should(Receive())
		instance.takeLift()

		Expect(instance.LiftRevoked()).To(BeTrue())
		Expect(instance.CommitFenceLift()).To(BeFalse())
	})

	It("does not block a fence request when nothing receives it", func() {
		instance := NewInstance()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		sent := make(chan bool, 1)
		go func() { sent <- instance.RequestFencingOn(ctx) }()
		Eventually(sent, 2*time.Second).Should(Receive(BeFalse()))
	})

	It("stops a postmaster whose PID file appears between two checks", func() {
		// pg_ctl: the first status finds no server, the next ones find it; stop is recorded
		bin := GinkgoT().TempDir()
		state := GinkgoT().TempDir()
		script := "#!/bin/sh\ncase \"$*\" in\n*status*) n=$(cat " + state + "/n 2>/dev/null || echo 0); " +
			"echo $((n+1)) > " + state + "/n; [ \"$n\" -ge 1 ] && exit 0; exit 3;;\n" +
			"*stop*) echo stop >> " + state + "/calls; exit 0;;\nesac\nexit 0\n"
		// #nosec G306 -- the fake must be executable
		Expect(os.WriteFile(filepath.Join(bin, "pg_ctl"), []byte(script), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+":"+os.Getenv("PATH"))
		GinkgoT().Setenv("PGHOST", GinkgoT().TempDir())

		instance := NewInstance()
		instance.PgData = GinkgoT().TempDir()
		child := exec.Command("sleep", "60")
		Expect(child.Start()).To(Succeed())
		DeferCleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
		instance.startedPostmaster.Store(child.Process)
		instance.SetPostmasterPID(child.Process.Pid)

		_, err := instance.HandleInstanceCommandRequests(context.Background(), fenceOn)
		Expect(err).ToNot(HaveOccurred())
		calls, _ := os.ReadFile(filepath.Join(state, "calls")) // #nosec G304 -- a test directory
		Expect(strings.Count(string(calls), "stop")).To(Equal(1))
	})

	It("stops waiting for the restart as soon as the wait is canceled", func() {
		GinkgoT().Setenv("PGHOST", GinkgoT().TempDir())
		instance := NewInstance()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- instance.waitForInstanceRestarted(ctx, start) }()
		// The first query fails at once: no server is listening
		time.Sleep(500 * time.Millisecond)
		cancel()
		Eventually(done, 2*time.Second).Should(Receive(HaveOccurred()))
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
	})

	It("does not signal a postmaster without a known process handle", func() {
		child := exec.Command("sleep", "60")
		Expect(child.Start()).To(Succeed())
		exited := make(chan error, 1)
		go func() { exited <- child.Wait() }()
		DeferCleanup(func() { _ = child.Process.Kill() })

		instance := NewInstance()
		instance.PgData = GinkgoT().TempDir()
		// Only the PID is known: it can belong to another process by now
		instance.SetPostmasterPID(child.Process.Pid)

		_, err := instance.HandleInstanceCommandRequests(context.Background(), fenceOn)
		Expect(err).To(HaveOccurred())
		Consistently(exited, 2*time.Second).ShouldNot(Receive())
	})

	It("does not signal through the handle of a postmaster that already exited", func() {
		old := exec.Command("true")
		Expect(old.Run()).To(Succeed())

		instance := NewInstance()
		instance.startedPostmaster.Store(old.Process)
		instance.SetPostmasterPID(old.Process.Pid)

		Expect(instance.InterruptPostmaster()).To(MatchError(os.ErrProcessDone))
	})

	DescribeTable("stops a postmaster that runs before it wrote its PID file",
		func(alreadyFenced bool) {
			// A child process that has no PID file yet, as a postmaster just after exec
			child := exec.Command("sleep", "60")
			Expect(child.Start()).To(Succeed())
			exited := make(chan error, 1)
			go func() { exited <- child.Wait() }()
			DeferCleanup(func() { _ = child.Process.Kill() })

			instance := NewInstance()
			instance.PgData = GinkgoT().TempDir()
			instance.startedPostmaster.Store(child.Process)
			instance.SetPostmasterPID(child.Process.Pid)
			// Already fenced: the fence was set again after its lift was committed
			instance.SetFencing(alreadyFenced)

			restart, _ := instance.HandleInstanceCommandRequests(context.Background(), fenceOn)
			Expect(restart).To(BeFalse())
			Expect(instance.IsFenced()).To(BeTrue())
			Eventually(exited, 10*time.Second).Should(Receive())
		},
		Entry("on a fence request", false),
		Entry("on a fence request after a committed lift", true),
	)
})
