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

## Approving rollouts

By default (`.spec.rolloutStrategy.approval: NotRequired`), the operator restarts
PostgreSQL and rolls out the instance Pods as soon as it is needed. Restarting
PostgreSQL causes a short downtime: if you want to decide when it happens, set
the approval to `BeforeRollout`:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3
  rolloutStrategy:
    approval: BeforeRollout
  storage:
    size: 1Gi
```

With the `BeforeRollout` approval, the operator applies everything that does not
need a restart, such as the configuration parameters that PostgreSQL can
reload, but it does not restart PostgreSQL and does not roll out the Pods by
itself. This includes the restarts needed to apply a change of the PostgreSQL
configuration, of the image, or of the Pod specification. The same is true for
the instance manager, which does not restart PostgreSQL by itself either.
The restart waits for you to authorize it.

:::note
    The `BeforeRollout` approval cannot be used together with the `supervised`
    `primaryUpdateStrategy`.
:::

The approval does not apply to the restarts that the operator cannot or must not
avoid: PostgreSQL restarting after a crash, the failover to a replica when the
primary is not healthy, and the Pods that Kubernetes evicts or deletes, for
example when a node is drained. Changes to the `resources` that can be applied
[in place](resource_management.md#in-place-resource-updates) do not restart
anything and are applied as usual.

### Checking if a restart is pending

The operator reports a pending restart in the `PendingRestart` condition of the
cluster, which is also shown in the `PendingRestart` column of
`kubectl get clusters`:

```console
$ kubectl get cluster cluster-example
NAME              AGE   INSTANCES   READY   STATUS                     PRIMARY             PENDINGRESTART
cluster-example   12m   3           3       Cluster in healthy state   cluster-example-1   True
```

The column is empty for the clusters that do not require approval. The `reason` and
the `message` of the condition tell what is pending, while
its `lastTransitionTime` is the moment the restart became needed:

```sh
kubectl get cluster cluster-example \
  -o jsonpath="{.status.conditions[?(@.type=='PendingRestart')]}"
```

### Authorizing a restart

The simplest way to authorize the pending restart is the `restart` command of
the [`cnpg` plugin](kubectl-plugin.md#restart):

```sh
kubectl cnpg restart cluster-example
```

When the cluster has a pending restart, the command authorizes it: the operator
then performs all the restarts that are pending, as in a regular rolling update,
replicas first and the primary last. When nothing is pending, the command
restarts the cluster as it does when approval is not required.

Use `kubectl cnpg restart --force cluster-example` to restart the whole cluster
even when a restart is pending, instead of authorizing it. In this case all the
instances are rolled out, and the Pod of the primary is recreated instead of
PostgreSQL being restarted in place. The option has no effect with the `auto`
policy.

You can also authorize the pending restart by setting the
`cnpg.io/restartAuthorizedAt` annotation of the cluster to the
`lastTransitionTime` of the `PendingRestart` condition, which is what the
plugin does:

```sh
kubectl annotate cluster cluster-example --overwrite \
  cnpg.io/restartAuthorizedAt="$(kubectl get cluster cluster-example \
    -o jsonpath="{.status.conditions[?(@.type=='PendingRestart')].lastTransitionTime}")"
