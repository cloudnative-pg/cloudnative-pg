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
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/cloudnative-pg/machinery/pkg/envmap"
	"github.com/cloudnative-pg/machinery/pkg/execlog"
	"github.com/cloudnative-pg/machinery/pkg/fileutils"
	"github.com/cloudnative-pg/machinery/pkg/fileutils/compatibility"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/atomic"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/concurrency"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/logpipe"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/pool"
	postgresutils "github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/utils"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/replicaclusterswitch/conditions"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils/extensions"

	// this is needed to correctly open the sql connection with the pgx driver
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	pgCtlName         = "pg_ctl"
	pgRewindName      = "pg_rewind"
	pgBaseBackupName  = "pg_basebackup"
	pgIsReady         = "pg_isready"
	pgCtlTimeout      = "40000000" // greater than one year in seconds, big enough to simulate an infinite timeout
	pgControlDataName = "pg_controldata"

	pqPingOk         = 0 // server is accepting connections
	pqPingReject     = 1 // server is alive but rejecting connections
	pqPingNoResponse = 2 // could not establish connection
	pgPingNoAttempt  = 3 // connection not attempted (bad params)
)

// GetPostgresExecutableName returns the name of the PostgreSQL executable
func GetPostgresExecutableName() string {
	if name := os.Getenv("POSTGRES_NAME"); name != "" {
		return name
	}

	return "postgres"
}

// shutdownMode represent a way to request the postmaster shutdown
type shutdownMode string

const (
	// shutdownModeSmart waits for all active clients to disconnect and any online backup to finish.
	// If the server is in hot standby, recovery and streaming replication will be terminated once
	// all clients have disconnected.
	shutdownModeSmart = "smart"

	// shutdownModeFast does not wait for clients to disconnect and will terminate an online
	// backup in progress.
	shutdownModeFast = "fast"

	// shutdownModeImmediate aborts all server processes immediately, without a clean shutdown.
	shutdownModeImmediate = "immediate"
)

// pgControlFileBackupExtension is the extension used to back up the pg_control file
const pgControlFileBackupExtension = ".old"

// shutdownOptions is the configuration of a shutdown request to PostgreSQL
type shutdownOptions struct {
	// Mode is the method we require for the shutdown
	Mode shutdownMode

	// Wait is true whether we want to wait for the shutdown to complete
	Wait bool

	// Timeout is the maximum number of seconds to wait for the shutdown to complete
	// Used only if Wait is true. Defaulted by PostgreSQL to 60 seconds.
	Timeout *int32

	// SkipCheckpoint skips the CHECKPOINT that precedes a non-immediate shutdown
	SkipCheckpoint bool
}

// defaultShutdownOptions are the default shutdown options. That is:
// 1. use the "fast" mode
// 2. wait for the operation to succeed
// 3. without setting any explicit timeout (defaulted by PostgreSQL to 60 seconds)
var defaultShutdownOptions = shutdownOptions{
	Mode:    shutdownModeFast,
	Wait:    true,
	Timeout: nil,
}

var (
	// ErrPgRejectingConnection postgres is alive, but rejecting connections
	ErrPgRejectingConnection = fmt.Errorf("server is alive but rejecting connections")

	// ErrNoConnectionEstablished no response was received from postgres
	ErrNoConnectionEstablished = fmt.Errorf("could not establish connection")

	// ErrNoFreeWALSpace is returned when there isn't enough disk space
	// available to store at least two WAL files.
	ErrNoFreeWALSpace = errors.New("no free disk space for WALs")

	// ErrExitAfterLiftingFence is returned when the fence was lifted on a former
	// primary, and the instance manager has to exit instead of starting PostgreSQL
	ErrExitAfterLiftingFence = errors.New("the fence was lifted on a former primary, the instance manager has to exit")
)

// Instance represent a PostgreSQL instance to be executed
// in the current environment
type Instance struct {
	// The data directory
	PgData string

	// The socket directory
	SocketDirectory string

	// The environment variables that will be used to start the instance
	Env []string

	// Command line options to pass to the postgres process, see the
	// '-c' option of pg_ctl for an useful example
	StartupOptions []string

	// Pool of DB connections pointing to every used database
	pool *pool.ConnectionPool

	// Pool of DB connections for the metrics exporter (connects as cnpg_metrics_exporter)
	initializeMetricsPool sync.Once
	metricsPool           *pool.ConnectionPool

	// Pool of DB connections pointing to primary instance
	initializePrimaryPool sync.Once
	primaryPool           *pool.ConnectionPool

	// The namespace of the k8s object representing this cluster
	namespace string

	// The name of the Pod where the controller is executing
	podName string

	// The name of the cluster this instance belongs in
	clusterName string

	// The sha256 of the config. It is computed on the config string, before
	// adding the PostgreSQL CNPGConfigSha256 parameter
	ConfigSha256 string

	// pgVersion is the PostgreSQL version
	pgVersion *semver.Version

	// instanceCommandChan is a channel for requesting actions on the instance
	instanceCommandChan chan InstanceCommand

	// SessionID is a unique identifier generated at instance manager startup.
	// This ID changes on every instance manager restart, including reboots that don't
	// change the container ID. Used to detect if the instance manager was restarted
	// during long-running operations like backups.
	SessionID string

	// InstanceManagerIsUpgrading tells if there is an instance manager upgrade in process
	InstanceManagerIsUpgrading atomic.Bool

	// PgRewindIsRunning tells if there is a `pg_rewind` process running
	PgRewindIsRunning bool

	// logPipesReady becomes satisfied once the log-destination FIFOs are ready.
	logPipesReady concurrency.MultipleExecuted

	// postmaster is the postmaster the lifecycle manager is running, or nil
	// when there is none.
	postmaster atomic.Pointer[postmasterProcess]

	// startedPostmaster is the process that Run started or found last
	startedPostmaster atomic.Pointer[os.Process]

	// liftMu serializes clearing the fence with a fence seen again, which
	// revokes every earlier lift. fenceGen counts the fences seen, lastLift is
	// the last fence lift request, receivedLift the one the lifecycle received
	liftMu       sync.Mutex
	fenceGen     uint64
	lastLift     *FenceLift
	receivedLift *FenceLift

	// canCheckReadiness specifies whether the instance can start being checked for readiness
	// Is set to true before the instance is run and to false once it exits,
	// it's used by the readiness probe to know whether it should be short-circuited
	canCheckReadiness atomic.Bool

	// mightBeUnavailable specifies whether we expect the instance to be down
	mightBeUnavailable atomic.Bool

	// fenced specifies whether fencing is on for the instance
	// fenced entails mightBeUnavailable ( entails as in logical consequence)
	fenced atomic.Bool

	// immediateShutdownUnresponsive is set when an immediate shutdown ran out
	// its timeout with PostgreSQL still running. The liveness probe reads it.
	// It never clears: the Pod has to be killed and recreated.
	immediateShutdownUnresponsive atomic.Bool

	// slotsReplicatorChan is used to send replication slot configuration to the slot replicator
	slotsReplicatorChan chan *apiv1.ReplicationSlotsConfiguration

	// roleSynchronizerChan is used to send managed role configuration to the role synchronizer
	roleSynchronizerChan chan *apiv1.ManagedConfiguration

	// tablespaceSynchronizerChan is used to send tablespace configuration to the tablespace synchronizer
	tablespaceSynchronizerChan chan map[string]apiv1.TablespaceConfiguration

	// MetricsPortTLS enables TLS on the port used to publish metrics over HTTP/HTTPS
	MetricsPortTLS bool

	serverCertificateHandler serverCertificateHandler

	// cluster is the cached cluster this instance belongs to.
	// Access via GetClusterOrDefault() which returns an empty cluster if nil.
	// It is read from HTTP handler goroutines (e.g. the remote webserver
	// authentication middleware) while being written by the reconciliation loop,
	// so access is synchronized through an atomic pointer.
	cluster atomic.Pointer[apiv1.Cluster]

	// systemID caches the pg_control system identifier, which never changes
	systemID      string
	systemIDMutex sync.Mutex
}

type serverCertificateHandler struct {
	operationInProgress sync.Mutex

	// ServerCertificate is the certificate we use to serve https connections
	ServerCertificate *tls.Certificate
}

// GetServerCertificate returns the server certificate for the instance
func (instance *Instance) GetServerCertificate() *tls.Certificate {
	instance.serverCertificateHandler.operationInProgress.Lock()
	defer instance.serverCertificateHandler.operationInProgress.Unlock()

	return instance.serverCertificateHandler.ServerCertificate
}

// SetServerCertificate sets the server certificate for the instance
func (instance *Instance) SetServerCertificate(cert *tls.Certificate) {
	instance.serverCertificateHandler.operationInProgress.Lock()
	defer instance.serverCertificateHandler.operationInProgress.Unlock()

	instance.serverCertificateHandler.ServerCertificate = cert
}

// SetPostgreSQLAutoConfWritable allows or deny writes to the
// `postgresql.auto.conf` file in PGDATA
func (instance *Instance) SetPostgreSQLAutoConfWritable(writeable bool) error {
	autoConfFileName := path.Join(instance.PgData, "postgresql.auto.conf")

	mode := fs.FileMode(0o600)
	if !writeable {
		mode = 0o400
	}
	return os.Chmod(autoConfFileName, mode)
}

// IsReady runs PgIsReady
func (instance *Instance) IsReady() error {
	return PgIsReady()
}

