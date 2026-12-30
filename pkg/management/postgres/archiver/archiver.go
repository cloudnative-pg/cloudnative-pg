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

package archiver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"

	"github.com/cloudnative-pg/machinery/pkg/fileutils"
	walUtils "github.com/cloudnative-pg/machinery/pkg/fileutils/wals"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/stringset"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	pluginClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/repository"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/constants"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// errSwitchoverInProgress is raised when there is a switchover in progress
// and the new primary have not completed the promotion
var errSwitchoverInProgress = fmt.Errorf("switchover in progress, refusing archiving")

// ErrNativeBarmanCloudRemoved is raised when the cluster asks to archive WAL
// files with the native Barman Cloud support, which is not supported.
var ErrNativeBarmanCloudRemoved = errors.New(
	"native Barman Cloud support has been removed in CloudNativePG 1.32.0: " +
		"WAL files are not archived until the cluster is migrated to the Barman Cloud Plugin")

// errStandbySignalCheck is raised when the archiver cannot determine whether
// the instance is running as a standby by checking the standby.signal file
var errStandbySignalCheck = fmt.Errorf("failed to check standby.signal")

// ErrMissingWALArchiverPlugin is raised when we try to archive a WAL
// file with a CNPG-i plugin whose socket does not exist.
type ErrMissingWALArchiverPlugin struct {
	// PluginName is the name of the plugin that is missing
	PluginName string
}

// Error implements the error interface
func (e ErrMissingWALArchiverPlugin) Error() string {
	return fmt.Sprintf("wal archive plugin is not available: %s", e.PluginName)
}

// ArchiveAllReadyWALs ensures that all WAL files that are in the "ready"
// queue have been archived.
// This is used to ensure that a former primary will archive the WAL files in
// its queue even in case of an unclean shutdown.
func ArchiveAllReadyWALs(
	ctx context.Context,
	cluster *apiv1.Cluster,
	pgData string,
) error {
	contextLog := log.FromContext(ctx)

	noWALLeft := errors.New("no wal files to archive")

	iterator := func() error {
		walList := walUtils.GatherReadyWALFiles(
			ctx, walUtils.GatherReadyWALFilesConfig{
				MaxResults: math.MaxInt32 - 1,
				PgDataPath: pgData,
			},
		)

		if len(walList.Ready) > 0 {
			contextLog.Info(
				"Detected ready WAL files in a former primary, triggering WAL archiving",
				"readyWALCount", len(walList.Ready),
			)
			contextLog.Debug(
				"List of ready WALs",
				"readyWALs", walList.Ready,
			)
		}

		for _, wal := range walList.ReadyItemsToSlice() {
			if err := internalRun(ctx, pgData, cluster, wal); err != nil {
				return err
			}

			if err := walList.MarkAsDone(ctx, wal); err != nil {
				return err
			}
		}

		if !walList.HasMoreResults {
			return noWALLeft
		}

		return nil
	}

	for {
		if err := iterator(); err != nil {
			if errors.Is(err, noWALLeft) {
				return nil
			}
			return err
		}
	}
}

// Run implements the WAL archiving process given the current cluster definition
// and the current Pod Name. It returns true when this instance is not in charge
// of archiving and the WAL file was therefore skipped on purpose.
//
// PostgreSQL may run the archive_command on every instance (archive_mode is
// "always"), so deciding whether the WAL file has to be shipped is up to us.
func Run(
	ctx context.Context,
	podName, pgData string,
	cluster *apiv1.Cluster,
	walName string,
) (skipped bool, err error) {
	if cluster.IsReplica() {
		return runForReplicaCluster(ctx, podName, pgData, cluster, walName)
	}
	return runForPrimaryCluster(ctx, podName, pgData, cluster, walName)
}

// runForReplicaCluster implements WAL archiving for replica clusters.
// Only the designated primary (CurrentPrimary or TargetPrimary) archives
// WAL files; every other instance skips silently.
func runForReplicaCluster(
	ctx context.Context,
	podName, pgData string,
	cluster *apiv1.Cluster,
	walName string,
) (skipped bool, err error) {
	if podName != cluster.Status.CurrentPrimary && podName != cluster.Status.TargetPrimary {
		log.FromContext(ctx).Debug("WAL archiving on a replica cluster, "+
			"but this node is not the target primary nor the current one. "+
			"Skipping WAL archiving",
			"walName", walName,
			"currentPrimary", cluster.Status.CurrentPrimary,
			"targetPrimary", cluster.Status.TargetPrimary,
		)
		return true, nil
	}

	return false, internalRun(ctx, pgData, cluster, walName)
}

