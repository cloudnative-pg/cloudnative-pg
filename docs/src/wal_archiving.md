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

## About the archive timeout

By default, CloudNativePG sets `archive_timeout` to `5min`, ensuring
that WAL files, even in case of low workloads, are closed and archived
at least every 5 minutes, providing a deterministic time-based value for
your Recovery Point Objective ([RPO](before_you_start.md#postgresql-terminology)).

Even though you change the value of the
[`archive_timeout` setting in the PostgreSQL configuration](https://www.postgresql.org/docs/current/runtime-config-wal.html#GUC-ARCHIVE-TIMEOUT),
our experience suggests that the default value set by the operator is suitable
for most use cases.