// IsFenced checks whether the instance is marked as fenced
func (instance *Instance) IsFenced() bool {
	return instance.fenced.Load()
}

// CanCheckReadiness checks whether the instance should be checked for readiness
func (instance *Instance) CanCheckReadiness() bool {
	return instance.canCheckReadiness.Load()
}

// MightBeUnavailable checks whether we expect the instance to be down
func (instance *Instance) MightBeUnavailable() bool {
	return instance.mightBeUnavailable.Load()
}

// SetFencing marks whether the instance is fenced, if enabling, marks also any down to be tolerated
func (instance *Instance) SetFencing(enabled bool) {
	instance.fenced.Store(enabled)
	if enabled {
		instance.SetMightBeUnavailable(true)
	}
}

// SetPostmasterPID records the PID of the running postmaster, or zero when it
// has exited.
func (instance *Instance) SetPostmasterPID(pid int) {
	if pid <= 0 {
		instance.postmaster.Store(nil)
		return
	}
	postmaster := &postmasterProcess{pid: pid}
	if started := instance.startedPostmaster.Load(); started != nil && started.Pid == pid {
		postmaster.process = started
	}
	instance.postmaster.Store(postmaster)
}

// GetPostmasterPID returns the PID of the running postmaster, or zero when
// there is none.
func (instance *Instance) GetPostmasterPID() int {
	if postmaster := instance.postmaster.Load(); postmaster != nil {
		return postmaster.pid
	}
	return 0
}

// postmasterProcess is a postmaster that the lifecycle manager started
type postmasterProcess struct {
	pid int
	// process is the handle of the started process, nil when unknown. On
	// Linux it signals this process only, also when its PID is used again.
	process *os.Process
}

// InterruptPostmaster requests a fast shutdown of the postmaster through its
// process handle. A postmaster without a known handle is not signaled.
func (instance *Instance) InterruptPostmaster() error {
	postmaster := instance.postmaster.Load()
	if postmaster == nil || postmaster.process == nil {
		return errors.New("no handle of the postmaster process")
	}
	return signalPostmaster(postmaster.process)
}

// SetCanCheckReadiness marks whether the instance should be checked for readiness
func (instance *Instance) SetCanCheckReadiness(enabled bool) {
	instance.canCheckReadiness.Store(enabled)
}

// SetLogPipesReadyCondition records the conditions that indicate when the log-destination
// FIFOs are ready.
func (instance *Instance) SetLogPipesReadyCondition(conditions concurrency.MultipleExecuted) {
	instance.logPipesReady = conditions
}

// WaitForLogPipesReady waits until the log-destination FIFOs are ready.
func (instance *Instance) WaitForLogPipesReady() {
	instance.logPipesReady.Wait()
}

// GetClusterOrDefault returns the cached cluster, or an empty cluster if not set.
// The empty cluster provides safe defaults via getter methods.
func (instance *Instance) GetClusterOrDefault() *apiv1.Cluster {
	if cluster := instance.cluster.Load(); cluster != nil {
		return cluster
	}
	return &apiv1.Cluster{}
}

// SetCluster updates the cached cluster for use outside the reconciliation
// cycle when the API client is not available
func (instance *Instance) SetCluster(cluster *apiv1.Cluster) {
	instance.cluster.Store(cluster)
}

// RequiresDesignatedPrimaryTransition checks if this instance is a primary
// that needs to become a designated primary in a replica cluster
func (instance *Instance) RequiresDesignatedPrimaryTransition() bool {
	cluster := instance.GetClusterOrDefault()

	if !cluster.IsReplica() {
		return false
	}

	if !conditions.IsDesignatedPrimaryTransitionRequested(cluster) {
		return false
	}

	if !instance.IsFenced() && !instance.MightBeUnavailable() {
		return false
	}

	// Check if this pod was the primary before the transition started.
	// We use CurrentPrimary instead of IsPrimary() because IsPrimary()
	// checks for the absence of standby.signal, which gets created during
	// the transition by RefreshReplicaConfiguration(). Using CurrentPrimary
	// keeps the sentinel true throughout the transition, allowing retries
	// if the status update fails due to optimistic locking conflicts.
	return cluster.Status.CurrentPrimary == instance.GetPodName()
}

// CheckHasDiskSpaceForWAL checks if we have enough disk space to store two WAL files,
// and returns true if we have free disk space for 2 WAL segments, false otherwise
func (instance *Instance) CheckHasDiskSpaceForWAL(ctx context.Context) (bool, error) {
	pgControlDataString, err := instance.GetPgControldata()
	if err != nil {
		return false, fmt.Errorf("while running pg_controldata to detect WAL segment size: %w", err)
	}

	pgControlData := utils.ParsePgControldataOutput(pgControlDataString)
	walSegmentSize, err := pgControlData.GetBytesPerWALSegment()
	if err != nil {
		return false, err
	}

	walDirectory := path.Join(instance.PgData, pgWalDirectory)
	return fileutils.NewDiskProbe(walDirectory).HasStorageAvailable(ctx, walSegmentSize)
}

// SetMightBeUnavailable marks whether the instance being down should be tolerated
func (instance *Instance) SetMightBeUnavailable(enabled bool) {
	instance.mightBeUnavailable.Store(enabled)
}

// ConfigureSlotReplicator sends the configuration to the slot replicator
func (instance *Instance) ConfigureSlotReplicator(config *apiv1.ReplicationSlotsConfiguration) {
	go func() {
		instance.slotsReplicatorChan <- config
	}()
}

// SlotReplicatorChan returns the communication channel to the slot replicator
func (instance *Instance) SlotReplicatorChan() <-chan *apiv1.ReplicationSlotsConfiguration {
	return instance.slotsReplicatorChan
}

// TriggerRoleSynchronizer sends the configuration to the role synchronizer
func (instance *Instance) TriggerRoleSynchronizer(config *apiv1.ManagedConfiguration) {
	go func() {
		instance.roleSynchronizerChan <- config
	}()
}

// RoleSynchronizerChan returns the communication channel to the role synchronizer
func (instance *Instance) RoleSynchronizerChan() <-chan *apiv1.ManagedConfiguration {
	return instance.roleSynchronizerChan
}

// TriggerTablespaceSynchronizer sends the configuration to the tablespace synchronizer
func (instance *Instance) TriggerTablespaceSynchronizer(config map[string]apiv1.TablespaceConfiguration) {
	go func() {
		instance.tablespaceSynchronizerChan <- config
	}()
}

// TablespaceSynchronizerChan returns the communication channel to the tablespace synchronizer
func (instance *Instance) TablespaceSynchronizerChan() <-chan map[string]apiv1.TablespaceConfiguration {
	return instance.tablespaceSynchronizerChan
}

// VerifyPgDataCoherence checks the PGDATA is correctly configured in terms
// of file rights and users
func (instance *Instance) VerifyPgDataCoherence(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)

	contextLogger.Debug("Checking PGDATA coherence")

	if err := fileutils.EnsurePgDataPerms(instance.PgData); err != nil {
		return err
	}

	// creates a bare pg_ident.conf that only grants local access
	_, err := instance.RefreshPGIdent(ctx, nil)
	return err
}

// InstanceCommand are commands for the goroutine managing postgres
type InstanceCommand string

const (
	// restartSmartFast means the instance has to be restarted by first issuing
	// a smart shutdown and in case it doesn't work, a fast shutdown
	restartSmartFast InstanceCommand = "RestartSmartFast"

	// fenceOn means the instance has to be restarted by first issuing
	// a smart shutdown and in case it doesn't work, a fast shutdown
	fenceOn InstanceCommand = "FenceOn"

	// fenceOff means the instance has to be restarted by first issuing
	// a smart shutdown and in case it doesn't work, a fast shutdown
	fenceOff InstanceCommand = "FenceOff"

	// shutDownFastImmediate means the instance has to be shut down by first
	// issuing a fast shut down and in case of errors an immediate one
	shutDownFastImmediate InstanceCommand = "ShutDownFastImmediate"

	// shutDownImmediate means the instance has to be shut down by
	// skipping straight to an immediate shutdown, with no checkpoint
	// and no fast-shutdown attempt beforehand
	shutDownImmediate InstanceCommand = "ShutDownImmediate"

	// shutDownStepDown means the instance has to be shut down as in
	// TryShuttingDownStepDown
	shutDownStepDown InstanceCommand = "ShutDownStepDown"
)

// NewInstance creates a new Instance object setting the defaults
func NewInstance() *Instance {
	return &Instance{
		SocketDirectory:            postgres.SocketDirectory,
		instanceCommandChan:        make(chan InstanceCommand),
		slotsReplicatorChan:        make(chan *apiv1.ReplicationSlotsConfiguration),
		roleSynchronizerChan:       make(chan *apiv1.ManagedConfiguration),
		tablespaceSynchronizerChan: make(chan map[string]apiv1.TablespaceConfiguration),
		SessionID:                  string(uuid.NewUUID()),
	}
}

// WithNamespace specifies the namespace for this Instance
func (instance *Instance) WithNamespace(namespace string) *Instance {
	instance.namespace = namespace
	return instance
}

// WithPodName specifies the pod name for this Instance
func (instance *Instance) WithPodName(podName string) *Instance {
	instance.podName = podName
	return instance
}

// WithClusterName specifies the name of the cluster this Instance belongs to
func (instance *Instance) WithClusterName(clusterName string) *Instance {
	instance.clusterName = clusterName
	return instance
}

