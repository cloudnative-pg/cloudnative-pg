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

// Package walrestore implement the walrestore command
package walrestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cloudnative-pg/cnpg-i/pkg/wal"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/stringset"
	"github.com/spf13/cobra"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	pluginClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/repository"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/client/local"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
)

var (
	// ErrWALNotFound is returned when the requested WAL file must not be
	// restored
	ErrWALNotFound = errors.New("WAL not found")

	// ErrNoBackupConfigured is returned when no backup is configured
	ErrNoBackupConfigured = errors.New("backup not configured")

	// ErrNativeBarmanCloudRemoved is returned when the cluster asks to restore
	// the WAL files with the native Barman Cloud support, which has been
	// removed
	ErrNativeBarmanCloudRemoved = errors.New(
		"native Barman Cloud support has been removed in CloudNativePG 1.32.0: " +
			"WAL files are not restored until the cluster is migrated to the Barman Cloud Plugin")
)

const (
	// SpoolDirectory is the directory where we spool the WAL files that
	// were pre-archived in parallel
	SpoolDirectory = postgres.ScratchDataDirectory + "/wal-restore-spool"
)

// NewCmd creates a new cobra command
func NewCmd() *cobra.Command {
	var podName string
	var pgData string
	var rewindMode bool

	cmd := cobra.Command{
		Use:           "wal-restore [name]",
		SilenceErrors: true,
		Args:          cobra.ExactArgs(2),
		RunE: func(cobraCmd *cobra.Command, args []string) error {
			// TODO: The command is triggered by PG, resulting in the loss of stdout logs.
			// TODO: We need to implement a logpipe to prevent this.
			contextLog := log.WithName("wal-restore")
			ctx := log.IntoContext(cobraCmd.Context(), contextLog)
			err := run(ctx, pgData, podName, rewindMode, args)
			if err == nil {
				return nil
			}

			switch {
			case errors.Is(err, ErrWALNotFound):
				// Nothing to log here. The failure has already been logged.
			case errors.Is(err, ErrNoBackupConfigured):
				contextLog.Debug("tried restoring WALs, but no backup was configured")
			case errors.Is(err, ErrForcedRestoreFailure):
				// Already logged. Skip the pause below, so that PostgreSQL tries
				// streaming right away
				return err
			default:
				contextLog.Info("wal-restore command failed", "error", err)
			}

			contextLog.Debug("There was an error in the previous wal-restore command. Waiting 100 ms before retrying.")
			time.Sleep(100 * time.Millisecond)
			return err
		},
	}

	cmd.Flags().StringVar(&podName, "pod-name", os.Getenv("POD_NAME"), "The name of the "+
		"current pod in k8s")
	cmd.Flags().StringVar(&pgData, "pg-data", os.Getenv("PGDATA"), "The PGDATA to be used")
	cmd.Flags().BoolVar(&rewindMode, "rewind", false, "Set when the restore is executed on behalf "+
		"of pg_rewind: disables WAL prefetching and the end-of-wal-stream flag machinery")

	return &cmd
}

func run(ctx context.Context, pgData string, podName string, rewindMode bool, args []string) error {
	contextLog := log.FromContext(ctx)
	walName := args[0]
	destinationPath := args[1]

	var cluster *apiv1.Cluster
	var err error

	cacheClient := local.NewClient().Cache()
	cluster, err = cacheClient.GetCluster()
	if err != nil {
		return fmt.Errorf("failed to get cluster: %w", err)
	}

	// Validate timeline history files before any restore attempt (plugin or in-tree)
	// to ensure replicas don't download future timeline history files
	if err := validateTimelineHistoryFile(ctx, walName, cluster, podName); err != nil {
		return err
	}

	// Before any plugin is called, so that every plugin gets this behavior
	if err := checkStreamingRetry(ctx, cluster, podName, pgData, walName, rewindMode); err != nil {
		return err
	}

	walFound, err := restoreWALViaPlugins(ctx, cluster, walName, pgData, destinationPath, rewindMode)
	if err != nil {
		// With the current implementation, this happens when both of the following conditions are met:
		//
		// 1. At least one CNPG-i plugin that implements the WAL service is present.
		// 2. No plugin can restore the WAL file because:
		//   a) The requested WAL could not be found
		//   b) The plugin failed in the restoration process.
		//
		// When this happens, `walFound` is false and the WAL file is not available.
		contextLog.Trace("could not restore WAL via plugins", "wal", walName, "error", err)
	}
	if walFound {
		// This happens only if a CNPG-i plugin was able to restore
		// the requested WAL.
		return nil
	}

	// The native Barman Cloud support has been removed: when no plugin
	// restored it, the WAL file is not available.
	if isNativeBarmanCloudRequested(cluster, podName) {
		return ErrNativeBarmanCloudRemoved
	}

	contextLog.Trace("Skipping WAL restore, there is no backup configuration",
		"walName", walName,
		"currentPrimary", cluster.Status.CurrentPrimary,
		"targetPrimary", cluster.Status.TargetPrimary,
	)
	return ErrNoBackupConfigured
}

