---
id: failover
sidebar_position: 400
title: Automated failover
---

# Automated failover
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

In the case of unexpected errors on the primary for longer than the
`.spec.failoverDelay` (by default `0` seconds), the cluster will go into
**failover mode**. This may happen, for example, when:

- The primary pod has a disk failure
- The primary pod is deleted
- The `postgres` container on the primary has any kind of sustained failure

In the failover scenario, the primary cannot be assumed to be working properly.

After cases like the ones above, the readiness probe for the primary pod will start
failing. This will be picked up in the controller's reconciliation loop. The
controller will initiate the failover process, in two steps:

1. First, it will mark the `TargetPrimary` as `pending`. This change of state will
   force the primary pod to shutdown, to ensure the WAL receivers on the replicas
   will stop. The cluster will be marked in failover phase ("Failing over").
2. Once all WAL receivers are stopped, there will be a leader election, and a
   new primary will be named. The chosen instance will initiate promotion to
   primary, and, after this is completed, the cluster will resume normal operations.
   Meanwhile, the former primary pod will restart, detect that it is no longer
   the primary, and become a replica node.

:::info[Important]
    The two-phase procedure helps ensure the WAL receivers can stop in an orderly
    fashion, and that the failing primary will not start streaming WALs again upon
    restart. These safeguards prevent timeline discrepancies between the new primary
    and the replicas.
:::

During the time the failing primary is being shut down:

1. It will first try a PostgreSQL's *fast shutdown* with
   `.spec.switchoverDelay` seconds as timeout. This graceful shutdown will attempt
   to archive pending WALs.
2. If the fast shutdown fails, or its timeout is exceeded, a PostgreSQL's
   *immediate shutdown* is initiated.

The sequence above assumes PostgreSQL is reachable. If it is not (it does not
answer `pg_isready`), the instance manager issues the immediate shutdown right
away, without the fast shutdown and therefore without any attempt to archive
pending WALs. Any `.ready` WAL segments left behind are archived when the
instance starts again, before it rejoins the cluster as a replica.

`.spec.switchoverDelay` does not apply to this path: it is the timeout of the
fast shutdown, which is skipped.

:::info
    "Fast" mode does not wait for PostgreSQL clients to disconnect and will
    terminate an online backup in progress. All active transactions are rolled back
    and clients are forcibly disconnected, then the server is shut down.
    "Immediate" mode will abort all PostgreSQL server processes immediately,
    without a clean shutdown.
:::

## Safe primary election

To ensure that at most one instance promotes itself to primary at any
given time, CloudNativePG backs the election described above with a
Kubernetes `Lease` object, named after the `Cluster` and living in
its namespace. An instance must acquire and hold this lease before
it promotes to primary. On a clean shutdown the former primary
releases the lease, so an eligible replica can take over without
waiting for the lease to expire.

### What the primary lease protects against

Consider a replica catching up by reading WAL files from the archive
rather than streaming from the previous primary. PostgreSQL stops
replaying as soon as the archive returns "file not found" for the
next expected segment, treating it as the end of the WAL stream. If
a replica promotes while the previous primary still has WAL it has
not finished archiving, that signal arrives before the true end of
the stream: the replica forks a new timeline at an LSN earlier than
the last writes the previous primary acknowledged, and those writes
are lost.

The lease holds promotion back until the previous primary releases
it. On a clean shutdown the release happens after PostgreSQL has
flushed and archived its remaining WAL, so the replica that takes
over sees the archive at its definitive end. If the previous primary
cannot release the lease (crash, node failure, or the instance
manager itself unreachable), the replica can promote once the lease has been
unchanged for `leaseDurationSeconds` since the operator marked the failover as
`pending`, or, in a switchover or when the operator replaces a target primary
that did not promote, since it named the replica the target primary. In that
path the archive may not have caught up, and any writes the previous
primary did not finish archiving are lost. A target primary that is replaced
before it promotes stops renewing the lease it may hold, so the new target can
take it over the same way. It stops from its next reconcile, so a renewal
already in flight may still land, and a replica still waiting to acquire the
lease cannot yield until that wait returns.

