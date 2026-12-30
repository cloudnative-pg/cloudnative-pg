---
id: wal_archiving
sidebar_position: 190
title: WAL archiving
---

# WAL archiving
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

Write-Ahead Log (WAL) archiving in CloudNativePG is the process of continuously
shipping WAL files to a designated object store from the PostgreSQL primary.
These archives are essential for enabling Point-In-Time Recovery (PITR) and are
a foundational component for both object store and volume snapshot-based backup
strategies.

## Plugin-Based Architecture

CloudNativePG supports WAL archiving through a **plugin-based mechanism**,
defined via the [`spec.plugins`](cloudnative-pg.v1.md#clusterspec)
section of the `Cluster` resource.

Only **one plugin at a time** can be responsible for WAL archiving. This is
configured by setting the `isWALArchiver` field to `true` within the plugin
configuration. That plugin is the only one that archives WAL files: no other
plugin is asked to archive them, even if it is able to. If no plugin is marked
with `isWALArchiver`, WAL files are not archived.

The same plugin cannot be enabled more than once in `.spec.plugins`: the
`Cluster` is rejected if two enabled entries have the same `name`.

## Supported Plugins

Currently, the **Barman Cloud Plugin** is the only officially supported WAL
archiving plugin maintained by the CloudNativePG Community.
For full documentation, configuration options, and best practices, see the
[Barman Cloud Plugin documentation](https://cloudnative-pg.io/plugin-barman-cloud/docs/intro/).

## Removal Notice: Native Barman Cloud

CloudNativePG no longer archives WAL files natively through the
`.spec.backup.barmanObjectStore` field: CloudNativePG 1.31 was the last minor
release shipping this interface, which has been removed in 1.32.0.

A cluster that still defines `.spec.backup.barmanObjectStore` must be migrated
to the plugin-based architecture before upgrading the operator, as described in
["Removal of the native Barman Cloud support"](installation_upgrade.md#removal-of-the-native-barman-cloud-support).
Refer to the official guide for the transition:
[Migrating from Built-in CloudNativePG Backup](https://cloudnative-pg.io/plugin-barman-cloud/docs/migration/).

## Controlling WAL archiving

The `.spec.postgresql.walArchive` field controls whether and where PostgreSQL
archives WAL files, by setting the
[`archive_mode`](https://www.postgresql.org/docs/current/runtime-config-wal.html#GUC-ARCHIVE-MODE)
parameter on every instance of the cluster. It accepts the following values:

`auto` (default)
:   The cluster runs with `archive_mode = always` and the operator decides
    which instance archives: the primary of a primary cluster, or the
    designated primary of a replica cluster. Standbys skip archiving silently.
    If no plugin in `.spec.plugins` is marked with `isWALArchiver: true`,
    `archive_mode` is `off`, as there is nothing to consume the WAL files.
    Plugins that are not the WAL archiver, such as Klio or an OpenTelemetry
    plugin, do not change it.

`primary`
:   The cluster runs with `archive_mode = on`: only the primary of the whole
    topology archives WAL files. The designated primary of a replica cluster
    never archives. Use this value when a replica cluster shares the object
    store with its source cluster.

`off`
:   The cluster runs with `archive_mode = off` and does not archive WAL files.
    Point-in-time recovery and WAL-based backups cannot work in this case, and
    the operator warns you if a plugin is marked as the WAL archiver.

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3
  postgresql:
    walArchive: primary
```

:::info[Important]
`archive_mode` can only be changed at server start. Changing `walArchive`
therefore causes a rolling update of the cluster. With `auto`, marking the
first plugin as the WAL archiver, or removing the last one, also changes the
resulting `archive_mode` and causes a rolling update: set `primary` if you want
a stable value regardless of the plugin configuration.
:::

:::warning
The `cnpg.io/skipWalArchiving` annotation is deprecated. While present, it
behaves like `walArchive: off`, but only if `walArchive` is `auto`. If both are
set, the field wins and the operator emits a warning.
:::

## About the archive timeout

By default, CloudNativePG sets `archive_timeout` to `5min`, ensuring
that WAL files, even in case of low workloads, are closed and archived
at least every 5 minutes, providing a deterministic time-based value for
your Recovery Point Objective ([RPO](before_you_start.md#postgresql-terminology)).

Even though you change the value of the
[`archive_timeout` setting in the PostgreSQL configuration](https://www.postgresql.org/docs/current/runtime-config-wal.html#GUC-ARCHIVE-TIMEOUT),
our experience suggests that the default value set by the operator is suitable
for most use cases.