// RetryUntilServerAvailable is the default retry configuration that is used
// to wait for a successful connection to a certain server
var RetryUntilServerAvailable = wait.Backoff{
	Duration: 5 * time.Second,
	// Steps is declared as an "int", so we are capping
	// to int32 to support ARM-based 32 bit architectures
	Steps: math.MaxInt32,
}

// GetSocketDir gets the name of the directory that will contain
// the Unix socket for the PostgreSQL server. This is detected using
// the PGHOST environment variable or using a default
func GetSocketDir() string {
	socketDir := os.Getenv("PGHOST")
	if socketDir == "" {
		socketDir = postgres.SocketDirectory
	}

	return socketDir
}

// GetServerPort gets the port where the postmaster will be listening
// using the environment variable or, when empty, the default one
func GetServerPort() int {
	pgPort := os.Getenv("PGPORT")
	if pgPort == "" {
		return postgres.ServerPort
	}

	result, err := strconv.Atoi(pgPort)
	if err != nil {
		log.Info("Wrong port number inside the process environment variables",
			"PGPORT", pgPort)
		return postgres.ServerPort
	}

	return result
}

// Startup starts up a PostgreSQL instance and wait for the instance to be
// started
func (instance *Instance) Startup() error {
	socketDir := GetSocketDir()
	if err := fileutils.EnsureDirectoryExists(socketDir); err != nil {
		return fmt.Errorf("while creating socket directory: %w", err)
	}

	options := []string{
		"start",
		"-w",
		"-D", instance.PgData,
		"-o", fmt.Sprintf("-c port=%v -c unix_socket_directories=%v", GetServerPort(), socketDir),
		"-t " + pgCtlTimeout,
	}

	// Add postgres server command line options
	for _, opt := range instance.StartupOptions {
		options = append(options, "-o", "-c "+opt)
	}

	log.Info("Starting up instance", "pgdata", instance.PgData, "options", options)

	// We need to make sure that the permissions are the right ones
	// in some systems they may be messed up even if we fix them before
	if err := fileutils.EnsurePgDataPerms(instance.PgData); err != nil {
		return err
	}

	pgCtlCmd := exec.Command(pgCtlName, options...) // #nosec
	pgCtlCmd.Env = instance.buildPostgresEnv()
	err := execlog.RunStreaming(pgCtlCmd, pgCtlName)
	if err != nil {
		return fmt.Errorf("error starting PostgreSQL instance: %w", err)
	}

	return nil
}

// ShutdownConnections tears down database connections
func (instance *Instance) ShutdownConnections() {
	if instance.pool != nil {
		instance.pool.ShutdownConnections()
	}
	if instance.metricsPool != nil {
		instance.metricsPool.ShutdownConnections()
	}
	if instance.primaryPool != nil {
		instance.primaryPool.ShutdownConnections()
	}
}

// Shutdown stops a PostgreSQL instance that was previously started with Startup.
// Before shutting down, it attempts to execute a CHECKPOINT, unless
// options.SkipCheckpoint is set.
// The function returns an error if PostgreSQL remains running after the shutdown request.
func (instance *Instance) Shutdown(ctx context.Context, options shutdownOptions) error {
	contextLogger := log.FromContext(ctx)

	// check instance status
	if !instance.isStatusRunning() {
		return errInstanceNotRunning
	}

	if !options.SkipCheckpoint {
		instance.tryCheckpointBeforeShutdown(ctx, options.Mode)
	}
	instance.ShutdownConnections()

	pgCtlOptions := []string{
		"-D",
		instance.PgData,
		"-m",
		string(options.Mode),
		"stop",
	}

	if options.Wait {
		pgCtlOptions = append(pgCtlOptions, "-w")
	} else {
		pgCtlOptions = append(pgCtlOptions, "-W")
	}

	if options.Timeout != nil {
		pgCtlOptions = append(pgCtlOptions, "-t", fmt.Sprintf("%v", *options.Timeout))
	}

	contextLogger.Info("Shutting down instance",
		"pgdata", instance.PgData,
		"mode", options.Mode,
		"timeout", options.Timeout,
		"pgCtlOptions", pgCtlOptions,
	)

	pgCtlCmd := exec.Command(pgCtlName, pgCtlOptions...) // #nosec
	err := execlog.RunStreaming(pgCtlCmd, pgCtlName)
	if err != nil {
		return fmt.Errorf("error stopping PostgreSQL instance: %w", err)
	}

	return nil
}

// TryShuttingDownSmartFast first attempts to shut down the instance using the "smart" mode,
// which is preceded by a CHECKPOINT. If this fails or the specified timeout expires,
// it issues an "fast" shutdown request and waits for completion.
func (instance *Instance) TryShuttingDownSmartFast(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)

	var err error

	cluster := instance.GetClusterOrDefault()
	smartTimeout := cluster.GetSmartShutdownTimeout()
	maxStopDelay := cluster.GetMaxStopDelay()
	if maxStopDelay <= smartTimeout {
		contextLogger.Warning("Ignoring maxStopDelay <= smartShutdownTimeout",
			"smartShutdownTimeout", smartTimeout,
			"maxStopDelay", maxStopDelay,
		)
		smartTimeout = 0
	}

	if smartTimeout > 0 {
		contextLogger.Info("Requesting smart shutdown of the PostgreSQL instance")
		err = instance.Shutdown(
			ctx,
			shutdownOptions{
				Mode:    shutdownModeSmart,
				Wait:    true,
				Timeout: &smartTimeout,
			},
		)
		if err != nil {
			contextLogger.Warning("Error while handling the smart shutdown request", "err", err)
		}
	}

	if err != nil || smartTimeout == 0 {
		contextLogger.Info("Requesting fast shutdown of the PostgreSQL instance")
		err = instance.Shutdown(ctx,
			shutdownOptions{
				Mode: shutdownModeFast,
				Wait: true,
				// Without an explicit timeout pg_ctl would fall back to its own implicit 60
				// seconds, give up, and let us exit while PostgreSQL is still shutting down.
				// stopDelay is the Pod's termination grace period, so waiting for it leaves
				// the decision to terminate to the kubelet.
				Timeout: &maxStopDelay,
			},
		)
	}
	if err != nil {
		contextLogger.Error(err, "Error while shutting down the PostgreSQL instance")
		return err
	}

	contextLogger.Info("PostgreSQL instance shut down")
	return nil
}

// TryShuttingDownFastImmediate first attempts to shut down the instance using the "fast" mode,
// which is preceded by a CHECKPOINT. If this fails or the specified timeout expires,
// it issues an "immediate" shutdown request and waits for completion.
// Note: an immediate shutdown may lead to data loss.
func (instance *Instance) TryShuttingDownFastImmediate(ctx context.Context) error {
	return instance.tryShuttingDownFastImmediate(ctx, instance.GetClusterOrDefault().GetMaxSwitchoverDelay(), false)
}

// TryShuttingDownStepDown is TryShuttingDownFastImmediate for a primary that
// has to stop before a replica can take over its primary lease: the fast
// attempt gets one lease retry period, which is the room left before the lease
// monitor forces the stop, and no CHECKPOINT runs first, so that the primary
// stops accepting writes at once.
func (instance *Instance) TryShuttingDownStepDown(ctx context.Context) error {
	if instance.IsImmediateShutdownUnresponsive() {
		return errors.New("PostgreSQL was already found unresponsive to an immediate shutdown, not retrying")
	}

	retryPeriod := instance.GetClusterOrDefault().GetPrimaryLeaseRetryPeriod()
	return instance.tryShuttingDownFastImmediate(ctx, int32(retryPeriod.Seconds()), true)
}

func (instance *Instance) tryShuttingDownFastImmediate(
	ctx context.Context,
	fastTimeout int32,
	skipCheckpoint bool,
) error {
	contextLogger := log.FromContext(ctx)

	contextLogger.Info("Requesting fast shutdown of the PostgreSQL instance")
	err := instance.Shutdown(
		ctx,
		shutdownOptions{
			Mode:           shutdownModeFast,
			Wait:           true,
			Timeout:        &fastTimeout,
			SkipCheckpoint: skipCheckpoint,
		},
	)
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		contextLogger.Info("Graceful shutdown failed. Issuing immediate shutdown",
			"exitCode", exitError.ExitCode())
		immediateShutdownTimeout := instance.GetClusterOrDefault().GetImmediateShutdownTimeout()
		err = instance.Shutdown(ctx,
			shutdownOptions{
				Mode:    shutdownModeImmediate,
				Wait:    true,
				Timeout: &immediateShutdownTimeout,
			},
		)
		instance.checkImmediateShutdownUnresponsive(ctx, err)
	}
	return err
}

// TryShuttingDownImmediate skips straight to an "immediate" shutdown request, with no
// checkpoint and no "fast" attempt beforehand.
// This is meant for a former primary whose PostgreSQL is unreachable: the checkpoint needs
// a working connection we don't have, and a postmaster that stopped answering pg_isready is
// not expected to complete the graceful shutdown that "fast" asks for.
// Note: an immediate shutdown may lead to data loss.
func (instance *Instance) TryShuttingDownImmediate(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)

	// Another attempt would only keep the lifecycle manager from the kubelet's
	// termination signal for one more timeout.
	if instance.IsImmediateShutdownUnresponsive() {
		return errors.New("PostgreSQL was already found unresponsive to an immediate shutdown, not retrying")
	}

	contextLogger.Info("Requesting immediate shutdown of the PostgreSQL instance")
	immediateShutdownTimeout := instance.GetClusterOrDefault().GetImmediateShutdownTimeout()
	err := instance.Shutdown(
		ctx,
		shutdownOptions{
			Mode:    shutdownModeImmediate,
			Wait:    true,
			Timeout: &immediateShutdownTimeout,
		},
	)
	instance.checkImmediateShutdownUnresponsive(ctx, err)
	return err
}