### Relationship with the primary isolation check

The lease alone does not stop a primary that has lost connectivity to the
Kubernetes API server but is still running. Stopping it is the job of the
[primary isolation](instance_manager.md#primary-isolation) check, which watches
how long the lease has gone without a successful renewal.
The two mechanisms are complementary and both are enabled by default:

* The lease prevents *premature* promotion: a replica cannot promote
  while the former primary still holds the lease.
* The isolation check stops an *isolated* primary from continuing to
  accept writes, by shutting PostgreSQL down.

Keep both enabled. Disabling the isolation check leaves the lease
alone responsible for primary safety, and the lease alone cannot
prevent split-brain when the former primary cannot reach the API
server or the other instances but remains otherwise healthy.

### Inspecting the primary lease

The lease shares the cluster's name, so you can inspect it directly. For a
cluster called `cluster-example`:

```sh
kubectl get lease cluster-example
```

The `HOLDER` column reports the pod that currently holds the lease, which is the
current primary:

```console
NAME              HOLDER              AGE
cluster-example   cluster-example-1   5m
```

For the full picture, including the lease duration in effect and the
last renewal time, use:

```sh
kubectl get lease cluster-example -o yaml
```

#### Position of the primary

The instance manager publishes where the WAL of the primary ends in the
`cnpg.io/position` annotation of the lease:

```yaml
metadata:
  annotations:
    cnpg.io/position: '{"lsn":"0/7000028","timeline":3,"state":"in production","pod":"cluster-example-1"}'
```

The annotation is refreshed every time the primary writes the lease and can
read the position, and a final value is written when the lease is released on
shutdown. It contains:

* `lsn`: the position in the WAL, in the PostgreSQL text format.
* `timeline`: the PostgreSQL timeline.
* `state`: how far the position can be trusted. `shut down` means that
  PostgreSQL stopped cleanly and the position is final. `in production` is the
  position of a running primary, `shutting down` a position that is only a lower
  bound, `promoting` that a replica is about to promote, and `unknown` means
  that the position could not be determined. A `promoting` position keeps the
  last final one, if there was any.
* `pod`: the pod that wrote the position.

:::note
The annotation is written by CloudNativePG and its format may change in future
releases. Please avoid editing it: the only supported change is removing it, as
described in [Promotion held back](#promotion-held-back).
:::

#### Promotion held back

During a switchover, the previous primary normally shuts down cleanly and leaves
its final position on the lease. The replica that is about to become the primary
compares its own position with it. If the replica is missing some of that WAL,
it does not promote yet, so that no transactions are lost. The cluster has no
primary in the meantime, and the promotion goes ahead as soon as the missing WAL
arrives from the archive. A failover is never held back.

While the replica waits, a `PromotionHeldBack` event on the `Cluster` tells
why:

```sh
kubectl describe cluster cluster-example
```

Waiting is usually all that is needed. If the WAL is not going to arrive, you
can go on in one of two ways:

- Cancel the switchover by promoting the previous primary back with
  [`kubectl cnpg promote --force`](kubectl-plugin.md#promote). No data is lost.
- Remove the annotation, and the replica promotes without the data that only the
  previous primary has:

  ```sh
  kubectl annotate lease cluster-example cnpg.io/position-
  ```

:::note
After the annotation is removed, the other replicas that received the WAL the
new primary is missing stay on the previous timeline and cannot follow it.
See [Rebuilding a Diverged Replica](failure_modes.md#rebuilding-a-diverged-replica)
to bring them back.
:::

#### When a switchover can lose data

The check described above works only when the previous primary leaves its final
position on the lease (state `shut down`). The replica then knows exactly what
it must have received before it promotes.

When the final position is missing, the replica cannot check anything. It
promotes without waiting, as in a failover. If the WAL reached the replica,
nothing is lost. If some of it exists only on the previous primary, that data is
lost. This happens, for example, when:

- the shutdown checkpoint does not complete within `.spec.switchoverDelay`, so
  an immediate shutdown is issued before PostgreSQL reaches the `shut down`
  state
- the previous primary does not publish its final position before the new
  primary takes the lease over, which happens about
  `.spec.primaryLease.leaseDurationSeconds` (15 seconds by default) after the
  last lease renewal, for example on very slow storage. The new primary then
  treats the previous primary as failed

A timeout after the shutdown checkpoint, while the WAL is still being sent or
archived, does not remove the check. The replica is compared with the final
position and, if it is behind, the promotion is held back until the missing WAL
arrives or you act, as described in [Promotion held back](#promotion-held-back).

This case does not raise a `PromotionHeldBack` event. The trace is a warning in
the log of the instance manager of the new primary, for example:

```text
The previous primary did not leave a final position on the primary lease, proceeding with the promotion
```

Removing the `cnpg.io/position` annotation, as described in
[Promotion held back](#promotion-held-back), also skips the check. It is logged
at the info level, as "The primary lease has no position of the previous
primary".

When the positions can be compared, the log line also shows at least how much
WAL the new primary is missing (`possiblyMissingBytes`). The real amount can be
larger, and the value can be 0.

The WAL archive is the only source the promotion waits for. Synchronous
replication reduces the risk, but the promotion does not check it, and the new
primary is not necessarily the synchronous standby that has the data. The
[failover quorum](#failover-quorum-quorum-based-failover) applies to failovers
only, not to a switchover.

#### Promoting while the instance manager of the primary is stuck

The candidate's instance manager takes over the lease on its own, once it has
observed the lease unchanged for `leaseDurationSeconds`. In a failover, that
window starts when the operator marks the failover as `pending`. In a
switchover, or when you change `.status.targetPrimary` yourself, it starts when
the replica is named target primary. Nothing on the previous primary takes part
in that decision.

If the instance manager of the primary is stuck, for example because it no
longer receives signals while PostgreSQL keeps running, two instances can be
primary at the same time. The
[termination grace period of the liveness probe](instance_manager.md#termination-grace-period-of-the-liveness-probe)
narrows this window only for the failover that the operator starts once the
primary Pod stops being ready. In that case the operator marks the failover as
`pending` at about the time the liveness probe fails, and the candidate then
waits for `leaseDurationSeconds`. The container is then killed before the
promotion, as long as the termination grace period stays within the maximum
given in
[Setting the value based on the primary lease](instance_manager.md#setting-the-value-based-on-the-primary-lease).

:::warning
The termination grace period gives no guarantee when you promote a replica
yourself. The wait of the candidate starts as soon as it is named target
primary, whatever the state of the probes. The liveness probe needs
`failureThreshold` times `periodSeconds` (30 seconds by default) plus the
termination grace period to kill the container, which can be longer than
`leaseDurationSeconds` (15 seconds by default). No value of
`terminationGracePeriodSeconds` prevents the overlap.

Do not promote a replica while the instance manager of the primary is stuck,
unless you have first made sure that the primary is stopped, for example by
killing its container or shutting down its node. Fencing does not help, as it
relies on the instance manager that is stuck. Deleting the Pod stops the
container only once the Pod's termination grace period expires. That period is
`.spec.stopDelay`, 1800 seconds by default, unless you pass a shorter
`--grace-period` to `kubectl delete pod`.
:::

### Tuning the primary lease

The lease timings are exposed under `.spec.primaryLease` and default to values
suitable for most clusters. They map directly onto the underlying Kubernetes
leader-election parameters.

| Field                          | Default | Description                                                                |
| ------------------------------ | ------- | -------------------------------------------------------------------------- |
| `leaseDurationSeconds`         | `15`    | How long the target primary waits on an unchanged lease before taking it.  |
| `renewDeadlineSeconds`         | `10`    | How long the primary keeps retrying to renew the lease before giving up.   |
| `retryPeriodSeconds`           | `2`     | How frequently a non-holder retries acquiring or renewing the lease.       |
| `releasedLeaseDurationSeconds` | `1`     | TTL written when the primary releases the lease on a clean shutdown.       |

For example, to make the cluster more tolerant of a slow or briefly unreachable
API server:

```yaml
spec:
  primaryLease:
    leaseDurationSeconds: 60
    renewDeadlineSeconds: 40
    retryPeriodSeconds: 15
```

:::warning
Tune these values only if you understand the impact on failover timing: longer
intervals make the cluster more tolerant of transient API server unavailability
but slow down legitimate promotions. Two invariants are enforced by the
admission webhook: `leaseDurationSeconds` must be greater than
`renewDeadlineSeconds`, and `renewDeadlineSeconds` must be greater than
`retryPeriodSeconds` multiplied by `1.2`. Both mirror the requirements of the
underlying Kubernetes leader election.
:::

:::warning
These timings also set how fast an isolated primary stops. See
[Primary Isolation](instance_manager.md#primary-isolation) for the margin to
keep between them and the isolation check `requestTimeout`.
:::

:::note
The default termination grace period of the liveness probe is a third of
`leaseDurationSeconds`, so changing `leaseDurationSeconds` rolls out the
instances when it changes that default. See
[Termination grace period of the liveness probe](instance_manager.md#termination-grace-period-of-the-liveness-probe).
:::

:::note
`leaseDurationSeconds` and `retryPeriodSeconds` govern two different timings.
After an abrupt primary loss (the previous primary did not release the lease), the
candidate must observe the lease unchanged for a full `leaseDurationSeconds`
before it may take over, counted from the moment the operator marks the failover
as `pending` (or names the replica as target, in a switchover): this is what
holds back a premature promotion while the former primary may still
be alive. After a clean switchover (the previous primary
released the lease), there is no such wait; the candidate simply notices the
released lease on its next poll, so the hand-over latency is bounded by
`retryPeriodSeconds`. Lowering `retryPeriodSeconds` speeds up switchover without
shortening the take-over wait that guards against premature promotion, at the
cost of more frequent lease renewals against the API server.
:::

:::note
The primary instance captures these timings the first time it acquires the
lease. Changing `.spec.primaryLease` on a running cluster therefore takes effect
only after the affected primary Pod restarts; until then the primary keeps using
the values it started with. A change of `leaseDurationSeconds` that changes the
default grace period of the liveness probe restarts it through a rollout; other
changes do not.
:::

## RTO and RPO impact

Failover may result in the service being impacted ([RTO](before_you_start.md#postgresql-terminology))
and/or data being lost ([RPO](before_you_start.md#postgresql-terminology)):

1. During the time when the primary has started to fail, and before the controller
   starts failover procedures, queries in transit, WAL writes, checkpoints and
   similar operations, may fail.
2. Once the fast shutdown command has been issued, the cluster will no longer
   accept connections, so service will be impacted but no data
   will be lost.
3. If the fast shutdown fails, the immediate shutdown will stop any pending
   processes, including WAL writing. Data may be lost. The same applies when the
   old primary is unreachable: the fast shutdown step is skipped entirely, and the
   immediate shutdown is issued right away.
4. During the time the primary is shutting down and a new primary hasn't yet
   started, the cluster will operate without a primary and thus be impaired - but
   with no data loss.

:::note
    The timeout that controls fast shutdown is set by `.spec.switchoverDelay`,
    as in the case of a switchover. Increasing the time for fast shutdown is safer
    from an RPO point of view, but possibly delays the return to normal operation -
    negatively affecting RTO.
:::

:::warning
    As already mentioned in the ["Instance Manager" section](instance_manager.md)
    when explaining the switchover process, the `.spec.switchoverDelay` option
    affects the RPO and RTO of your PostgreSQL database. Setting it to a low value,
    might favor RTO over RPO but lead to data loss at cluster level and/or backup
    level. On the contrary, setting it to a high value, might remove the risk of
    data loss while leaving the cluster without an active primary for a longer time
    during the switchover.
:::

## Delayed failover

As anticipated above, the `.spec.failoverDelay` option allows you to delay the start
of the failover procedure by a number of seconds after the primary has been
detected to be unhealthy. By default, this setting is set to `0`, triggering the
failover procedure immediately.

Sometimes failing over to a new primary can be more disruptive than waiting
for the primary to come back online. This is especially true of network
disruptions where multiple tiers are affected (i.e., downstream logical
subscribers) or when the time to perform the failover is longer than the
expected outage.

Enabling a new configuration option to delay failover provides a mechanism to
prevent premature failover for short-lived network or node instability.

## Detection of node-level failures

When the node hosting the primary becomes unreachable (for example, due to a
kubelet crash or a network partition between the node and the Kubernetes API
server), the operator relies on the pod's `Ready` condition to decide that the
primary is no longer serviceable. While the node is healthy the kubelet keeps
that condition up to date from the readiness probe; once the node stops
reporting, the Kubernetes node lifecycle controller is the one that flips the
condition to `False` as soon as it declares the node `Unknown`.

With stock kube-controller-manager settings, the transition is governed by
`--node-monitor-grace-period` (default `40s` on Kubernetes 1.29-1.31, raised
to `50s` in 1.32 and later): after that window the controller marks the node
`Unknown` and, in the same monitoring pass, issues a patch per pod on that
node to flip the `Ready` condition. In practice the operator observes the
primary as unready about **40 to 55 seconds** after the node becomes
unreachable (the grace period plus up to one `--node-monitor-period` poll,
default `5s`). Managed Kubernetes distributions (GKE, EKS, AKS) may tune
these values; consult the provider's documentation if the observed timing
does not match. After that, the failover procedure starts (further gated by
`.spec.failoverDelay`).

The `Ready` condition flip is not subject to the rate limiters that throttle
pod *eviction* during partial-zonal or large-cluster disruptions
(`--node-eviction-rate`, `--secondary-node-eviction-rate`,
`--unhealthy-zone-threshold`). The operator reacts to the condition flip as
soon as the controller emits the patch, regardless of the zone or cluster-wide
health state.

Pod *eviction* (actual deletion from the unreachable node) is a separate
mechanism, driven by `tolerationSeconds` on the
`node.kubernetes.io/unreachable` `NoExecute` taint (`300s` by default). That
timer does not hold up the operator's failover decision; CloudNativePG
promotes a new primary as soon as the `Ready` condition flips. By that point
PostgreSQL on the isolated node has already been stopped locally: with the
default `.spec.probes.liveness.isolationCheck.enabled: true`, the instance
manager requests a PostgreSQL shutdown, fast and then immediate if the fast
one does not complete in time, once its last successful lease renewal is older
than the renew deadline and either at least one other instance is unreachable
or a reachable one names a different target primary, within the timings
described under [Primary Isolation](instance_manager.md#primary-isolation).
With `enabled: false` only the second cause stops it, so an isolated primary
keeps running. When PostgreSQL stops, the instance manager exits and the
kubelet restarts the container, so the step-down shows up as a container
restart, not as a liveness probe failure. Full high availability (recreation of
the old primary on a healthy node by the operator) is still gated on the
taint-based eviction actually deleting the pod.

Similarly, with `.spec.probes.liveness.dataVolumeCheck.enabled: true` (the default),
the instance manager actively tests writability of the primary data volume.
If the underlying volume hangs, the liveness probe fails and lease renewals stop,
allowing a replica to safely take over as primary even while network connectivity
to the API server is intact (see
[Data Volume Writability Check](instance_manager.md#data-volume-writability-check)).

The step-down needs a working instance manager, and the container restart
needs a working kubelet. If both hang while the kernel and the network of the
node stay up, the WAL senders of the old primary keep sending keepalive
messages. The WAL receivers on the replicas stay connected, and the failover
waits for them, so no replica is promoted. To recover, enable
the
[kubelet systemd watchdog](https://kubernetes.io/docs/reference/node/systemd-watchdog/)
(`WatchdogSec`, for example `15s`, in the kubelet unit). systemd restarts the
hung kubelet, which fails the liveness probe and kills the container when the
probe grace period ends. That period is a third of `leaseDurationSeconds`
(5 seconds by default), so the kill does not wait for the pod grace period
(`.spec.stopDelay`, 1800 seconds by default).
See
[Termination grace period of the liveness probe](instance_manager.md#termination-grace-period-of-the-liveness-probe)
to change it. Check that `systemctl show kubelet -p WatchdogUSec` shows the
value you set.

## Failover Quorum (Quorum-based Failover)

Failover quorum is a mechanism that enhances data durability and safety during
failover events in CloudNativePG-managed PostgreSQL clusters.

Quorum-based failover allows the controller to determine whether to promote a replica
to primary based on the state of a quorum of replicas.
This is useful when stronger data durability is required than the one offered
by [synchronous replication](replication.md#synchronous-replication) and
default automated failover procedures.

When synchronous replication is not enabled, some data loss is expected and
accepted during failover, as a replica may lag behind the primary when
promoted.

With synchronous replication enabled, the guarantee is that the application
will not receive explicit acknowledgment of the successful commit of a
transaction until the WAL data is known to be safely received by all required
synchronous standbys.
This is not enough to guarantee that the operator is able to promote the most
advanced replica.

For example, in a three-node cluster with synchronous replication set to `ANY 1
(...)`, data is written to the primary and one standby before a commit is
acknowledged. If both the primary and the aligned standby become unavailable
(such as during a network partition), the remaining replica may not have the
latest data. Promoting it could lose some data that the application considered
committed.

Quorum-based failover addresses this risk by ensuring that failover only occurs
if the operator can confirm the presence of all synchronously committed data in
the instance to promote, and it does not occur otherwise.

This feature allows users to choose their preferred trade-off between data
durability and data availability.

Failover quorum can be enabled by setting the
`.spec.postgresql.synchronous.failoverQuorum` field to `true`:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3

  postgresql:
    synchronous:
      method: any
      number: 1
      failoverQuorum: true

  storage:
    size: 1Gi
```

For backward compatibility, the legacy annotation
`alpha.cnpg.io/failoverQuorum` is still supported by the admission webhook and
takes precedence over the `Cluster` spec option:

- If the annotation evaluates to `"true"` and a synchronous replication stanza
  is present, the webhook automatically sets
  `.spec.postgresql.synchronous.failoverQuorum` to `true`.
- If the annotation evaluates to `"false"`, the feature is always disabled

:::info[Important]
    Because the annotation overrides the spec, we recommend that users of this
    experimental feature migrate to the native
    `.spec.postgresql.synchronous.failoverQuorum` option and remove the annotation
    from their manifests. The annotation is **deprecated** and will be removed in a
    future release.
:::

:::warning
    The `*` wildcard cannot be listed in `standbyNamesPre` or `standbyNamesPost`
    together with failover quorum. The quorum check needs to know exactly which
    standbys can acknowledge a commit, but PostgreSQL lets any standby match
    `*`, so the set of possible standbys is unbounded and the operator cannot
    evaluate the quorum rule. The admission webhook rejects it on new clusters
    and on updates that introduce it, and warns about clusters that already use
    it.
:::

### How it works

Before promoting a replica to primary, the operator performs a quorum check,
following the principles of the Dynamo `R + W > N` consistency model[^1].

In the quorum failover, these values assume the following meaning:

- `R` is the number of *promotable replicas* (read quorum);
- `W` is the number of replicas that must acknowledge the write before the
  `COMMIT` is returned to the client (write quorum);
- `N` is the total number of potentially synchronous replicas;

*Promotable replicas* are replicas that have these properties:

  - are part of the cluster;
  - are able to report their state to the operator;
  - are potentially synchronous;

If `R + W > N`, then we can be sure that among the promotable replicas there is
at least one that has confirmed all the synchronous commits, and we can safely
promote it to primary. If this is not the case, the controller will not promote
any replica to primary, and will wait for the situation to change.

Users can force a promotion of a replica to primary through the
`kubectl cnpg promote` command even if the quorum check is failing.

:::warning
    Manual promotion should only be used as a last resort. Before proceeding,
    make sure you fully understand the risk of data loss and carefully consider the
    consequences of prioritizing the resumption of write workloads for your
    applications.
:::

An additional CRD is used to track the quorum state of the cluster. A `Cluster`
with the quorum failover enabled will have a `FailoverQuorum` resource with the same
name as the `Cluster` resource. The `FailoverQuorum` CR is created by the
controller when the quorum failover is enabled, and it is updated by the primary
instance during its reconciliation loop, and read by the operator during quorum
checks. It is used to track the latest known configuration of the synchronous
replication.

:::info[Important]
    Users should not modify the `FailoverQuorum` resource directly.

    The primary empties the resource after a promotion, and before it
    reloads a PostgreSQL configuration that changes the method, the number
    or the set of the synchronous replicas, because it cannot tell which
    replicas the transactions wait for. A reload that changes none of
    them leaves the resource as it is: for example, one that only changes
    the order of the replicas of the `first` method after one of them
    restarted. No failover is allowed while the resource is empty. The
    primary fills it again in this order:

    1. It reloads the configuration, if it changed.
    2. It requests a checkpoint, unless it already did so since synchronous
       replication was enabled. PostgreSQL may apply the new configuration
       to committing transactions only when the checkpoint in progress
       ends. Before that, a transaction can be acknowledged without waiting
       for the replicas.
    3. It reads its current WAL position.
    4. Every second, it checks how many of the synchronous replicas have
       flushed that position, for example while they catch up with a newly
       promoted primary. When there are at least as many as the configured
       synchronous number, it lists them in the resource.

    The wait does not need write traffic: on an idle cluster the replicas
    already have that position.
:::

The `FailoverQuorum` resource works in conjunction with PostgreSQL synchronous
replication.

:::warning
    There is no guarantee that `COMMIT` operations returned to the
    client but that have not been performed synchronously, such as those made
    explicitly disabling synchronous replication with
    `SET synchronous_commit TO local`, will be present on a promoted replica.
:::

### Quorum Failover Example Scenarios

In the following scenarios, `R` is the number of promotable replicas, `W` is
the number of replicas that must acknowledge a write before commit, and `N` is
the total number of potentially synchronous replicas. The "Failover" column
indicates whether failover is allowed under quorum failover rules.

#### Scenario 1: Three-node cluster, failing pod(s)

A cluster with `instances: 3`, `synchronous.number=1`, and
`dataDurability=required`.

- If only the primary fails, two promotable replicas remain (R=2).
  Since `R + W > N` (2 + 1 > 2), failover is allowed and safe.
- If both the primary and one replica fail, only one promotable replica
  remains (R=1). Since `R + W = N` (1 + 1 = 2), failover is not allowed to
  prevent possible data loss.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 2 | 1 | 2 | ✅       |
| 1 | 1 | 2 | ❌       |

#### Scenario 2: Three-node cluster, network partition

A cluster with `instances: 3`, `synchronous.number: 1`, and
`dataDurability: required` experiences a network partition.

- If the operator can communicate with the primary, no failover occurs. The
  cluster can be impacted if the primary cannot reach any standby, since it
  won't commit transactions due to synchronous replication requirements.
- If the operator cannot reach the primary but can reach both replicas (R=2),
  failover is allowed. If the operator can reach only one replica (R=1),
  failover is not allowed, as the synchronous one may be the other one.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 2 | 1 | 2 | ✅       |
| 1 | 1 | 2 | ❌       |

#### Scenario 3: Five-node cluster, network partition

A cluster with `instances: 5`, `synchronous.number=2`, and
`dataDurability=required` experiences a network partition.

- If the operator can communicate with the primary, no failover occurs. The
  cluster can be impacted if the primary cannot reach at least two standbys,
  as since it won't commit transactions due to synchronous replication
  requirements.
- If the operator cannot reach the primary but can reach at least three
  replicas (R=3), failover is allowed. If the operator can reach only two
  replicas (R=2), failover is not allowed, as the synchronous one may be the
  other one.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 3 | 2 | 4 | ✅       |
| 2 | 2 | 4 | ❌       |

#### Scenario 4: Three-node cluster with remote synchronous replicas

A cluster with `instances: 3` and remote synchronous replicas defined in
`standbyNamesPre` or `standbyNamesPost`. We assume that the primary is failing.

This scenario requires an important consideration. Replicas listed in
`standbyNamesPre` or `standbyNamesPost` are not counted in
`R` (they cannot be promoted), but are included in `N` (they may have received
synchronous writes). So, if
`synchronous.number <= len(standbyNamesPre) + len(standbyNamesPost)`, failover
is not possible, as no local replica can be guaranteed to have the required
data. The operator prevents such configurations during validation, but some
invalid configurations are shown below for clarity.

**Example configurations:**

Configuration #1 (valid):
```yaml
instances: 3
postgresql:
  synchronous:
    method: any
    number: 2
    standbyNamesPre:
      - angus
```
In this configuration, when the primary fails, `R = 2` (the local replicas),
`W = 2`, and `N = 3` (2 local replicas + 1 remote), allowing failover.
In case of an additional replica failing (`R = 1`) failover is not allowed.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 3 | 2 | 4 | ✅       |
| 2 | 2 | 4 | ❌       |

Configuration #2 (invalid):
```yaml
instances: 3
postgresql:
  synchronous:
    method: any
    number: 1
    maxStandbyNamesFromCluster: 1
    standbyNamesPre:
      - angus
```
In this configuration, `R = 2` (the local replicas), `W = 1`, and `N = 3`
(2 local replicas + 1 remote).
Failover is not possible in this setup, so quorum failover can not be
enabled with this configuration.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 1 | 1 | 2 | ❌       |

Configuration #3 (invalid):
```yaml
instances: 3
postgresql:
  synchronous:
    method: any
    number: 1
    maxStandbyNamesFromCluster: 0
    standbyNamesPre:
      - angus
      - malcolm
```
In this configuration, `R = 0` (the local replicas), `W = 1`, and `N = 2`
(0 local replicas + 2 remote).
Failover is not possible in this setup, so quorum failover can not be
enabled with this configuration.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 0 | 1 | 2 | ❌       |

#### Scenario 5: Three-node cluster, preferred data durability, network partition

Consider a cluster with `instances: 3`, `synchronous.number=1`, and
`dataDurability=preferred` that experiences a network partition.

- If the operator can communicate with both the primary and the API server,
  the primary continues to operate, removing unreachable standbys from the
  `synchronous_standby_names` set.
- If the primary cannot reach the operator or API server, a quorum check is
  performed. The `FailoverQuorum` status cannot have changed, as the primary cannot
  have received new configuration. If the operator can reach both replicas,
  failover is allowed (`R=2`). If only one replica is reachable (`R=1`),
  failover is not allowed.

| R | W | N | Failover |
|:-:|:-:|:-:|:--------:|
| 2 | 1 | 2 | ✅       |
| 1 | 1 | 2 | ❌       |

[^1]: [Dynamo: Amazon’s highly available key-value store](https://www.amazon.science/publications/dynamo-amazons-highly-available-key-value-store)
