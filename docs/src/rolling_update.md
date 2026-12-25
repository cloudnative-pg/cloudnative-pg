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

## Supervised restarts

By default (`.spec.restartPolicy: unsupervised`), the operator restarts PostgreSQL
and rolls out the instance Pods as soon as it is needed. Restarting PostgreSQL
causes a short downtime: if you want to decide when it happens, set the
restart policy to `supervised`:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3
  restartPolicy: supervised
  storage:
    size: 1Gi
```

With the `supervised` policy, the operator applies everything that does not
need a restart, such as the configuration parameters that PostgreSQL can
reload, but it does not restart PostgreSQL and does not roll out the Pods by
itself. This includes the restarts needed to apply a change of the PostgreSQL
configuration, of the image, or of the Pod specification. The same is true for
the instance manager, which does not restart PostgreSQL by itself either.
The restart waits for you to authorize it.

:::note
    The `supervised` policy cannot be used together with the `supervised`
    `primaryUpdateStrategy`.
:::

The policy does not prevent the restarts that the operator cannot or must not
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

The column is empty for the clusters using the `unsupervised` policy. The `reason` and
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
restarts the cluster as it does with the `unsupervised` policy.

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

A restart is authorized when the time in the annotation is not before the time
the restart became pending. Every restart that is pending at that moment is
covered by the authorization. A restart that becomes necessary later needs a
new authorization.

:::warning
    Do not use the current time of your computer, unless you are sure that its
    clock is aligned with the one of the operator: an authorization older than
    the pending restart is ignored.
:::

A restart of the cluster or of a single instance that you explicitly request is
never held back by the `supervised` policy. Restarting an instance applies all
the changes that are pending on it: the `PendingRestart` condition goes back to
`False` once no instance has a pending change left.

### Updating the operator

The updates of the instance manager caused by a new version of the operator are
not subject to the restart policy. When
[in-place updates of the instance manager are enabled](installation_upgrade.md#in-place-updates-of-the-instance-manager),
they do not restart PostgreSQL, so they cause no downtime. When they are not,
the operator rolls out the Pods to replace the instance manager even if the
restart policy is `supervised`. For this reason, we recommend enabling in-place
updates for the clusters using the `supervised` policy.

### Switching back to `unsupervised`

When you change the restart policy from `supervised` to `unsupervised`, the operator
immediately performs the restarts that are pending.
