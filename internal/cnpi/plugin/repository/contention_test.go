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

package repository

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestPluginPoolContention12311(t *testing.T) {
	const workers = 10
	r := NewWithMaxConcurrentReconciles(workers).(*data)
	t.Cleanup(r.Close)
	for _, name := range []string{"shared", "other"} {
		if err := r.setPluginProtocol(name, newUnitTestProtocol(name), pluginSetupOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	checkout := func(name string, timeout time.Duration) (func(), error) {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		c, err := r.GetConnection(ctx, name)
		if err != nil {
			return nil, err
		}
		closeOnce := sync.OnceFunc(func() {
			if err := c.Close(); err != nil {
				t.Errorf("close %s: %v", name, err)
			}
		})
		t.Cleanup(closeOnce)
		return closeOnce, nil
	}

	releaseBackup, err := checkout("shared", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(func() {
			if _, err := checkout("shared", 5*time.Second); err != nil {
				t.Errorf("checkout failed: %v", err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	shared := r.pluginConnectionPool["shared"]
	if got := shared.Stat().AcquiredResources(); got != workers {
		t.Fatalf("expected %d held connections, got %d", workers, got)
	}
	t.Logf("same plugin: 1 simulated Backup + 9 concurrent Cluster checkouts, %d held", shared.Stat().AcquiredResources())

	closeOther, err := checkout("other", 5*time.Second)
	if err != nil {
		t.Fatalf("independent plugin blocked: %v", err)
	}
	closeOther()
	t.Log("another plugin remains usable")
	started := time.Now()
	_, err = checkout("shared", 250*time.Millisecond)
	t.Logf("extra same-plugin checkout, context deadline=250ms, elapsed=%s, err=%v", time.Since(started), err)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded on the full pool, got %v", err)
	}
	releaseBackup()
	if _, err = checkout("shared", 5*time.Second); err != nil {
		t.Fatalf("unable to reuse a released slot: %v", err)
	}
	stat := shared.Stat()
	if stat.AcquiredResources() != workers || stat.TotalResources() != workers {
		t.Fatalf("held=%d total=%d", stat.AcquiredResources(), stat.TotalResources())
	}
	t.Logf("slot reused: held=%d total=%d", stat.AcquiredResources(), stat.TotalResources())
}