// checkImmediateShutdownUnresponsive is called after an immediate-mode Shutdown attempt. If that
// attempt failed and PostgreSQL is still running, its configured timeout ran out without
// PostgreSQL honoring the shutdown request (e.g. a backend or the postmaster stuck in an
// uninterruptible state, or stopped via SIGSTOP): mark the instance as unresponsive so the
// liveness probe can report it. If shutdownErr is nil, or the instance is no longer running,
// this was a slow-but-successful stop (or an unrelated failure), not the condition we track.
func (instance *Instance) checkImmediateShutdownUnresponsive(ctx context.Context, shutdownErr error) {
	if shutdownErr == nil {
		return
	}
	if instance.isStatusRunning() {
		log.FromContext(ctx).Error(shutdownErr,
			"PostgreSQL did not honor the immediate shutdown request within its timeout, "+
				"marking the instance as unresponsive")
		instance.immediateShutdownUnresponsive.Store(true)
	}
}

// IsImmediateShutdownUnresponsive reports whether PostgreSQL failed to stop within its configured
// timeout after an immediate shutdown request. It never clears once set: the appropriate recovery
// at that point is for the Pod to be killed and recreated, not for the instance manager to retry.
func (instance *Instance) IsImmediateShutdownUnresponsive() bool {
	return instance.immediateShutdownUnresponsive.Load()
}

// isStatusRunning reports whether PostgreSQL is running: pg_ctl status must
// succeed, and the PID file must not name a live process that is not PostgreSQL
func (instance *Instance) isStatusRunning() bool {
	options := []string{
		"-D",
		instance.PgData,
		"status",
	}

	pgCtlCmd := exec.Command(pgCtlName, options...) // #nosec
	if err := execlog.RunBuffering(pgCtlCmd, pgCtlName); err != nil {
		return false
	}

	return !instance.pidFileNamesForeignProcess()
}

// Reload makes a certain active instance reload the configuration
func (instance *Instance) Reload(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)

	options := []string{
		"-D",
		instance.PgData,
		"reload",
	}

	contextLogger.Info(
		"Requesting configuration reload",
		"pgdata", instance.PgData,
		"pgCtlOptions", options)

	// Need to reload certificates if they changed
	if instance.primaryPool != nil {
		instance.primaryPool.ShutdownConnections()
	}

	pgCtlCmd := exec.Command(pgCtlName, options...) // #nosec
	err := execlog.RunStreaming(pgCtlCmd, pgCtlName)
	if err != nil {
		return fmt.Errorf("error requesting configuration reload: %w", err)
	}

	return nil
}

// Run this instance returning an OS process needed
// to control the instance execution
func (instance *Instance) Run() (*execlog.StreamingCmd, error) {
	process, err := instance.CheckForExistingPostmaster(GetPostgresExecutableName())
	if err != nil {
		return nil, err
	}

	// We have already a postmaster running, let's use this
	//
	// NOTE: following this path the instance manager has no way
	// to reattach the process stdout/stderr. This should not do
	// any harm because PostgreSQL stops writing on stdout/stderr
	// when the logging collector starts.
	if process != nil {
		// Found through its PID file, not started here: its handle is not
		// known to be this postmaster, so it is not signaled through one
		instance.startedPostmaster.Store(nil)
		return execlog.StreamingCmdFromProcess(process), nil
	}

	// We don't have a postmaster running and we need to create
	// one.

	socketDir := GetSocketDir()
	if err := fileutils.EnsureDirectoryExists(socketDir); err != nil {
		return nil, fmt.Errorf("while creating socket directory: %w", err)
	}

	options := []string{
		"-D", instance.PgData,
	}

	// We need to make sure that the permissions are the right ones
	// in some systems they may be messed up even if we fix them before
	if err := fileutils.EnsurePgDataPerms(instance.PgData); err != nil {
		return nil, err
	}

	postgresCmd := exec.Command(GetPostgresExecutableName(), options...) // #nosec
	postgresCmd.Env = instance.buildPostgresEnv()
	compatibility.AddInstanceRunCommands(postgresCmd)

	streamingCmd, err := execlog.RunStreamingNoWait(postgresCmd, GetPostgresExecutableName())
	if err != nil {
		return nil, err
	}
	instance.startedPostmaster.Store(postgresCmd.Process)

	return streamingCmd, nil
}

// buildPostgresEnv builds the environment variables that should be used by PostgreSQL
// to run the main process, taking care of adding any path that is needed for extensions.
func (instance *Instance) buildPostgresEnv() []string {
	env := instance.Env
	if env == nil {
		env = os.Environ()
	}
	envMap, _ := envmap.Parse(env)
	envMap["PG_OOM_ADJUST_FILE"] = "/proc/self/oom_score_adj"
	envMap["PG_OOM_ADJUST_VALUE"] = "0"

	cluster := instance.GetClusterOrDefault()
	if cluster.Status.PGDataImageInfo == nil {
		return envMap.StringSlice()
	}

	// Append extension-provided paths after any existing entries, then merge
	// custom Env from extensions. Guard against empty paths to avoid creating
	// an empty LD_LIBRARY_PATH (glibc treats that as "search cwd").
	exts := cluster.Status.PGDataImageInfo.Extensions
	if paths := extensions.CollectLibraryPaths(exts, postgres.ExtensionsBaseDirectory); len(paths) > 0 {
		envMap["LD_LIBRARY_PATH"] = extensions.AppendPaths(envMap["LD_LIBRARY_PATH"], paths)
	}
	if paths := extensions.CollectBinPaths(exts, postgres.ExtensionsBaseDirectory); len(paths) > 0 {
		envMap["PATH"] = extensions.AppendPaths(envMap["PATH"], paths)
	}
	extensions.SetEnvVars(exts, envMap, postgres.ExtensionsBaseDirectory)

	return envMap.StringSlice()
}

// WithActiveInstance execute the internal function while this
// PostgreSQL instance is running
func (instance *Instance) WithActiveInstance(inner func() error) error {
	// Start all log pipe readers so the FIFOs are created before postgres or other
	// components (e.g. the archive/restore command implementation) try to write logs.
	// Without these readers nothing calls Mkfifo on the log paths, the writers fall
	// back to creating regular files, and their log output is silently lost.
	ctx, ctxCancel := context.WithCancel(context.Background())

	// Each pipe logs its exit as Start returns, which the exited condition
	// doesn't wait for. Wait for Start too, so that the record is written
	// before the caller stops the log export
	var pipes sync.WaitGroup
	pipes.Add(3)

	csvPipe := logpipe.NewLogPipe()
	go func() {
		defer pipes.Done()
		if err := csvPipe.Start(ctx); err != nil {
			log.Info("csv log pipe encountered an error", "err", err)
		}
	}()

	rawPipe := logpipe.NewRawLineLogPipe(
		filepath.Join(postgres.LogPath, postgres.LogFileName),
		logpipe.LoggingCollectorRecordName,
	)
	go func() {
		defer pipes.Done()
		if err := rawPipe.Start(ctx); err != nil {
			log.Info("raw log pipe encountered an error", "err", err)
		}
	}()

	jsonPipe := logpipe.NewJSONLineLogPipe(
		filepath.Join(postgres.LogPath, postgres.LogFileName+".json"),
	)
	go func() {
		defer pipes.Done()
		if err := jsonPipe.Start(ctx); err != nil {
			log.Info("json log pipe encountered an error", "err", err)
		}
	}()

	defer func() {
		ctxCancel()
		pipes.Wait()
		csvPipe.GetExitedCondition().Wait()
		rawPipe.GetExitedCondition().Wait()
		jsonPipe.GetExitedCondition().Wait()
	}()

	// Wait for every reader to have its FIFO created here.
	// To avoid the archive/restore command win the race and create
	// a regular file at the log path first.
	concurrency.MultipleExecuted{
		csvPipe.GetInitializedCondition(),
		rawPipe.GetInitializedCondition(),
		jsonPipe.GetInitializedCondition(),
	}.Wait()

	err := instance.Startup()
	if err != nil {
		return fmt.Errorf("while activating instance: %w", err)
	}

	defer func() {
		if err := instance.Shutdown(ctx, defaultShutdownOptions); err != nil {
			log.Info("Error while deactivating instance", "err", err)
		}
	}()

	return inner()
}

// GetSuperUserDB gets a connection to the "postgres" database on this instance
func (instance *Instance) GetSuperUserDB() (*sql.DB, error) {
	return instance.ConnectionPool().Connection("postgres")
}

// GetMetricsDB gets a connection to the named database authenticated as cnpg_metrics_exporter.
func (instance *Instance) GetMetricsDB(dbname string) (*sql.DB, error) {
	return instance.metricsConnectionPool().Connection(dbname)
}

// PostgreSQL SQLSTATE for "invalid authorization specification" (Class 28).
// See https://www.postgresql.org/docs/current/errcodes-appendix.html
const sqlstateInvalidAuth = "28000"