```

A restart is authorized when the time in the annotation is equal to the time
the restart became pending. Every restart that is pending at that moment is
covered by the authorization. A restart that becomes necessary later needs a
new authorization.

:::warning
    Do not use the current time of your computer: an authorization that is not
    exactly the `lastTransitionTime` of the `PendingRestart` condition is
    ignored.
:::

A restart of the cluster or of a single instance that you explicitly request is
never held back by the approval. Restarting an instance applies all
the changes that are pending on it: the `PendingRestart` condition goes back to
`False` once no instance has a pending change left.

:::warning
    Do not explicitly request a restart of the cluster while a decrease of a hot
    standby sensitive parameter, such as `max_connections`, is pending: the two
    are not supported together. After the primary has restarted, the replicas
    need a second restart, which waits for the approval, and the
    `PendingRestart` condition stays `True` until you approve it. Approve the
    pending restart instead, which covers both steps.
:::

### Maintenance windows

Instead of authorizing each restart by hand, you can let the operator do it
inside weekly maintenance windows, by listing them in the
`.spec.maintenanceWindows` stanza of a cluster that requires the
`BeforeRollout` approval:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3

  rolloutStrategy:
    approval: BeforeRollout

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
  following day;
- `reservedHours`: the final hours of the window in which the operator does
  not authorize a restart, three by default (see below).

Days and times are in UTC. A window must last at least six hours, and its
reserved hours must be shorter than the window. Maintenance windows require
`.spec.rolloutStrategy.approval` to be `BeforeRollout`.

While a window is open, outside its reserved hours, the operator authorizes the
restart that is pending, exactly as if you had authorized it yourself: the
instances are then updated as described in
[Authorizing a restart](#authorizing-a-restart). Outside the windows, a pending
restart waits, the instances keep running as they are, and the
`PendingRestart` condition stays `True`. When the operator authorizes a
restart, it emits a `MaintenanceWindowApproval` event on the cluster.

The `kubectl cnpg status` command shows the pending restart and, when it is
waiting for a maintenance window, the moment that window opens:

```output
Pending restart
Reason:    Postgres needs a restart to apply some configuration changes
Since:     2026-12-18 10:00:00 +0000 UTC
Approval:  waiting for the next maintenance window, at 2026-12-19T02:00:00Z (in 16h0m0s; kubectl cnpg restart cluster-example to approve it now)
```

Once the operator has authorized a restart, it goes on until all the instances
are updated, even if the window ends in the meantime, so that the cluster is not
left with only a part of its instances updated. This is why the last hours of a
window are reserved: they leave time to the updates in progress to complete.
A change that requires a restart and is made while an update is in progress
becomes part of it, and does not wait for the next window. An update in
progress has no time limit: when it cannot complete, for example because an
instance does not become ready, the cluster keeps waiting for it.

To apply a pending restart without waiting for a window, authorize it as
described above: the manual authorization keeps working with maintenance
windows, whatever the time. To prevent the operator from authorizing a restart,
remove the `maintenanceWindows` stanza, or change the windows so that none is
open, before the restart becomes pending: an authorization already given
cannot be withdrawn.

The operator records its authorization in the `status.restartAuthorizedAt`
field of the cluster, and never changes the `cnpg.io/restartAuthorizedAt`
annotation, which is meant for you. Either of them authorizes the pending
restart.

All the clusters sharing a maintenance window start their updates when it
opens. To spread them, set the `CLUSTERS_ROLLOUT_DELAY` and
`INSTANCES_ROLLOUT_DELAY` options in the
[operator configuration](operator_conf.md#available-options).

:::info[Important]
    Maintenance windows only decide when a pending restart is authorized, so
    they do not apply to what is not subject to approval:
    a restart that you explicitly request, the
    [update of the operator](#updating-the-operator), the in-place resize of
    the resources of the Pods, and a
    [major version upgrade](#major-version-upgrades). An instance that is
    created outside a window, for example to replace a failed one or to scale
    up the cluster, uses the current definition of the cluster, including the
    new PostgreSQL and extension images that are waiting for a window.
:::

### Updating the operator

The updates of the instance manager caused by a new version of the operator are
not subject to approval. When
[in-place updates of the instance manager are enabled](installation_upgrade.md#in-place-updates-of-the-instance-manager),
they do not restart PostgreSQL, so they cause no downtime. When they are not,
the operator rolls out the Pods to replace the instance manager even if the
approval is `BeforeRollout`. For this reason, we recommend enabling in-place
updates for the clusters requiring approval.

### Major version upgrades

An [offline in-place major upgrade](postgres_upgrades.md#offline-in-place-major-upgrades)
is not subject to approval. As soon as you request a higher major version, the
operator stops all the Pods of the cluster, replicas included, and starts the
upgrade, even if the approval is `BeforeRollout`. While the upgrade is running,
the `PendingRestart` condition is not updated. For the same reason, it does not
wait for a [maintenance window](#maintenance-windows) either.

:::warning
    Changing the image of a cluster to a new major version is not gated like
    the other image changes. Plan the downtime of the whole cluster before
    editing the image name or the image catalog.
:::

### Switching back to `NotRequired`

When you change the approval from `BeforeRollout` to `NotRequired`, the operator
immediately performs the restarts that are pending.
