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
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// storageCheckCacheDuration is how long a storage check result is cached
	// to avoid I/O spikes from concurrent probe requests.
	storageCheckCacheDuration = 2 * time.Second

	// writeProbeFileName is the temporary probe file name used to test volume writability.
	writeProbeFileName = ".cnpg_write_probe"
)

// CheckStorageWritability verifies that the instance's data volume (and WAL volume if separate)
// is responsive and writable. It writes a tiny probe file, syncs it to disk (fsync), closes,
// and deletes it. If the volume is hung (e.g. fsfreeze, hung storage controller, dead disk),
// the check times out and returns an error.
func (instance *Instance) CheckStorageWritability(ctx context.Context) error {
	if instance.PgData == "" {
		return nil
	}

	cluster := instance.GetClusterOrDefault()
	if !cluster.IsDataVolumeCheckEnabled() {
		return nil
	}

	timeout := cluster.GetDataVolumeCheckTimeout()
	tracker := &instance.storageCheckTracker

	tracker.mu.Lock()
	if attempt := tracker.current; attempt != nil {
		elapsed := time.Since(attempt.startTime)
		if elapsed >= timeout {
			tracker.mu.Unlock()
			return storageCheckTimeoutError(timeout)
		}
		tracker.mu.Unlock()
		return waitForStorageCheck(ctx, attempt, timeout-elapsed, timeout)
	}

	if !tracker.lastChecked.IsZero() && time.Since(tracker.lastChecked) < storageCheckCacheDuration {
		err := tracker.lastError
		tracker.mu.Unlock()
		return err
	}

	attempt := &storageCheckAttempt{
		startTime: time.Now(),
		done:      make(chan struct{}),
	}
	tracker.current = attempt
	checkFn := tracker.checkDirFunc
	if checkFn == nil {
		checkFn = testDirectoryWritability
	}
	pgData := instance.PgData
	tracker.mu.Unlock()

	go func() {
		err := runStorageChecks(pgData, checkFn)
		attempt.err = err

		tracker.mu.Lock()
		if tracker.current == attempt {
			tracker.current = nil
		}
		tracker.lastChecked = time.Now()
		tracker.lastError = err
		tracker.mu.Unlock()

		close(attempt.done)
	}()

	return waitForStorageCheck(ctx, attempt, timeout, timeout)
}

func storageCheckTimeoutError(timeout time.Duration) error {
	return fmt.Errorf("storage writability check timed out after %s: volume is unresponsive/hung", timeout)
}

func waitForStorageCheck(
	ctx context.Context,
	attempt *storageCheckAttempt,
	waitTimeout time.Duration,
	configuredTimeout time.Duration,
) error {
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case <-attempt.done:
		return attempt.err
	case <-timer.C:
		return storageCheckTimeoutError(configuredTimeout)
	case <-ctx.Done():
		return fmt.Errorf("storage writability check interrupted: %w", ctx.Err())
	}
}

func runStorageChecks(pgData string, checkFn func(dir string) error) error {
	dirs := []string{pgData}

	walDir := filepath.Join(pgData, "pg_wal")
	resolvedPgData, pgDataErr := filepath.EvalSymlinks(pgData)
	if pgDataErr != nil {
		resolvedPgData = filepath.Clean(pgData)
	}
	if evalWal, err := filepath.EvalSymlinks(walDir); err == nil {
		expectedWal := filepath.Join(resolvedPgData, "pg_wal")
		if filepath.Clean(evalWal) != expectedWal && filepath.Clean(evalWal) != resolvedPgData {
			dirs = append(dirs, evalWal)
		}
	}

	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("failed to stat storage directory %s: %w", dir, err)
		}
		if !info.IsDir() {
			continue
		}
		if err := checkFn(dir); err != nil {
			return err
		}
	}
	return nil
}

func testDirectoryWritability(dir string) error {
	probeFile := filepath.Join(dir, writeProbeFileName)
	f, err := os.OpenFile(probeFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("failed to open probe file in %s: %w", dir, err)
	}
	_, writeErr := f.Write([]byte("1"))
	syncErr := f.Sync()
	closeErr := f.Close()
	_ = os.Remove(probeFile)

	if writeErr != nil {
		return fmt.Errorf("failed to write probe file in %s: %w", dir, writeErr)
	}
	if syncErr != nil {
		return fmt.Errorf("failed to fsync probe file in %s: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close probe file in %s: %w", dir, closeErr)
	}
	return nil
}
