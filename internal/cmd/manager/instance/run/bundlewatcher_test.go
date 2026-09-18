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

package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("bundle watcher", func() {
	var (
		directory string
		events    chan event.GenericEvent
		cancel    context.CancelFunc
		done      chan error
	)

	// kubeletSync mimics how kubelet updates a Secret volume: it writes the
	// new content in a fresh directory and atomically re-points the "..data"
	// symlink to it.
	kubeletSyncIn := func(dir, revision string) {
		revisionDir := filepath.Join(dir, "..rev_"+revision)
		Expect(os.Mkdir(revisionDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(revisionDir, "secret__a"), []byte(revision), 0o600)).To(Succeed())

		tmpLink := filepath.Join(dir, "..data_tmp")
		Expect(os.Symlink(revisionDir, tmpLink)).To(Succeed())

		dataLink := filepath.Join(dir, "..data")
		Expect(os.Rename(tmpLink, dataLink)).To(Succeed())
	}
	kubeletSync := func(revision string) { kubeletSyncIn(directory, revision) }

	BeforeEach(func() {
		if runtime.GOOS != "linux" {
			// Only inotify reports a Create event when a rename replaces an
			// existing name, which is how kubelet updates the bundle
			Skip("the bundles are updated by kubelet on Linux")
		}

		directory = GinkgoT().TempDir()
		events = make(chan event.GenericEvent)
		done = make(chan error, 1)

		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		instance := postgres.NewInstance().WithClusterName("cluster-example").WithNamespace("default")
		go func() {
			defer GinkgoRecover()
			done <- watchBundleDirectories(ctx, []string{directory}, instance, events)
		}()

		// The watcher is ready once it reports an update: keep updating the
		// bundle until that happens, then discard what is left over
		warmups := 0
		Eventually(func() bool {
			warmups++
			kubeletSync(fmt.Sprintf("warmup-%d", warmups))
			select {
			case <-events:
				return true
			case <-time.After(200 * time.Millisecond):
				return false
			}
		}).Should(BeTrue())
		Eventually(events, 200*time.Millisecond).ShouldNot(Receive())
	})

	AfterEach(func() {
		cancel()
		Eventually(done).Should(Receive(Succeed()))
	})

	It("triggers a reconciliation of its own cluster when the bundle is updated", func() {
		kubeletSync("1")

		var ev event.GenericEvent
		Eventually(events).Should(Receive(&ev))
		Expect(ev.Object.GetName()).To(Equal("cluster-example"))
		Expect(ev.Object.GetNamespace()).To(Equal("default"))
	})

	It("triggers a reconciliation for every update", func() {
		kubeletSync("1")
		Eventually(events).Should(Receive())

		kubeletSync("2")
		Eventually(events).Should(Receive())
	})

	It("ignores the intermediate steps of an update", func() {
		Expect(os.Mkdir(filepath.Join(directory, "..rev_1"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(directory, "regular-file"), []byte("x"), 0o600)).To(Succeed())
		Expect(os.Chmod(filepath.Join(directory, "regular-file"), 0o400)).To(Succeed())
		Expect(os.Remove(filepath.Join(directory, "regular-file"))).To(Succeed())

		Consistently(events, 500*time.Millisecond).ShouldNot(Receive())
	})

	It("watches every directory, skipping the ones that are not mounted", func() {
		otherDirectory := GinkgoT().TempDir()
		otherEvents := make(chan event.GenericEvent)
		otherDone := make(chan error, 1)
		ctx, cancelOther := context.WithCancel(context.Background())
		instance := postgres.NewInstance().WithClusterName("cluster-example").WithNamespace("default")
		go func() {
			defer GinkgoRecover()
			otherDone <- watchBundleDirectories(
				ctx, []string{filepath.Join(directory, "missing"), otherDirectory}, instance, otherEvents)
		}()

		warmups := 0
		Eventually(func() bool {
			warmups++
			kubeletSyncIn(otherDirectory, fmt.Sprintf("warmup-%d", warmups))
			select {
			case <-otherEvents:
				return true
			case <-time.After(200 * time.Millisecond):
				return false
			}
		}).Should(BeTrue())

		cancelOther()
		Eventually(otherDone).Should(Receive(Succeed()))
	})
})
