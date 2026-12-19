---
id: instance_manager
sidebar_position: 110
title: Postgres Instance Manager
---

# Postgres instance manager
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

CloudNativePG does not rely on an external tool for failover management.
It simply relies on the Kubernetes API server and a native key component called:
the **Postgres instance manager**.

The instance manager takes care of the entire lifecycle of the PostgreSQL
server process (also known as `postmaster`).

When you create a new cluster, the operator makes a Pod per instance.
The field `.spec.instances` specifies how many instances to create.

Each Pod will start the instance manager as the parent process (PID 1) for the
main container, which in turn runs the PostgreSQL instance. During the lifetime
of the Pod, the instance manager acts as a backend to handle the
[startup, liveness and readiness probes](https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/#container-probes).

## Startup Probe

The startup probe ensures that a PostgreSQL instance, whether a primary or
standby, has started up.

:::info
    By default, the startup probe uses
    [`pg_isready`](https://www.postgresql.org/docs/current/app-pg-isready.html).
    However, the behavior can be customized by specifying a different startup
    strategy.
:::

With the default `pg_isready` strategy, an instance is considered started as
soon as PostgreSQL is alive, even if it is still rejecting connections while
it completes its startup sequence (for example, a standby performing crash
recovery or replaying WAL). This prevents the kubelet from repeatedly
restarting an instance that is legitimately recovering. The instance remains
unready, and therefore excluded from the ready endpoints of the services,
until the readiness probe reports that it accepts connections.

While the startup probe is running, the liveness and readiness probes remain
disabled. Following Kubernetes standards, if the startup probe fails, the
kubelet will terminate the container, which will then be restarted.

The `.spec.startDelay` parameter specifies the maximum time, in seconds,
allowed for the startup probe to succeed.

By default, the `startDelay` is set to `3600` seconds. It is recommended to
adjust this setting based on the time PostgreSQL needs to start in your
specific environment. With the default `pg_isready` strategy, this only
needs to cover the time required for the postmaster to come alive, while
with the `query` and `streaming` strategies it must also account for the
time needed to complete recovery and accept connections.

:::warning
    Setting `.spec.startDelay` too low can cause the startup probe to fail
    before PostgreSQL has started up, resulting in unnecessary Pod restarts.
:::

CloudNativePG configures the startup probe with the following default parameters:

```yaml
failureThreshold: FAILURE_THRESHOLD
periodSeconds: 10
successThreshold: 1
timeoutSeconds: 5
```

The `failureThreshold` value is automatically calculated by dividing
`startDelay` by `periodSeconds`.

You can customize any of the probe settings in the `.spec.probes.startup`
section of your configuration.

:::warning
    Be sure that any custom probe settings are tailored to your cluster's
    operational requirements to avoid unintended disruptions.
:::

:::info
    For more details on probe configuration, refer to the
    [probe API documentation](cloudnative-pg.v1.md#probewithstrategy).
:::

If you manually specify `.spec.probes.startup.failureThreshold`, it will
override the default behavior and disable the automatic use of `startDelay`.

For example, the following configuration explicitly sets custom probe
parameters, bypassing `startDelay`:

```yaml
# ... snip
spec:
  probes:
    startup:
      periodSeconds: 3
      timeoutSeconds: 3
      failureThreshold: 10
```

### Startup Probe Strategy

In certain scenarios, you may need to customize the startup strategy for your
PostgreSQL cluster. For example, you might delay marking a replica as started
until it begins streaming from the primary or define a replication lag
threshold that must be met before considering the replica ready.

To accommodate these requirements, CloudNativePG extends the
`.spec.probes.startup` stanza with two optional parameters:

- `type`: specifies the criteria for considering the probe successful. Accepted
  values, in increasing order of complexity/depth, include:

    - `pg_isready`: relies on the exit code of the `pg_isready` command. The
      startup probe is successful when the server is either accepting
      connections or alive but rejecting them, as described above. The
      readiness probe is successful only when the server is accepting
      connections. This is the default for primary instances and replicas.
    - `query`: marks the probe as successful when a basic query is executed on
      the `postgres` database locally.
    - `streaming`: marks the probe as successful when the replica begins
      streaming from its source and meets the specified lag requirements (details
      below).

- `maximumLag`: defines the maximum acceptable replication lag, measured in bytes
  (expressed as Kubernetes quantities). This parameter is only applicable when
  `type` is set to `streaming`. If `maximumLag` is not specified, the replica is
  considered successfully started as soon as it begins streaming.

:::info[Important]
    The `.spec.probes.startup.maximumLag` option is validated and enforced only
    during the startup phase of the pod, meaning it applies exclusively when the
    replica is starting.
:::

:::warning
    Incorrect configuration of the `maximumLag` option can cause continuous
    failures of the startup probe, leading to repeated replica restarts. Ensure
    you understand how this option works and configure appropriate values for
    `failureThreshold` and `periodSeconds` to give the replica enough time to
    catch up with its source.
:::

The following example requires a replica to have a maximum lag of 16Mi from the
source to be considered started:

```yaml
# <snip>
probes:
  startup:
    type: streaming
    maximumLag: 16Mi
```

:::info
    The `query` and `streaming` strategies require PostgreSQL to accept
    connections, so a startup probe using them keeps failing while an
    instance replays WAL after a crash. When using these strategies, make
    sure that `startDelay` (or your custom `failureThreshold`) allows enough
    time for recovery to complete.
:::

## Liveness Probe

The liveness probe begins after the startup probe successfully completes. Its
primary role is to ensure the PostgreSQL instance manager is operating
correctly. It fails when the primary lease loop has stopped attempting to renew
or take over the lease, and when PostgreSQL is still running after
`.spec.immediateShutdownTimeout` seconds from an immediate shutdown request.
Primary isolation itself is not handled by this probe, but by the primary lease
(see [Primary Isolation](#primary-isolation)).

Following Kubernetes standards, if the liveness probe fails, the kubelet will
terminate the container, which will then be restarted.

The amount of time before a Pod is classified as not alive is configurable via
the `.spec.livenessProbeTimeout` parameter.

CloudNativePG configures the liveness probe with the following default
parameters:

```yaml
failureThreshold: FAILURE_THRESHOLD
periodSeconds: 10
successThreshold: 1
terminationGracePeriodSeconds: TERMINATION_GRACE_PERIOD
timeoutSeconds: 5
```

The `failureThreshold` value is automatically calculated by dividing
`livenessProbeTimeout` by `periodSeconds`. The `terminationGracePeriodSeconds`
value is a third of `leaseDurationSeconds`, which is 5 with the default lease.

The grace period starts only once the probe is declared failed, that is after
`failureThreshold` consecutive failures: the kubelet then waits for
`terminationGracePeriodSeconds` before it kills the container. See
[Termination grace period of the liveness probe](#termination-grace-period-of-the-liveness-probe).

By default, `.spec.livenessProbeTimeout` is set to `30` seconds. This means the
liveness probe will report a failure if it detects three consecutive probe
failures, with a 10-second interval between each check.

You can customize any of the probe settings in the `.spec.probes.liveness`
section of your configuration.

:::warning
    Be sure that any custom probe settings are tailored to your cluster's
    operational requirements to avoid unintended disruptions.
:::

:::info
    For more details on probe configuration, refer to the
    [probe API documentation](cloudnative-pg.v1.md#probe).
:::

If you manually specify `.spec.probes.liveness.failureThreshold`, it will
override the default behavior and disable the automatic use of
`livenessProbeTimeout`.

For example, the following configuration explicitly sets custom probe
parameters, bypassing `livenessProbeTimeout`:

```yaml
# ... snip
spec:
  probes:
    liveness:
      periodSeconds: 3
      timeoutSeconds: 3
      failureThreshold: 10
```

### Termination grace period of the liveness probe

When the liveness probe fails, the kubelet sends `SIGTERM` to the container and
waits for a grace period before sending `SIGKILL`. If the instance manager can
no longer receive signals while its subprocesses keep running, it cannot act on
`SIGTERM`: only the `SIGKILL` stops the container, and PostgreSQL with it. Until
then the instance manager can neither renew the
[primary lease](failover.md#safe-primary-election) nor run the
[isolation check](#primary-isolation).

CloudNativePG sets the `terminationGracePeriodSeconds` of the liveness probe to
a third of the `leaseDurationSeconds` of the
[primary lease](failover.md#tuning-the-primary-lease), and at least 1 second.
That is `5` seconds with the default lease of 15 seconds. Without it, the kubelet
would use the grace period of the Pod, `.spec.stopDelay`, which is 1800 seconds
by default, and the container would keep running for about 30 minutes after
the liveness probe failure.

:::info
This is unlikely to happen. The instance manager is the main process (`PID 1`)
of the container: if it exits or crashes, the container and PostgreSQL stop
together, and the kubelet restarts them. The problem arises only if the
instance manager can no longer receive signals while its subprocesses, including
PostgreSQL, keep running.

Even then, no replica is promoted by this alone. The operator promotes a replica
only when no replica is still streaming from the primary, and a running
PostgreSQL keeps streaming. Two primaries need a second failure that breaks
replication, for example a network partition between the primary and the
replicas. Only clients connected directly to the old primary are then affected,
as the `-rw` service points to the new primary after the promotion.
:::

The setting only applies to a container killed because the liveness probe
failed. Regular shutdowns, switchovers and rolling updates still wait for
`.spec.stopDelay`. The kubelet kills the container with `SIGKILL`, so PostgreSQL
does not shut down cleanly and runs crash recovery when the container starts
again. A short value trades a possible crash recovery for a shorter window in
which the old primary can accept writes.

You can change the value with
`.spec.probes.liveness.terminationGracePeriodSeconds`.

#### Setting the value based on the primary lease

The container must be killed before a replica is promoted. The operator marks
the failover as pending when the Pod stops being ready, and the candidate takes
over the lease after observing it unchanged for `leaseDurationSeconds`. With the
default settings, the promotion comes about `leaseDurationSeconds` plus 4 to 5
seconds after the Pod stops being ready. The kill comes `livenessProbeTimeout`
(30 seconds by default) plus the termination grace period after the instance
manager stops receiving signals.

With the default probe settings, keep the termination grace period at most
`leaseDurationSeconds` minus 5 seconds. The 5 seconds cover the difference in
timing between the readiness and the liveness probes. For a
`leaseDurationSeconds` of 7 or more, the default, one third of
`leaseDurationSeconds`, stays within this maximum. The admission webhook warns
when the termination grace period, the default or the value you set, is above
it:

| `leaseDurationSeconds` | Default | Maximum |
| ---------------------- | ------- | ------- |
| 10                     | 3       | 5       |
| 15 (default)           | 5       | 10      |
| 30                     | 10      | 25      |
| 60                     | 20      | 55      |

Changing `leaseDurationSeconds` rolls out the instances when it changes the
default (a third of the lease, rounded down), unless you set the termination
grace period yourself. The primary follows `primaryUpdateStrategy`; with
`supervised`, the cluster waits for a manual switchover.

:::note
The maximum assumes that the liveness probe decides at about the same time as
the readiness probe, which is true with the default settings (a period of 10
seconds, and three failures for both probes). If you make the liveness probe
slower than the readiness probe, for example by raising
`livenessProbeTimeout`, subtract the difference from the maximum. The same
applies if you make the readiness probe faster than the liveness probe, for
example by lowering its `failureThreshold`: the failover then starts earlier
and the maximum shrinks by the difference. The admission webhook does not take
the probe settings into account.
:::

:::warning
The termination grace period gives no guarantee when you promote a replica
yourself, for example with a switchover. See
[Promoting while the instance manager of the primary is stuck](failover.md#promoting-while-the-instance-manager-of-the-primary-is-stuck).
:::

### Primary Isolation

A primary that cannot renew its primary lease, typically because it cannot reach
the Kubernetes API server, and has also lost contact with part of its cluster,
cannot tell a network partition from a cluster in which it has already been
replaced. CloudNativePG **stops such a primary** so that it stops accepting
writes, if **both** of the following conditions are met:

1. The instance manager has not managed to renew the
   [primary lease](failover.md#safe-primary-election) for longer than its renew
   deadline, typically because it cannot reach the Kubernetes API server, but
   whatever the cause
2. The instance manager cannot reach **at least one** of the other instances via
   the instance manager's REST API, or an instance it can reach reports a
   different instance as the target primary

The second condition is deliberately conservative: a single instance the primary
can no longer reach is enough, because a primary that has lost both the API
server and a peer cannot rule out having been replaced.

The check is driven by the primary lease. The instance manager keeps track of
the last time it renewed the lease successfully. On its first retry-period tick
after that time is older than the renew deadline, it probes the other instances
and, if they confirm the isolation, requests a PostgreSQL shutdown: a fast one
that has one retry period to complete, then an immediate one. Open transactions
are aborted. The fast shutdown lets PostgreSQL send the remaining WAL to the
replicas; after an immediate shutdown the next start runs crash recovery. The
decision is taken once, and the request is retried until the instance manager
accepts it, unless a lease renewal lands first and withdraws it. The step-down
is logged under the `primary-lease` logger.

The instance manager may be busy with another command, for example a restart,
or the shutdown may fail. Once the instance manager has decided to
step down, if it is still running on the last retry-period tick before a
replica is allowed to claim the lease, it sends `SIGQUIT` to the PostgreSQL
postmaster and exits with code `5`. Once the shutdown request has been
accepted, a later lease renewal does not postpone this stop. The kubelet restarts the container. If the pod is still the target
primary, it waits for the lease before it starts PostgreSQL again, otherwise it
rejoins as a replica. The check never acts when the cluster has a single
instance.

It is **enabled by default** and can be disabled by adding the following:

```yaml
spec:
  probes:
    liveness:
      isolationCheck:
        enabled: false
```

Disabling it switches off the reaction to unreachable instances only: an
isolated primary is not stopped, so once its lease expires a replica can be
promoted while it keeps accepting writes. A primary that still reaches an
instance reporting a different target primary is stopped in any case, because
that is proof it has been replaced, not a sign of isolation.

:::info[Important]
    The reaction time is set by the primary lease timings
    (`.spec.primaryLease`) and by `isolationCheck.requestTimeout`, not by the
    liveness probe periods: with the defaults the shutdown is requested between
    10 and 13 seconds after the last successful lease renewal. `periodSeconds`,
    `failureThreshold` and `livenessProbeTimeout` have no effect on it. Keep
    `renewDeadlineSeconds` plus `retryPeriodSeconds` plus `requestTimeout` below
    `leaseDurationSeconds`; the admission webhook warns otherwise.
:::

The spec also accepts two optional network settings: `requestTimeout`
and `connectionTimeout`, both defaulting to `1000` (in milliseconds).
In cloud environments, you may need to increase these values.
For example:

```yaml
spec:
  probes:
    liveness:
      isolationCheck:
        enabled: true
        requestTimeout: "2000"
        connectionTimeout: "2000"
```

:::info
Primary isolation and [safe primary election](failover.md#safe-primary-election)
are two uses of the same primary lease, and they answer different questions. The
lease coordinates *which instance is allowed to promote*; the isolation check
uses the age of that lease to decide *when the current primary has to stop*. The
two are complementary, and disabling the isolation check leaves the lease
coordinating promotions with no mechanism stopping an isolated primary that
cannot reach any other instance.
:::

### Data Volume Writability Check

By default, the primary instance verifies that its storage volume (`PGDATA`, and
separate `pg_wal` volume if configured) remains responsive and writable. If a storage
volume hangs or becomes unwritable (for instance due to an underlying volume freeze,
storage disconnect, or driver hang), PostgreSQL transactions cannot commit and writes
hang indefinitely, while read-only queries from buffer cache may continue to succeed.

To detect hung or unwritable storage and enable automatic failover:

1. The instance manager performs periodic write and fsync probes on the primary volume.
2. If the check fails or times out, the liveness probe fails and the instance manager ceases renewing the primary lease.
3. The instance manager requests a fast step-down shutdown to fence the hung primary, enabling a healthy replica to take over the primary lease.

Like primary isolation checking, lease fencing and liveness failure only act when the cluster has more than one instance (`instances > 1`).

It is **enabled by default** with a default timeout of 5 seconds, and can be configured or disabled via:

```yaml
spec:
  probes:
    liveness:
      dataVolumeCheck:
        enabled: true
        timeoutSeconds: 5
```

## Readiness Probe

The readiness probe starts once the startup probe has successfully completed.
Its primary purpose is to check whether the PostgreSQL instance is ready to
accept traffic and serve requests at any point during the pod's lifecycle.

:::info
    By default, the readiness probe uses
    [`pg_isready`](https://www.postgresql.org/docs/current/app-pg-isready.html).
    However, the behavior can be customized by specifying a different readiness
    strategy.
:::

Following Kubernetes standards, if the readiness probe fails, the pod will be
marked unready and will not receive traffic from any services. An unready pod
is also ineligible for promotion during automated failover scenarios.

CloudNativePG uses the following default configuration for the readiness probe:

```yaml
failureThreshold: 3
periodSeconds: 10
successThreshold: 1
timeoutSeconds: 5
```

If the default settings do not suit your requirements, you can fully customize
the readiness probe by specifying parameters in the `.spec.probes.readiness`
stanza. For example:

```yaml
# ... snip
spec:
  probes:
    readiness:
      periodSeconds: 3
      timeoutSeconds: 3
      failureThreshold: 10
```

:::warning
    Ensure that any custom probe settings are aligned with your cluster’s
    operational requirements to prevent unintended disruptions.
:::

:::info
    For more information on configuring probes, see the
    [probe API](cloudnative-pg.v1.md#probewithstrategy).
:::

### Readiness Probe Strategy

In certain scenarios, you may need to customize the readiness strategy for your
cluster. For example, you might delay marking a replica as ready until it
begins streaming from the primary or define a maximum replication lag threshold
before considering the replica ready.

To accommodate these requirements, CloudNativePG extends the
`.spec.probes.readiness` stanza with two optional parameters: `type` and
`maximumLag`. Please refer to the [Startup Probe Strategy](#startup-probe-strategy)
section for detailed information on these options.

:::info[Important]
    Unlike the startup probe, the `.spec.probes.readiness.maximumLag` option is
    continuously monitored. A lagging replica may become unready if this setting is
    not appropriately tuned.
:::

:::warning
    Incorrect configuration of the `maximumLag` option can lead to repeated
    readiness probe failures, causing serious consequences, such as:

    - Exclusion of the replica from key operator features, such as promotion
      during failover or participation in synchronous replication quorum.
    - Disruptions in read/read-only services.
    - In longer failover times scenarios, replicas might be declared unready,
      leading to a cluster stall requiring manual intervention.
:::

:::note[Recommendation]
    Use the `streaming` and `maximumLag` options with extreme caution. If
    you're unfamiliar with PostgreSQL replication, rely on the default
    strategy. Seek professional advice if unsure.
:::

The following example requires a replica to have a maximum lag of 64Mi from the
source to be considered ready. It also provides approximately 300 seconds (30
failures × 10 seconds) for the startup probe to succeed:

```yaml
# <snip>
probes:
  readiness:
    type: streaming
    maximumLag: 64Mi
    failureThreshold: 30
    periodSeconds: 10
```

## Shutdown control

When a Pod running Postgres is deleted, either manually or by Kubernetes
following a node drain operation, the kubelet will send a termination signal to the
instance manager, and the instance manager will take care of shutting down
PostgreSQL in an appropriate way.
The `.spec.smartShutdownTimeout` and `.spec.stopDelay` options, expressed in seconds,
control the amount of time given to PostgreSQL to shut down. The values default
to 0 and 1800 seconds, respectively.

The shutdown procedure is composed of three steps:

1. The instance manager issues a `CHECKPOINT`, to reduce the amount of work
left to PostgreSQL while shutting down.

2. The instance manager initiates a **smart** shut down, disallowing any new
connection to PostgreSQL. This step will last for up to
`.spec.smartShutdownTimeout` seconds. When set to `0` (the default), this step
is skipped and the instance manager goes straight to step 3.

3. If PostgreSQL is still up, the instance manager requests a **fast**
shut down, terminating any existing connection and exiting promptly.
If the instance is archiving and/or streaming WAL files, the process
will wait for up to the remaining time set in `.spec.stopDelay` to complete the
operation and then forcibly shut down. Such a timeout needs to be at least 15
seconds.

The same procedure applies to an in-place restart of the primary, where
PostgreSQL is restarted without deleting the Pod.

:::note
`.spec.stopDelay` is the grace period of the Pod. A container that the kubelet
kills because the liveness probe failed uses the
`terminationGracePeriodSeconds` of the liveness probe instead, a third of
`leaseDurationSeconds` (5 seconds by default). See
[Termination grace period of the liveness probe](#termination-grace-period-of-the-liveness-probe).
:::

:::info[Important]
    In order to avoid any data loss in the Postgres cluster, which impacts
    the database [RPO](before_you_start.md#postgresql-terminology), don't delete the Pod where
    the primary instance is running. In this case, perform a switchover to
    another instance first.
:::

### Shutdown of the primary during a switchover

During a switchover, the shutdown procedure slightly differs from the general
case. The instance manager of the former primary first issues a `CHECKPOINT`,
then initiates a **fast** shutdown of PostgreSQL before the designated new
primary is promoted, so that the data can reach it. See
[When a switchover can lose data](failover.md#when-a-switchover-can-lose-data).

For this reason, the `.spec.switchoverDelay`, expressed in seconds, controls
the  time given to the former primary to shut down gracefully and archive all
the WAL files. By default it is set to `3600` (1 hour).

:::warning
    The `.spec.switchoverDelay` option affects the [RPO](before_you_start.md#postgresql-terminology)
    and [RTO](before_you_start.md#postgresql-terminology) of your PostgreSQL database. Setting it to
    a low value, might favor RTO over RPO but lead to data loss at cluster level
    and/or backup level. On the contrary, setting it to a high value, might remove
    the risk of data loss while leaving the cluster without an active primary for a
    longer time during the switchover.
:::

If PostgreSQL on the former primary is unreachable, the `CHECKPOINT` and the fast
shutdown are skipped and an immediate shutdown is issued right away. Since
`.spec.switchoverDelay` is the timeout of that fast shutdown, it does not apply
to this path. See the ["Failover" section](failover.md) for details.

## Failover

In case of primary pod failure, the cluster will go into failover mode.
Please refer to the ["Failover" section](failover.md) for details.

## Disk Full Failure

Storage exhaustion is a well known issue for PostgreSQL clusters.
The [PostgreSQL documentation](https://www.postgresql.org/docs/current/diskusage.html#DISK-FULL)
highlights the possible failure scenarios and the importance of monitoring disk
usage to prevent it from becoming full.

The same applies to CloudNativePG and Kubernetes as well: the
["Monitoring" section](monitoring.md#predefined-set-of-metrics)
provides details on checking the disk space used by WAL segments and standard
metrics on disk usage exported to Prometheus.

:::info[Important]
    In a production system, it is critical to monitor the database
    continuously. Exhausted disk storage can lead to a database server shutdown.
:::

:::note
    The detection of exhausted storage relies on a storage class that
    accurately reports disk size and usage. This may not be the case in simulated
    Kubernetes environments like Kind or with test storage class implementations
    such as `csi-driver-host-path`.
:::

If the disk containing the WALs becomes full and no more WAL segments can be
stored, PostgreSQL will stop working. CloudNativePG correctly detects this issue
by verifying that there is enough space to store the next WAL segment,
and avoids triggering a failover, which could complicate recovery.

That allows a human administrator to address the root cause.

In such a case, if supported by the storage class, the quickest course of action
is currently to:

1. Expand the storage size of the full PVC
2. Increase the size in the `Cluster` resource to the same value

Once the issue is resolved and there is sufficient free space for WAL segments,
the Pod will restart and the cluster will become healthy.

See also the ["Volume expansion" section](storage.md#volume-expansion) of the
documentation.