// EnrichMetricsConnError wraps a database error with a recovery hint when
// it indicates the cnpg_metrics_exporter role is missing. It deliberately
// matches the role-not-found case only (SQLSTATE 28000 with the canonical
// "role <name> does not exist" message) to avoid misleading users when
// SQLSTATE 28000 surfaces from other auth-time failures (peer ident
// misconfiguration, password mismatch, etc.).
func EnrichMetricsConnError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) &&
		pgErr.Code == sqlstateInvalidAuth &&
		strings.Contains(pgErr.Message, apiv1.MetricsExporterUserName) &&
		strings.Contains(pgErr.Message, "does not exist") {
		return fmt.Errorf(
			"metrics exporter cannot connect: PostgreSQL role %q not found in the database; "+
				"see the troubleshooting documentation for recovery steps: %w",
			apiv1.MetricsExporterUserName, err,
		)
	}
	return err
}

// GetTemplateDB gets a connection to the "template1" database on this instance
func (instance *Instance) GetTemplateDB() (*sql.DB, error) {
	return instance.ConnectionPool().Connection("template1")
}

// GetPgVersion queries the postgres instance to know the current version, parses it and memoize it for future uses
func (instance *Instance) GetPgVersion() (semver.Version, error) {
	// Better not to recompute what we already have
	if instance.pgVersion != nil {
		return *instance.pgVersion, nil
	}

	db, err := instance.GetSuperUserDB()
	if err != nil {
		return semver.Version{}, err
	}

	parsedVersion, err := postgresutils.GetPgVersion(db)
	if err != nil {
		return semver.Version{}, err
	}
	instance.pgVersion = parsedVersion
	return *parsedVersion, nil
}

// ConnectionPool gets or initializes the connection pool for this instance
func (instance *Instance) ConnectionPool() pool.Pooler {
	const applicationName = "cnpg-instance-manager"
	if instance.pool == nil {
		socketDir := GetSocketDir()
		// A stuck postmaster accepts connections but never answers; every query opens one.
		dsn := fmt.Sprintf(
			"host=%s port=%v user=%v sslmode=disable application_name=%v connect_timeout=5",
			socketDir,
			GetServerPort(),
			"postgres",
			applicationName,
		)

		instance.pool = pool.NewPostgresqlConnectionPool(dsn)
	}

	return instance.pool
}

// metricsConnectionPool gets or initializes the connection pool used by the metrics exporter.
func (instance *Instance) metricsConnectionPool() pool.Pooler {
	instance.initializeMetricsPool.Do(func() {
		socketDir := GetSocketDir()
		dsn := fmt.Sprintf(
			"host=%s port=%v user=%v sslmode=disable application_name=%v connect_timeout=5",
			socketDir,
			GetServerPort(),
			apiv1.MetricsExporterUserName,
			apiv1.MetricsExporterUserName,
		)
		instance.metricsPool = pool.NewPostgresqlConnectionPool(dsn)
	})
	return instance.metricsPool
}

// PrimaryConnectionPool gets or initializes the primary connection pool for this instance
func (instance *Instance) PrimaryConnectionPool() *pool.ConnectionPool {
	instance.initializePrimaryPool.Do(func() {
		instance.primaryPool = pool.NewPostgresqlConnectionPool(instance.GetPrimaryConnInfo())
	})

	return instance.primaryPool
}

// IsPrimary check if the data directory belongs to a primary server or to a
// secondary one by looking for a "standby.signal" file inside the data
// directory. IMPORTANT: this method also works when the instance is not
// started up
func (instance *Instance) IsPrimary() (bool, error) {
	result, err := fileutils.FileExists(filepath.Join(instance.PgData, "standby.signal"))
	if err != nil {
		return false, err
	}
	if result {
		return false, nil
	}

	result, err = fileutils.FileExists(filepath.Join(instance.PgData, "recovery.conf"))
	if err != nil {
		return false, err
	}
	if result {
		return false, nil
	}

	return true, nil
}

// Demote demotes an existing PostgreSQL instance
func (instance *Instance) Demote(ctx context.Context, cluster *apiv1.Cluster) error {
	contextLogger := log.FromContext(ctx)

	contextLogger.Info("Demoting instance", "pgpdata", instance.PgData)
	slotName := cluster.GetSlotNameFromInstanceName(instance.GetPodName())
	_, err := UpdateReplicaConfiguration(instance.PgData, instance.GetPrimaryConnInfo(), slotName)
	return err
}

// WaitForPrimaryAvailable waits until we can connect to the primary
func (instance *Instance) WaitForPrimaryAvailable(ctx context.Context) error {
	primaryConnInfo := instance.GetPrimaryConnInfo() + " connect_timeout=5"

	log.Info("Waiting for the new primary to be available",
		"primaryConnInfo", primaryConnInfo)

	db, err := pool.NewDBConnection(primaryConnInfo, pool.ConnectionProfilePostgresql)
	if err != nil {
		return err
	}
	defer func() {
		_ = db.Close()
	}()

	return waitForConnectionAvailable(ctx, db)
}

// WaitForSuperuserConnectionAvailable waits until we can connect to this
// instance using the superuser account
func (instance *Instance) WaitForSuperuserConnectionAvailable(ctx context.Context) error {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return err
	}

	return waitForConnectionAvailable(ctx, db)
}

// waitForConnectionAvailable waits until we can connect to the passed
// sql.DB connection
func waitForConnectionAvailable(ctx context.Context, db *sql.DB) error {
	contextLogger := log.FromContext(ctx)
	errorIsRetryable := func(err error) bool {
		if ctx.Err() != nil {
			return false
		}
		return err != nil
	}

	return retry.OnError(RetryUntilServerAvailable, errorIsRetryable, func() error {
		err := db.PingContext(ctx)
		if err != nil {
			contextLogger.Info("DB not available, will retry", "err", err)
		}
		return err
	})
}

// waitUntilConfigShaMatches waits until the configuration is correctly set
func (instance *Instance) waitUntilConfigShaMatches() error {
	errorIsRetryable := func(err error) bool {
		return err != nil
	}
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return err
	}

	return retry.OnError(retry.DefaultRetry, errorIsRetryable, func() error {
		var sha string
		// Read the loaded hash exactly like GetStatus does in probes.go, so
		// this wait and the reported status agree on when a reload landed.
		// A configuration without the hash yields '' and keeps retrying.
		row := db.QueryRow(
			"SELECT COALESCE(current_setting($1, true), '')",
			postgres.CNPGConfigSha256)
		err = row.Scan(&sha)
		if err != nil {
			return err
		}
		if sha != instance.ConfigSha256 {
			return fmt.Errorf("configuration not yet matching: got %s, wanted %s", sha, instance.ConfigSha256)
		}
		return nil
	})
}

// WaitForConfigReload returns the postgresqlStatus and any error encountered
func (instance *Instance) WaitForConfigReload(ctx context.Context) (*postgres.PostgresqlStatus, error) {
	// This function could also be called while the server is being
	// started up, so we are not sure that the server is really active.
	// Let's wait for that.
	if instance.ConfigSha256 == "" {
		return nil, nil
	}

	err := instance.WaitForSuperuserConnectionAvailable(ctx)
	if err != nil {
		return nil, fmt.Errorf("while applying new configuration: %w", err)
	}

	err = instance.waitUntilConfigShaMatches()
	if err != nil {
		return nil, fmt.Errorf("while waiting for new configuration to be reloaded: %w", err)
	}

	status, err := instance.GetStatus()
	if err != nil {
		return nil, fmt.Errorf("while applying new configuration: %w", err)
	}

	if status.MightBeUnavailableMaskedError != "" {
		return nil, fmt.Errorf(
			"while applying new configuration encountered an error masked by mightBeUnavailable: %s",
			status.MightBeUnavailableMaskedError,
		)
	}

	return status, nil
}

// GetSynchronousReplicationMetadata reads the current PostgreSQL configuration
// and extracts the parameters that were used to compute the synchronous_standby_names
// GUC.
//
// It returns (nil, nil) when the parameter is empty or was never set, as with
// "preferred" data durability and no healthy replica. SHOW would fail there,
// so we use current_setting with missing_ok.
func (instance *Instance) GetSynchronousReplicationMetadata(
	ctx context.Context,
) (*postgres.SynchronousStandbyNamesConfig, error) {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return nil, err
	}

	return querySynchronousReplicationMetadata(
		ctx, db, "SELECT COALESCE(current_setting($1, true), '')")
}

// GetSynchronousReplicationMetadataInFiles is like
// GetSynchronousReplicationMetadata, but it reads the configuration files
// instead of the configuration in force: it returns what the next reload
// will apply.
func (instance *Instance) GetSynchronousReplicationMetadataInFiles(
	ctx context.Context,
) (*postgres.SynchronousStandbyNamesConfig, error) {
	db, err := instance.GetSuperUserDB()
	if err != nil {
		return nil, err
	}

	return querySynchronousReplicationMetadata(
		ctx,
		db,
		"SELECT COALESCE((SELECT setting FROM pg_catalog.pg_file_settings WHERE name = $1 AND applied), '')")
}

// querySynchronousReplicationMetadata decodes the synchronous replication
// metadata returned by the passed query, whose only parameter is the name of
// the setting
func querySynchronousReplicationMetadata(
	ctx context.Context,
	db *sql.DB,
	query string,
) (*postgres.SynchronousStandbyNamesConfig, error) {
	var metadata string
	row := db.QueryRowContext(
		ctx,
		query,
		postgres.CNPGSynchronousStandbyNamesMetadata,
	)
	if err := row.Scan(&metadata); err != nil {
		return nil, err
	}

	if len(metadata) == 0 {
		return nil, nil
	}

	var result postgres.SynchronousStandbyNamesConfig
	if err := json.Unmarshal([]byte(metadata), &result); err != nil {
		return nil, fmt.Errorf("while decoding synchronous_standby_names metadata: %w", err)
	}

	return &result, nil
}