// isNativeBarmanCloudRequested tells if the cluster definition asks this
// instance to restore the WAL files through the native Barman Cloud support
func isNativeBarmanCloudRequested(cluster *apiv1.Cluster, podName string) bool {
	// The designated primary of a replica cluster restores from its source
	if cluster.IsReplica() && cluster.Status.CurrentPrimary == podName {
		externalCluster, found := cluster.ExternalCluster(cluster.Spec.ReplicaCluster.Source)
		return found && externalCluster.BarmanObjectStore != nil && externalCluster.PluginConfiguration == nil
	}

	return cluster.Spec.Backup != nil && cluster.Spec.Backup.BarmanObjectStore != nil
}

// restoreWALViaPlugins requests every capable plugin to restore the passed
// WAL file, and returns an error if every plugin failed. It will not return
// an error if there's no plugin capable of WAL archiving too
func restoreWALViaPlugins(
	ctx context.Context,
	cluster *apiv1.Cluster,
	walName string,
	pgData string,
	destinationPathName string,
	rewindMode bool,
) (bool, error) {
	contextLogger := log.FromContext(ctx)

	plugins := repository.New()
	defer plugins.Close()

	enabledPluginNames := apiv1.GetPluginConfigurationEnabledPluginNames(cluster.Spec.Plugins)
	enabledPluginNames = append(
		enabledPluginNames,
		apiv1.GetExternalClustersEnabledPluginNames(cluster.Spec.ExternalClusters)...,
	)
	enabledPluginNamesSet := stringset.From(enabledPluginNames)
	client, err := pluginClient.NewClient(ctx, enabledPluginNamesSet)
	if err != nil {
		contextLogger.Error(err, "Error while loading required plugins")
		return false, err
	}
	defer client.Close(ctx)

	mode := wal.WALRestoreRequest_MODE_RECOVERY
	if rewindMode {
		mode = wal.WALRestoreRequest_MODE_REWIND
	}

	return client.RestoreWAL(ctx, cluster, walName, postgres.BuildWALPath(pgData, destinationPathName), mode)
}

// isStreamingAvailable checks if this pod can replicate via streaming connection
func isStreamingAvailable(cluster *apiv1.Cluster, podName string) bool {
	if cluster == nil {
		return false
	}

	// Easy case take 1: we are helping PostgreSQL to create the first
	// instance of a Cluster. No streaming connection is possible.
	if cluster.Status.CurrentPrimary == "" {
		return false
	}

	// Easy case take 2: If this pod is a replica, the streaming is always
	// available
	if cluster.Status.CurrentPrimary != podName {
		return true
	}

	// Designated primary in a replica cluster: return true if the external cluster has streaming connection
	if cluster.IsReplica() {
		externalCluster, found := cluster.ExternalCluster(cluster.Spec.ReplicaCluster.Source)

		// This is a configuration error
		if !found {
			return false
		}

		return externalCluster.ConnectionParameters != nil
	}

	// Primary, we do not replicate from nobody
	return false
}

// validateTimelineHistoryFile prevents replicas from downloading timeline history files
// for timelines ahead of the cluster's current timeline. Primaries can download any timeline.
func validateTimelineHistoryFile(ctx context.Context, walName string, cluster *apiv1.Cluster, podName string) error {
	contextLog := log.FromContext(ctx)

	if !strings.HasSuffix(walName, ".history") {
		return nil
	}

	fileTimeline, err := postgres.ParseTimelineFromHistoryFilename(walName)
	if err != nil {
		contextLog.Warning("Could not parse timeline from history filename",
			"walName", walName,
			"error", err)
		return nil
	}

	if cluster.Status.CurrentPrimary == podName || cluster.Status.TargetPrimary == podName {
		contextLog.Trace("Allowing timeline history file download for primary",
			"walName", walName,
			"fileTimeline", fileTimeline,
			"isPrimary", true)
		return nil
	}

	clusterTimeline := cluster.Status.TimelineID

	// clusterTimeline == 0 means no primary has promoted yet and TimelineID has
	// never been written to the cluster status, as happens during bootstrap
	// recovery from an external archive. The split-brain scenario this guard
	// protects against requires an active primary, which cannot exist while
	// TimelineID is unset, so allowing all history files here is safe.
	if clusterTimeline == 0 {
		contextLog.Trace("Allowing timeline history file: cluster timeline not yet established",
			"walName", walName,
			"fileTimeline", fileTimeline)
		return nil
	}

	if fileTimeline > clusterTimeline {
		contextLog.Warning("Refusing to restore future timeline history file",
			"walName", walName,
			"fileTimeline", fileTimeline,
			"clusterTimeline", clusterTimeline)

		return ErrWALNotFound
	}

	contextLog.Trace("Allowing timeline history file download for replica",
		"walName", walName,
		"fileTimeline", fileTimeline,
		"clusterTimeline", clusterTimeline)

	return nil
}
