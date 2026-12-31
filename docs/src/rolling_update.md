---
id: rolling_update
sidebar_position: 150
title: Rolling updates
---

# Rolling updates
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

The operator allows you to change the PostgreSQL version used in a cluster
while applications continue running against it.

Rolling upgrades are triggered when:

- you change the `imageName` attribute in the cluster specification;

- you change the list of extension images in the `.spec.postgresql.extensions`
  stanza of the cluster specification;

- the [image catalog](image_catalog.md) is updated with a new image for the
  major version used by the cluster;

- a change in the PostgreSQL configuration requires a restart to apply;

- you change the `Cluster` `.spec.resources` values;

- the operator is updated, ensuring Pods run the latest instance manager
  (unless [in-place updates are enabled](installation_upgrade.md#in-place-updates-of-the-instance-manager)).

During a rolling upgrade, the operator upgrades all replicas one Pod at a time,
starting from the one with the highest serial.

The primary is always the last node to be upgraded.

Rolling updates are configurable and can be either entirely automated
(`unsupervised`) or requiring human intervention (`supervised`).

The upgrade keeps the CloudNativePG identity, without re-cloning the
data. Pods will be deleted and created again with the same PVCs and a new
image, if required.

During the rolling update procedure, each service's endpoint moves to reflect the
cluster's status, so that applications can ignore the node that is being
updated.

## Automated updates (`unsupervised`)

When `primaryUpdateStrategy` is set to `unsupervised`, the rolling update
process is managed by Kubernetes and is entirely automated. Once the replicas
have been upgraded, the selected `primaryUpdateMethod` operation will be executed
on the primary. Unsupervised update is the default behavior.

The `primaryUpdateMethod` option accepts one of the following values:

- `restart`: if possible, perform an automated restart of the pod where the
  primary instance is running. Otherwise, the restart request is ignored and a
  switchover issued. This is the default behavior.

- `switchover`: a switchover operation is automatically performed, setting the
  most aligned replica as the new target primary, and shutting down the former
  primary pod.

:::warning
    When `primaryUpdateMethod` is set to `switchover`, you cannot change the
    image name and PostgreSQL configuration parameters at the same time. The
    operator will reject such updates with a validation error. If you need to
    update both the image and the configuration, you must perform these changes
    sequentially: update the image first, wait for the rolling update to
    complete, then update the configuration (or vice versa). This restriction
    exists because configuration changes tied to a new image version could cause
    PostgreSQL to fail if applied to pods still running the old image during the
    switchover process.
:::

There's no one-size-fits-all configuration for the update method, as that
depends on several factors like the actual workload of your database, the
requirements in terms of [RPO](before_you_start.md#postgresql-terminology) and
[RTO](before_you_start.md#postgresql-terminology), whether your PostgreSQL architecture is shared
or shared nothing, and so on.

Indeed, since PostgreSQL is a primary/standby architecture database management
system, the update process inevitably generates a downtime for your
applications. One important aspect to consider for your context is the time it
takes for your pod to download the new PostgreSQL container image, as that
depends on your Kubernetes cluster settings and specifications. The
`switchover` method makes sure that the promoted instance already runs the
target image version of the container. The `restart` method instead might require
to download the image from the origin registry after the primary pod has been
shut down. It is up to you to determine whether, for your database, it is best
to use `restart` or `switchover` as part of the rolling update procedure.

## Manual updates (`supervised`)

When `primaryUpdateStrategy` is set to `supervised`, the rolling update process
is suspended immediately after all replicas have been upgraded.

This phase can only be completed with either a manual switchover or an in-place
restart. Keep in mind that image upgrades can not be applied with an in-place restart, 
so a switchover is required in such cases.

You can trigger a switchover with:

```bash
kubectl cnpg promote [cluster] [new_primary]
```

You can trigger a restart with:

```bash
kubectl cnpg restart [cluster] [current_primary]
```

You can find more information in the [`cnpg` plugin page](kubectl-plugin.md).

## Maintenance windows

By default, the operator updates the instances as soon as an update is
required. You can instead confine the updates to weekly maintenance windows by
listing them in the `.spec.maintenanceWindows` stanza of the cluster:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3

  maintenanceWindows:
    - daysOfWeek: [0, 6]
      startAt: "02:00"
      endAt: "08:00"
    - daysOfWeek: [3]
      startAt: "22:00"
      endAt: "04:00"
      reservedHours: 2

  storage:
    size: 1Gi
```

Each window is defined by:

- `daysOfWeek`: the days in which the window starts, where `0` is Sunday and
  `6` is Saturday;
- `startAt` and `endAt`: the times of the day, as `HH:MM`, at which the window
  starts and ends; when `endAt` is not after `startAt`, the window ends on the
  following day.

Days and times are in UTC. A window must last at least six hours.

Outside the maintenance windows, with the exception of an update already in
progress described below, the operator starts none of the following
operations, and leaves the instances running as they are:

- the rollout of an instance, for any of the reasons listed at the beginning
  of this page, including a restart requested with `kubectl cnpg restart`;
- the restart of the primary required by a decrease of the PostgreSQL
  parameters that standbys depend on, such as `max_connections`;
- an [offline in-place major upgrade](postgres_upgrades.md#offline-in-place-major-upgrades),
  which starts only if the cluster is also healthy.

A new PostgreSQL image, or a new image of an extension, is not used before
an update is allowed to start either: an instance created in the meantime,
for example to replace a lost one or to scale up, runs the same PostgreSQL
and extension images as the others.

An update starts in the first part of a window. Its last hours are reserved
to complete the updates in progress, and no update starts in them: they are
three by default, and you can change them with `reservedHours`, which must
be shorter than the window.

Once the operator has started to update the instances of a cluster, it goes
on until all of them are updated, even if the window ends in the meantime,
so that the cluster is not left with only a part of its instances updated.
While that happens the cluster reports the `UpdateInProgress` condition.
A change that requires a rollout and is requested in the meantime becomes
part of the update in progress, and does not wait for the next window. A new
PostgreSQL or extension image waits for it instead.

An update in progress has no time limit. When it cannot complete, for
example because an instance does not become ready, the cluster keeps
reporting the `UpdateInProgress` condition, and a change that requires a
rollout is still applied outside the windows, until no instance is left to
update.

While an update is waiting, the cluster stays healthy and reports the
`UpdatePostponed` condition, whose message contains the start of the window
the update is waiting for. The `kubectl cnpg status` command shows it too:

```bash
kubectl get cluster cluster-example \
  -o jsonpath='{.status.conditions[?(@.type=="UpdatePostponed")].message}'
```

The moment the operator last started to use a new image, or started the
rollout of an instance, is available in `.status.lastUpdateTimestamp`.

Maintenance windows require the `unsupervised` primary update strategy with
the `restart` method.

:::info[Important]
    Maintenance windows only defer operations on running instances. An instance
    that is created outside a window, for example to replace a failed one or
    to scale up the cluster, uses the current definition of the cluster,
    including the containers added by the plugins. The only exception is
    the PostgreSQL and extension images, as described above. The
    [in-place update of the instance manager](installation_upgrade.md#in-place-updates-of-the-instance-manager)
    and the in-place resize of the resources of the Pods do not restart
    PostgreSQL, and do not wait for a window either.
:::

:::warning
    After the upgrade of the operator from a version that does not support
    maintenance windows, an instance keeps running the previous instance
    manager until it is rolled out, or until its instance manager is updated
    in place. Until then, a primary restarts by itself as soon as the
    PostgreSQL parameters that standbys depend on are decreased, without
    waiting for a window.
:::

All the clusters sharing a maintenance window start their updates when it
opens. To spread them, set the `CLUSTERS_ROLLOUT_DELAY` and
`INSTANCES_ROLLOUT_DELAY` options in the
[operator configuration](operator_conf.md#available-options).

To apply an update without waiting for the next window, remove the
`maintenanceWindows` stanza or change it to include the current time.