// waitForStreamingConnectionAvailable waits until we can connect to the passed
// sql.DB connection using streaming protocol
func waitForStreamingConnectionAvailable(ctx context.Context, db *sql.DB) error {
	contextLogger := log.FromContext(ctx)

	errorIsRetryable := func(err error) bool {
		return err != nil
	}

	return retry.OnError(RetryUntilServerAvailable, errorIsRetryable, func() error {
		result, err := db.Query("IDENTIFY_SYSTEM")
		if err != nil || result.Err() != nil {
			contextLogger.Info("DB not available, will retry", "err", err)
			return err
		}
		defer func() {
			innerErr := result.Close()
			if err == nil && innerErr != nil {
				err = innerErr
			}
		}()
		return err
	})
}

// managePgControlFileBackup ensures we have a useful pg_control file all the time
// even if pg_rewind fails for any possible reason.
// One of the possible situations is because of pg_rewind failures could end up
// in global/pg_control been replaced with a zero length file.
func (instance *Instance) managePgControlFileBackup() error {
	pgControlFilePath := filepath.Join(instance.PgData, "global", "pg_control")
	pgControlBackupFilePath := pgControlFilePath + pgControlFileBackupExtension

	pgControlSize, err := fileutils.GetFileSize(pgControlFilePath)
	if err != nil {
		return fmt.Errorf("while getting pg_control size: %w", err)
	}

	if pgControlSize != 0 {
		// We copy the current pg_control file into the pg_control.old as backup, even if we already know that
		// it was copy before, this could prevent any error in the future.
		err = fileutils.CopyFile(pgControlFilePath, pgControlBackupFilePath)
		if err != nil {
			return fmt.Errorf("while copying pg_control file for backup before pg_rewind: %w", err)
		}
		return os.Chmod(pgControlBackupFilePath, 0o600)
	}

	pgControlBackupExists, err := fileutils.FileExists(pgControlBackupFilePath)
	if err != nil {
		return fmt.Errorf("while checking for pg_control.old: %w", err)
	}

	// If the current pg_control file is zero-size and the pg_control.old file exist
	// we can copy the old pg_control file to the new one
	if pgControlBackupExists {
		err = fileutils.CopyFile(pgControlBackupFilePath, pgControlFilePath)
		if err != nil {
			return fmt.Errorf("while copying old pg_control to new pg_control: %w", err)
		}
		return os.Chmod(pgControlFilePath, 0o600)
	}

	return fmt.Errorf("pg_control file is zero and we don't have a pg_control.old")
}

// removePgControlFileBackup cleans up the pg_control backup after pg_rewind has successfully completed.
func (instance *Instance) removePgControlFileBackup() error {
	pgControlFilePath := filepath.Join(instance.PgData, "global", "pg_control")
	pgControlBackupFilePath := pgControlFilePath + pgControlFileBackupExtension

	err := os.Remove(pgControlBackupFilePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	return nil
}

// pgRewindRetry is the retry configuration for transient pg_rewind failures,
// such as a WAL segment whose restoration from the archive failed
var pgRewindRetry = wait.Backoff{
	Duration: 5 * time.Second,
	Factor:   2,
	Steps:    4,
}

// pgRewindShouldRetry retries every pg_rewind failure, not just a failed WAL
// restoration: pg_rewind doesn't expose a way to tell the two apart, so a
// permanent failure (e.g. a bad connection string) also gets retried before
// surfacing. The only thing that stops the retries is context cancellation.
func pgRewindShouldRetry(ctx context.Context, _ error) bool {
	return ctx.Err() == nil
}

// Rewind uses pg_rewind to align this data directory with the contents of the primary
// node, using the "--restore-target-wal" option to fetch from the WAL archive any
// segment that was already recycled locally
func (instance *Instance) Rewind(ctx context.Context) error {
	contextLogger := log.FromContext(ctx)

	// Signal the liveness probe that we are running pg_rewind before starting postgres
	instance.PgRewindIsRunning = true
	defer func() {
		instance.PgRewindIsRunning = false
	}()

	instance.LogPgControldata(ctx, "before pg_rewind")

	primaryConnInfo := instance.GetPrimaryConnInfo()
	options := make([]string, 0, 6)
	options = append(options,
		"-P",
		"--source-server", primaryConnInfo,
		"--target-pgdata", instance.PgData,
	)

	// make sure a rewind-mode restore_command is set in override.conf
	if _, err := configurePostgresOverrideConfFileForRewind(instance.PgData, primaryConnInfo); err != nil {
		return err
	}

	options = append(options, "--restore-target-wal")

	contextLogger.Info("Starting up pg_rewind",
		"pgdata", instance.PgData,
		"options", options)

	// pg_rewind is a single-pass tool: it invokes restore_command itself to fetch
	// the WAL it needs, but if one of those calls fails it aborts instead of
	// retrying, even for transient errors. It does not start copying anything
	// into the target data directory until it has collected every WAL segment
	// it needs (its only writes before that point come from the ordinary crash
	// recovery it runs on a target that was not shut down cleanly), so a run
	// aborted by a failed WAL restoration can be safely retried from scratch
	// here, reusing the segments that were already fetched. Retrying here
	// avoids handing a transient failure back to the reconciliation loop, whose
	// exponential backoff would keep the instance down for much longer.
	attempt := 0
	err := retry.OnError(pgRewindRetry, func(err error) bool {
		return pgRewindShouldRetry(ctx, err)
	}, func() error {
		attempt++

		// Runs on every attempt, not just the first: a failed pg_rewind is
		// exactly what can leave this needing repair before the next one.
		if err := instance.managePgControlFileBackup(); err != nil {
			return err
		}

		pgRewindCmd := exec.Command(pgRewindName, options...) // #nosec
		pgRewindCmd.Env = instance.buildPostgresEnv()
		if err := execlog.RunStreaming(pgRewindCmd, pgRewindName); err != nil {
			contextLogger.Error(err, "Failed to execute pg_rewind", "attempt", attempt, "options", options)
			return err
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("error executing pg_rewind: %w", err)
	}

	// Clean up the pg_control backup after pg_rewind has successfully completed
	err = instance.removePgControlFileBackup()
	if err != nil {
		return err
	}

	return nil
}

// PgIsReady gets the status from the pg_isready command
func PgIsReady() error {
	// We just use the environment variables we already have
	// to pass the connection parameters
	options := []string{
		"-U", "postgres",
		"-d", "postgres",
		"-q",
	}

	// Run `pg_isready` which returns 0 if everything is OK.
	// It returns 1 when PostgreSQL is not ready to accept
	// connections but, it is starting up (this is a valid
	// condition for example for a standby that is fetching
	// WAL files and trying to reach a consistent state).
	cmd := exec.Command(pgIsReady, options...) // #nosec G204
	err := cmd.Run()

	// Verify that `pg_isready` has been executed correctly.
	// We expect that `pg_isready` returns 0 (err == nil) or another
	// valid exit code such as 1 or 2
	var exitError *exec.ExitError
	if err == nil || errors.As(err, &exitError) {
		switch code := cmd.ProcessState.ExitCode(); code {
		case pqPingOk:
			return nil
		case pqPingReject:
			return ErrPgRejectingConnection
		case pqPingNoResponse:
			return ErrNoConnectionEstablished
		case pgPingNoAttempt:
			return fmt.Errorf("pg_isready usage error: %w", err)
		default:
			return fmt.Errorf("unknown exit code %d: %w", code, err)
		}
	}

	// `pg_isready` had an unexpected failure
	return fmt.Errorf("failure executing %s: %w", pgIsReady, err)
}

func (instance *Instance) buildPgControldataCommand() *exec.Cmd {
	return instance.buildPgControldataCommandContext(context.Background())
}

func (instance *Instance) buildPgControldataCommandContext(ctx context.Context) *exec.Cmd {
	pgControlDataCmd := exec.CommandContext(ctx, pgControlDataName)
	pgControlDataCmd.Env = os.Environ()
	// The callers parse the output by its English keys
	pgControlDataCmd.Env = append(pgControlDataCmd.Env, "PGDATA="+instance.PgData, "LC_ALL=C")

	return pgControlDataCmd
}

// LogPgControldata logs the content of PostgreSQL control data, for debugging and tracing
func (instance *Instance) LogPgControldata(ctx context.Context, reason string) {
	contextLogger := log.FromContext(ctx)

	contextLogger.Info("Extracting pg_controldata information", "reason", reason)

	pgControlDataCmd := instance.buildPgControldataCommand()
	err := execlog.RunBuffering(pgControlDataCmd, pgControlDataName)
	if err != nil {
		contextLogger.Error(err, "Error printing the control information of this PostgreSQL instance")
	}
}

// GetPgControldata returns the output of pg_controldata and any errors encountered
func (instance *Instance) GetPgControldata() (string, error) {
	pgControlDataCmd := instance.buildPgControldataCommand()
	out, err := pgControlDataCmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("while executing pg_controldata: %w", err)
	}

	return string(out), nil
}

// GetSystemID returns the system identifier from pg_control, or an empty
// string if it can't be read. It works while PostgreSQL is down.
func (instance *Instance) GetSystemID() string {
	instance.systemIDMutex.Lock()
	defer instance.systemIDMutex.Unlock()

	if instance.systemID != "" {
		return instance.systemID
	}

	pgControlData, err := instance.GetPgControldata()
	if err != nil {
		log.Debug("Cannot read the system ID from pg_control", "err", err)
		return ""
	}

	instance.systemID = utils.ParsePgControldataOutput(pgControlData).GetDatabaseSystemIdentifier()
	return instance.systemID
}

// GetInstanceCommandChan is the channel where the lifecycle manager will
// wait for the operations requested on the instance
func (instance *Instance) GetInstanceCommandChan() <-chan InstanceCommand {
	return instance.instanceCommandChan
}

// GetClusterName returns the name of the cluster where this instance belongs
func (instance *Instance) GetClusterName() string {
	return instance.clusterName
}

// GetPodName returns the name of the pod where this instance is running
func (instance *Instance) GetPodName() string {
	return instance.podName
}

// GetNamespaceName returns the name of the namespace where this instance is running
func (instance *Instance) GetNamespaceName() string {
	return instance.namespace
}

// GetArchitecture returns the runtime architecture
func (instance *Instance) GetArchitecture() string {
	return runtime.GOARCH
}

// RequestFastImmediateShutdown request the lifecycle manager to shut down
// PostgreSQL using the fast strategy and then the immediate strategy.
func (instance *Instance) RequestFastImmediateShutdown() {
	instance.instanceCommandChan <- shutDownFastImmediate
}

// TryRequestImmediateShutdown asks the lifecycle manager to run
// TryShuttingDownImmediate, without blocking. If the lifecycle manager's
// command loop isn't immediately ready to receive (e.g. because it is
// itself shutting PostgreSQL down), the request is dropped rather than
// waited on. It reports whether the request was actually delivered. The
// command channel is unbuffered and a send on it cannot be interrupted by
// a context cancellation, so a caller that must not be parked has no other
// way to ask.
func (instance *Instance) TryRequestImmediateShutdown() bool {
	select {
	case instance.instanceCommandChan <- shutDownImmediate:
		return true
	default:
		return false
	}
}

// TryRequestStepDownShutdown asks the lifecycle manager to run
// TryShuttingDownStepDown, without blocking, with the same drop-on-busy
// semantics as TryRequestImmediateShutdown.
func (instance *Instance) TryRequestStepDownShutdown() bool {
	select {
	case instance.instanceCommandChan <- shutDownStepDown:
		return true
	default:
		return false
	}
}

// RequestAndWaitRestartSmartFast requests the lifecycle manager to
// restart the postmaster, and wait for the postmaster to be restarted
func (instance *Instance) RequestAndWaitRestartSmartFast(ctx context.Context, timeout time.Duration) error {
	instance.SetMightBeUnavailable(true)
	defer instance.SetMightBeUnavailable(false)

	restartCtx, cancel := context.WithTimeoutCause(
		ctx,
		timeout,
		fmt.Errorf("timeout while restarting PostgreSQL"))
	defer cancel()

	now := time.Now()
	instance.requestRestartSmartFast()
	if err := instance.waitForInstanceRestarted(restartCtx, now); err != nil {
		return fmt.Errorf("while waiting for instance restart: %w", err)
	}

	return nil
}

// requestRestartSmartFast request the lifecycle manager to restart
// the postmaster
func (instance *Instance) requestRestartSmartFast() {
	instance.instanceCommandChan <- restartSmartFast
}

// RequestFencingOn request the lifecycle manager to shut down postgres and enable fencing
func (instance *Instance) RequestFencingOn(ctx context.Context) bool {
	// The lifecycle can have exited: the request must not outlive the reconcile
	select {
	case instance.instanceCommandChan <- fenceOn:
		return true
	case <-ctx.Done():
		return false
	}
}

// NewFenceLift records the fence generation for a request to lift the fence:
// a fence seen afterwards, even before the request is sent, revokes it
func (instance *Instance) NewFenceLift() *FenceLift {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	return &FenceLift{gen: instance.fenceGen}
}

// RequestAndWaitFencingOff will request to remove the fencing, with the given
// request or a new one when it is nil, and wait for the instance to be restarted
func (instance *Instance) RequestAndWaitFencingOff(ctx context.Context, timeout time.Duration, lift *FenceLift) error {
	if lift == nil {
		lift = instance.NewFenceLift()
	}
	liftFencing := func() error {
		ctxWithTimeout, cancel := context.WithTimeoutCause(
			ctx,
			timeout,
			fmt.Errorf("timeout while resuming PostgreSQL from fencing"),
		)
		defer func() {
			cancel()
			// While the fence is kept, as after a lift that was not delivered or
			// was revoked, a stopped PostgreSQL is still expected
			instance.liftMu.Lock()
			defer instance.liftMu.Unlock()
			lift.waitEnded = true
			if !instance.IsFenced() {
				instance.SetMightBeUnavailable(false)
			}
		}()
		now := time.Now()
		instance.requestFencingOff(ctxWithTimeout, lift)
		err := instance.waitForInstanceRestarted(ctxWithTimeout, now)
		if err != nil {
			return fmt.Errorf("while waiting for instance restart: %w", err)
		}

		return nil
	}

	// let PostgreSQL start up
	if err := liftFencing(); err != nil {
		return err
	}

	// sleep enough for the pod to be ready again, unless the wait is canceled
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * specs.ReadinessProbePeriod * time.Second):
	}

	return nil
}

