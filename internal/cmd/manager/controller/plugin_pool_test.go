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

package controller

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cloudnative-pg/cnpg-i/pkg/identity"
	"google.golang.org/grpc"

	cnpgiClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/repository"
)

type poolTestPlugin struct {
	identity.UnimplementedIdentityServer
}

func (poolTestPlugin) GetPluginMetadata(
	context.Context, *identity.GetPluginMetadataRequest,
) (*identity.GetPluginMetadataResponse, error) {
	return &identity.GetPluginMetadataResponse{Name: "shared", Version: "1.0.0"}, nil
}

func (poolTestPlugin) GetPluginCapabilities(
	context.Context, *identity.GetPluginCapabilitiesRequest,
) (*identity.GetPluginCapabilitiesResponse, error) {
	return &identity.GetPluginCapabilitiesResponse{}, nil
}

func (poolTestPlugin) Probe(context.Context, *identity.ProbeRequest) (*identity.ProbeResponse, error) {
	return &identity.ProbeResponse{Ready: true}, nil
}

func poolTestRepository(t *testing.T, workers int) repository.Interface {
	t.Helper()
	dir := t.TempDir()
	listener, err := net.Listen("unix", filepath.Join(dir, "shared"))
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	identity.RegisterIdentityServer(server, poolTestPlugin{})
	t.Cleanup(server.Stop)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("serve plugin: %v", err)
		}
	}()
	repo := newPluginRepository(workers)
	t.Cleanup(repo.Close)
	if _, err := repo.RegisterUnixSocketPluginsInPath(dir); err != nil {
		t.Fatal(err)
	}
	return repo
}

// Keep each client open until release, as the reconcilers do while processing.
// A held client requires exactly one slot, even if the plugin name is repeated.
func holdPlugin(t *testing.T, repo repository.Interface, timeout time.Duration) (func(), error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	client, err := cnpgiClient.WithPlugins(ctx, repo, "shared", "shared")
	if err != nil {
		return nil, err
	}
	release := sync.OnceFunc(func() { client.Close(context.Background()) })
	t.Cleanup(release)
	return release, nil
}

func TestClusterAndBackupPool(t *testing.T) {
	const workers = 10
	const deadline = 5 * time.Second
	repo := poolTestRepository(t, workers)

	// Establish a control with all Cluster workers holding a client.
	var releaseCluster func()
	for i := 1; i <= workers; i++ {
		release, err := holdPlugin(t, repo, deadline)
		if err != nil {
			t.Fatalf("cluster-only control, client %d: %v", i, err)
		}
		releaseCluster = release
	}
	t.Log("control: 10 Cluster clients held")
	releaseCluster()

	// Replace one Cluster with a Backup. The tenth Cluster must still fit.
	releaseBackup, err := holdPlugin(t, repo, deadline)
	if err != nil {
		t.Fatalf("holding Backup alongside 9 Cluster clients: %v", err)
	}
	start := time.Now()
	_, clusterErr := holdPlugin(t, repo, deadline)
	elapsed := time.Since(start)
	t.Logf("1 Backup + 9 Cluster held, tenth Cluster: elapsed=%s err=%v", elapsed, clusterErr)
	if clusterErr == nil {
		// A twelfth client exceeds the combined worker limit.
		if _, err := holdPlugin(t, repo, 250*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected a bounded pool with 11 clients held, got %v", err)
		}
		t.Log("12th client reached its context deadline")
	}

	releaseBackup()
	if _, err := holdPlugin(t, repo, deadline); err != nil {
		t.Fatalf("could not reuse Backup slot: %v", err)
	}
	t.Log("released Backup slot was reused")
	if clusterErr != nil {
		t.Fatalf("tenth Cluster with Backup held: %v", clusterErr)
	}
}