// runForPrimaryCluster implements WAL archiving for primary clusters:
// the current primary archives, standbys skip silently, and a former primary
// that is not yet a standby keeps its WAL files in the ready queue.
func runForPrimaryCluster(
	ctx context.Context,
	podName, pgData string,
	cluster *apiv1.Cluster,
	walName string,
) (skipped bool, err error) {
	if cluster.Status.CurrentPrimary == podName {
		return false, internalRun(ctx, pgData, cluster, walName)
	}

	isStandby, err := fileutils.FileExists(filepath.Join(pgData, "standby.signal"))
	if err != nil {
		return false, fmt.Errorf("%w: %w", errStandbySignalCheck, err)
	}
	if isStandby {
		log.FromContext(ctx).Debug("WAL archiving on a standby, skipping", "walName", walName)
		return true, nil
	}

	log.FromContext(ctx).Info("Refusing to archive WAL when there is a switchover in progress",
		"currentPrimary", cluster.Status.CurrentPrimary,
		"targetPrimary", cluster.Status.TargetPrimary,
		"podName", podName)
	return false, errSwitchoverInProgress
}

func internalRun(
	ctx context.Context,
	pgData string,
	cluster *apiv1.Cluster,
	walName string,
) error {
	// We allow plugins to archive WALs even if there is no plugin
	// directly enabled by the user, to retain compatibility with
	// the old API.
	if err := archiveWALViaPlugins(ctx, cluster, pgData, walName); err != nil {
		return err
	}

	// If the used chosen a plugin to do WAL archiving, we don't
	// trigger the legacy archiving process.
	if cluster.GetEnabledWALArchivePluginName() != "" {
		return nil
	}

	// The native Barman Cloud support is not available. The archiving must
	// fail for a cluster still asking for it, otherwise PostgreSQL would
	// recycle WAL files that have never been archived.
	if cluster.Spec.Backup != nil && cluster.Spec.Backup.BarmanObjectStore != nil {
		return ErrNativeBarmanCloudRemoved
	}

	return nil
}

// archiveWALViaPlugins requests the plugin marked with `isWALArchiver` to
// archive the passed WAL file, and returns an error if it fails to do so.
// No other plugin is asked to archive, even when it is able to.
// It will not return an error if no plugin is marked as the WAL archiver
func archiveWALViaPlugins(
	ctx context.Context,
	cluster *apiv1.Cluster,
	pgData string,
	walName string,
) error {
	contextLogger := log.FromContext(ctx)

	enabledArchiverPluginName := cluster.GetEnabledWALArchivePluginName()
	if enabledArchiverPluginName == "" {
		return nil
	}

	plugins := repository.New()
	defer plugins.Close()

	// Only the plugin marked as the WAL archiver is loaded: no other
	// plugin must be asked to archive, even if it is able to
	client, err := pluginClient.NewClient(ctx, stringset.From([]string{enabledArchiverPluginName}))
	if err != nil {
		contextLogger.Error(err, "Error while loading required plugins")
		return err
	}
	defer client.Close(ctx)

	if !client.HasPlugin(enabledArchiverPluginName) {
		return ErrMissingWALArchiverPlugin{
			PluginName: enabledArchiverPluginName,
		}
	}

	// The marker file is ours to manage (created after bootstrap, removed
	// once the first WAL archives), so we resolve the full decision here
	// rather than asking the plugin to inspect it too.
	checkEmptyWalArchive := shouldCheckEmptyWalArchive(ctx, cluster, pgData)

	return client.ArchiveWAL(ctx, cluster, postgres.BuildWALPath(pgData, walName), checkEmptyWalArchive)
}

// shouldCheckEmptyWalArchive combines the Cluster's annotation with the
// first-archive marker file to decide whether the WAL archive destination
// should be verified before this upload.
func shouldCheckEmptyWalArchive(ctx context.Context, cluster *apiv1.Cluster, pgData string) bool {
	return utils.IsEmptyWalArchiveCheckEnabled(&cluster.ObjectMeta) && isCheckWalArchiveFlagFilePresent(ctx, pgData)
}

// isCheckWalArchiveFlagFilePresent returns true if the file CheckEmptyWalArchiveFile is present in the PGDATA directory
func isCheckWalArchiveFlagFilePresent(ctx context.Context, pgDataDirectory string) bool {
	contextLogger := log.FromContext(ctx)
	filePath := filepath.Join(pgDataDirectory, constants.CheckEmptyWalArchiveFile)

	exists, err := fileutils.FileExists(filePath)
	if err != nil {
		contextLogger.Error(err, "error while checking for the existence of the CheckEmptyWalArchiveFile")
	}
	// If the check empty wal archive file doesn't exist this it's a no-op
	if !exists {
		contextLogger.Debug("WAL check flag file not found, skipping check")
		return false
	}

	return exists
}