// requestFencingOff request the lifecycle manager to remove the fencing and restart postgres if needed
func (instance *Instance) requestFencingOff(ctx context.Context, lift *FenceLift) {
	instance.liftMu.Lock()
	instance.lastLift = lift
	instance.liftMu.Unlock()
	// The lifecycle can exit after an earlier request without receiving this one
	select {
	case instance.instanceCommandChan <- fenceOff:
	case <-ctx.Done():
	}
}

// FenceLift is one request to lift the fence. Its fields are guarded by liftMu.
// It is created with NewFenceLift.
type FenceLift struct {
	// gen is the fence generation when the lift was requested: a fence seen
	// later revokes it
	gen uint64
	// waitEnded is set when the reconciler stopped waiting for the lift
	waitEnded bool
}

// takeLift records the lift request that the lifecycle received. The reconciler
// sends the next request only after the wait for this one ended.
func (instance *Instance) takeLift() {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	instance.receivedLift = instance.lastLift
}

// LiftRevoked reports if the received lift request was revoked by a fence set again
func (instance *Instance) LiftRevoked() bool {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	return instance.liftRevoked()
}

func (instance *Instance) liftRevoked() bool {
	return instance.receivedLift != nil && instance.receivedLift.gen != instance.fenceGen
}

// ObserveFence revokes every fence lift requested before: the reconciler saw
// the instance fenced in the Cluster
func (instance *Instance) ObserveFence() {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	instance.fenceGen++
}

// errInstanceNotRunning is returned by Shutdown when pg_ctl finds no server
var errInstanceNotRunning = errors.New("instance is not running")

// CommitFenceLift clears the fence, unless the received request that lifted it
// was revoked meanwhile by a fence set again. It reports if it cleared it.
func (instance *Instance) CommitFenceLift() bool {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	if instance.liftRevoked() {
		return false
	}
	instance.SetFencing(false)
	if instance.receivedLift != nil && instance.receivedLift.waitEnded {
		// Nothing will clear it later: the reconciler stopped waiting
		instance.SetMightBeUnavailable(false)
	}
	return true
}

// FenceAgainAfterCanceledLift revokes the last fence lift request and marks the
// instance fenced again. It reports true when the lift was already committed:
// the lifecycle must then be asked to stop PostgreSQL with RequestFencingOn.
func (instance *Instance) FenceAgainAfterCanceledLift() bool {
	instance.liftMu.Lock()
	defer instance.liftMu.Unlock()
	instance.fenceGen++
	if instance.IsFenced() {
		return false
	}
	instance.SetFencing(true)
	return true
}

// stopForFence stops PostgreSQL for a fence. A postmaster that has not written
// its PID file yet is invisible to pg_ctl: it is stopped through the PID that
// the lifecycle manager holds, with a fast shutdown.
// The PID file can also appear between two checks: the shutdown is then tried again.
func (instance *Instance) stopForFence(ctx context.Context) error {
	// No checkpoint first: the clients can write until the shutdown starts
	fastTimeout := instance.GetClusterOrDefault().GetMaxSwitchoverDelay()
	var err error
	for range 3 {
		if err = instance.tryShuttingDownFastImmediate(ctx, fastTimeout, true); err == nil {
			return nil
		}
		// Only a server that pg_ctl did not find is tried again
		if !errors.Is(err, errInstanceNotRunning) {
			break
		}
		pid := instance.GetPostmasterPID()
		if pid <= 0 {
			break
		}
		if !instance.isStatusRunning() {
			log.FromContext(ctx).Info("Stopping the postmaster of a fenced instance through its process", "pid", pid)
			sigErr := instance.InterruptPostmaster()
			if sigErr == nil {
				return nil
			}
			err = errors.Join(err, sigErr)
			break
		}
	}
	return fmt.Errorf("while shutting down the instance to fence it: %w", err)
}

// waitForInstanceRestarted waits until the instance reports being started
// after the given time
func (instance *Instance) waitForInstanceRestarted(ctx context.Context, after time.Time) error {
	// The wait between the attempts ends with the context, as by a fence set again
	var lastErr error
	err := wait.ExponentialBackoffWithContext(ctx, RetryUntilServerAvailable, func(ctx context.Context) (bool, error) {
		db, err := instance.GetSuperUserDB()
		if err != nil {
			lastErr = err
			return false, nil
		}
		var startTime time.Time
		if err := db.QueryRowContext(ctx, "SELECT pg_catalog.pg_postmaster_start_time()").Scan(&startTime); err != nil {
			lastErr = err
			return false, nil
		}
		if !startTime.After(after) {
			lastErr = fmt.Errorf("instance not yet restarted: %v <= %v", startTime, after)
			return false, nil
		}
		return true, nil
	})
	if err != nil && lastErr != nil {
		return fmt.Errorf("%w: %w", err, lastErr)
	}
	return err
}

// DropConnections drops all the connections of backend_type 'client backend'
func (instance *Instance) DropConnections() error {
	conn, err := instance.GetSuperUserDB()
	if err != nil {
		return err
	}

	if _, err := conn.Exec(
		`SELECT pg_catalog.pg_terminate_backend(pid)
			   FROM pg_catalog.pg_stat_activity
			   WHERE pid <> pg_backend_pid()
			     AND backend_type = 'client backend';`,
	); err != nil {
		return fmt.Errorf("while dropping connections: %w", err)
	}

	return nil
}

// GetPrimaryConnInfo returns the DSN to reach the primary
func (instance *Instance) GetPrimaryConnInfo() string {
	result := buildPrimaryConnInfo(instance.GetClusterName()+"-rw", instance.GetPodName()) + " dbname=postgres"

	standbyTCPUserTimeout := os.Getenv("CNPG_STANDBY_TCP_USER_TIMEOUT")
	if len(standbyTCPUserTimeout) == 0 {
		// Default to 5000ms (5 seconds) if not explicitly set
		standbyTCPUserTimeout = "5000"
	}

	result = fmt.Sprintf("%s tcp_user_timeout='%s'", result,
		strings.ReplaceAll(strings.ReplaceAll(standbyTCPUserTimeout, `\`, `\\`), `'`, `\'`))

	return result
}

// HandleInstanceCommandRequests execute a command requested by the reconciliation
// loop.
func (instance *Instance) HandleInstanceCommandRequests(
	ctx context.Context,
	req InstanceCommand,
) (restartNeeded bool, err error) {
	contextLogger := log.FromContext(ctx)

	if instance.IsFenced() {
		switch req {
		case fenceOff:
			instance.takeLift()
			if instance.mustExitAfterLiftingFence(ctx) {
				// Starting PostgreSQL would make this former primary a primary while
				// another instance is the target, writing WAL that the target does not
				// have. The next instance manager goes through the startup checks,
				// which wait for the switchover or failover and then demote it.
				contextLogger.Info("Fence lifting request received on a former primary, " +
					"exiting instead of starting PostgreSQL")
				return false, ErrExitAfterLiftingFence
			}
			// The instance manager is stopping: keep the fence and leave the
			// shutdown to the lifecycle, without starting PostgreSQL
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if !instance.CommitFenceLift() {
				contextLogger.Info("The fence lift was canceled, keeping the fence")
				return false, nil
			}
			contextLogger.Info("Fence lifting request received, will proceed with restarting the instance if needed")
			return true, nil
		case fenceOn:
			// A fence set again after its lift was committed: the fence is
			// already marked, stop what the lift may have started
			return false, instance.stopForFence(ctx)
		default:
			contextLogger.Warning("Received request while fencing, ignored", "req", req)
			return false, nil
		}
	}
	switch req {
	case fenceOn:
		contextLogger.Info("Fencing request received, will proceed shutting down the instance")
		instance.SetFencing(true)
		return false, instance.stopForFence(ctx)
	case restartSmartFast:
		return true, instance.TryShuttingDownSmartFast(ctx)
	case shutDownFastImmediate:
		if err := instance.TryShuttingDownFastImmediate(ctx); err != nil {
			contextLogger.Error(err, "error shutting down instance, proceeding")
		}
		return false, nil
	case shutDownImmediate:
		if err := instance.TryShuttingDownImmediate(ctx); err != nil {
			contextLogger.Error(err, "error shutting down instance, proceeding")
		}
		return false, nil
	case shutDownStepDown:
		if err := instance.TryShuttingDownStepDown(ctx); err != nil {
			contextLogger.Error(err, "error shutting down instance for the primary step-down, proceeding")
		}
		return false, nil
	default:
		return false, fmt.Errorf("unrecognized request: %s", req)
	}
}

// tryCheckpointBeforeShutdown attempts to issue a checkpoint before shutdown.
// This is skipped if the instance is not a primary or if an immediate shutdown is requested.
// This reduces shutdown time and subsequent promotion time for replicas, especially for systems with high
// checkpoint_timeout.
// All outcomes (success, failure, or skipped) are logged appropriately.
func (instance *Instance) tryCheckpointBeforeShutdown(ctx context.Context, mode shutdownMode) {
	contextLogger := log.FromContext(ctx).WithName("checkpoint_before_shutdown")
	contextLogger.Info("Attempting checkpoint before shutdown")

	if mode == shutdownModeImmediate {
		contextLogger.Info("Skipping checkpoint: immediate shutdown requested")
		return
	}

	isPrimary, err := instance.IsPrimary()
	if err != nil {
		contextLogger.Error(err, "Failed to determine instance role, skipping checkpoint")
		return
	}

	if !isPrimary {
		contextLogger.Info("Skipping checkpoint: instance is not primary")
		return
	}

	db, err := instance.GetSuperUserDB()
	if err != nil {
		contextLogger.Error(err, "Failed to get superuser DB connection, skipping checkpoint")
		return
	}

	contextLogger.Info("Executing CHECKPOINT command before shutdown")
	if _, err = db.ExecContext(ctx, "CHECKPOINT"); err != nil {
		contextLogger.Error(err, "Failed to execute CHECKPOINT command")
		return
	}

	contextLogger.Info("Checkpoint completed successfully")
}

// pgControldataTimeout bounds the checks made after lifting the fence
var pgControldataTimeout = 10 * time.Second

// mustExitAfterLiftingFence is true when the fence is lifted on a former
// primary that another instance, or a pending failover, replaces. It requires
// a cleanly shut down primary PGDATA and no running postmaster. In any other
// case, including when something cannot be read, PostgreSQL starts again as
// before: a primary that was not cleanly shut down runs crash recovery, and
// the promotion gate checks the position it publishes when it is demoted.
func (instance *Instance) mustExitAfterLiftingFence(ctx context.Context) bool {
	// This runs in the loop that receives the lifecycle commands and signals: a
	// hung volume must not block it, so the checks run aside with a deadline.
	// Canceling the context also stops pg_controldata. A hung os.Stat or
	// os.ReadDir keeps its goroutine until the call returns.
	checkCtx, cancel := context.WithTimeout(ctx, pgControldataTimeout)
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- instance.isCleanlyStoppedFormerPrimary(checkCtx) }()
	select {
	case exit := <-result:
		return exit
	case <-checkCtx.Done():
		log.FromContext(ctx).Info("The checks after lifting the fence did not finish in time, starting PostgreSQL")
		return false
	}
}

// isCleanlyStoppedFormerPrimary runs the checks of mustExitAfterLiftingFence
func (instance *Instance) isCleanlyStoppedFormerPrimary(ctx context.Context) bool {
	contextLogger := log.FromContext(ctx)
	targetPrimary := instance.GetClusterOrDefault().Status.TargetPrimary
	if targetPrimary == "" || targetPrimary == instance.GetPodName() {
		return false
	}
	if isPrimary, err := instance.IsPrimary(); err != nil || !isPrimary {
		return false
	}
	// A clean shutdown removes the PID file: any PID file means that PostgreSQL
	// may be running. It is not cleaned up here.
	if _, err := os.Stat(filepath.Join(instance.PgData, PostgresqlPidFile)); !os.IsNotExist(err) {
		return false
	}
	// The target may need WAL files that are not archived yet. The demotion
	// path archives them only after the new primary is available, so let
	// PostgreSQL archive them now
	archiveStatus, err := os.ReadDir(filepath.Join(instance.PgData, "pg_wal", "archive_status"))
	if err != nil {
		contextLogger.Error(err, "while reading the WAL archive status after lifting the fence, starting PostgreSQL")
		return false
	}
	for _, entry := range archiveStatus {
		if strings.HasSuffix(entry.Name(), ".ready") {
			contextLogger.Info("The former primary has WAL files to archive, starting it", "walFile", entry.Name())
			return false
		}
	}
	cmd := instance.buildPgControldataCommandContext(ctx)
	output, err := cmd.CombinedOutput()
	controlData := string(output)
	if err != nil {
		contextLogger.Error(err, "while reading pg_controldata after lifting the fence, starting PostgreSQL")
		return false
	}
	if strings.Contains(controlData, "Calculated CRC checksum does not match") {
		contextLogger.Info("pg_control failed its CRC check after lifting the fence, starting PostgreSQL")
		return false
	}
	state := utils.PgDataState(utils.ParsePgControldataOutput(controlData).GetDatabaseClusterState())
	if state != utils.PgDataStateShutDown {
		contextLogger.Info("The former primary was not cleanly shut down, starting it to run crash recovery",
			"state", state, "targetPrimary", targetPrimary)
		return false
	}
	return true
}
