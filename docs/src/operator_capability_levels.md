---
id: operator_capability_levels
sidebar_position: 490
title: Operator capability levels
---

# Operator capability levels
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

These capabilities were implemented by CloudNativePG,
classified using the
[Operator SDK definition of Capability Levels](https://operatorframework.io/operator-capabilities/)
framework.

![Operator Capability Levels](./images/operator-capability-level.png)

:::info[Important]
    Based on the [Operator Capability Levels model](operator_capability_levels.md),
    you can expect a "Level V - Auto Pilot" set of capabilities from the
    CloudNativePG operator.
:::

Each capability level is associated with a certain set of management features the operator offers:

1. Basic install
2. Seamless upgrades
3. Full lifecycle
4. Deep insights
5. Auto pilot

:::note
    We consider this framework as a guide for future work and implementations in the operator.
:::

## Level 1: Basic install

Capability level 1 involves installing and configuring the
operator. This category includes usability and user experience
enhancements, such as improvements in how you interact with the
operator and a PostgreSQL cluster configuration.

:::info[Important]
    We consider information security part of this level.
:::

### Operator deployment via declarative configuration

The operator is installed in a declarative way using a Kubernetes manifest that
defines the core `CustomResourceDefinition` objects required to manage the
PostgreSQL lifecycle. These include:

- **Configuration & Topology:** `Cluster`, `Pooler`, `ImageCatalog`, and
  `ClusterImageCatalog`.
- **Identity & Schema:** `DatabaseRole` and `Database`.
- **Business Continuity:** `Backup`, `ScheduledBackup`, `Publication`, and
  `Subscription`.
- **Runtime Orchestration:** `FailoverQuorum` (used by the operator for
  consensus during automated failover).

### PostgreSQL cluster deployment via declarative configuration

You define a PostgreSQL cluster (operand) using the `Cluster` custom resource
in a fully declarative way. The PostgreSQL version is determined by the operand
container image defined in the CR, which is automatically fetched from the
requested registry.

The operator orchestrates the deployment by creating and managing standard
Kubernetes resources (`Pod`, `Service`, `Secret`, `ConfigMap`,
`PersistentVolumeClaim`, `PodDisruptionBudget`, `ServiceAccount`,
`RoleBinding`, and `Role`), and reconciles user-defined CNPG resources such as
`Database` and `DatabaseRole` to ensure the database environment matches the
desired state.

You can optionally provide a pre-existing ServiceAccount for both `Cluster` and
`Pooler` resources. This shared ServiceAccount support enables seamless
integration with cloud-native identity providers allowing you to manage IAM
roles and permissions at the infrastructure level rather than on a per-cluster
basis.

### Override of operand images through the CRD

The operator supports any operand container image containing PostgreSQL.
While it defaults to the latest stable minor version of the most recent
community-supported major version on `ghcr.io`, you can override this by
setting the `.spec.imageName` attribute in the `Cluster` resource.
This direct method supports `imagePullSecrets` for private registries and
allows the use of both tags and SHA256 digests to ensure container
immutability.

Alternatively, you can leverage [image catalogs](image_catalog.md) to manage
images more effectively by simply referencing a PostgreSQL major version.
This approach is superior for production environments because it centralizes
the management of your image supply chain.

Beyond just the core PostgreSQL engine, image catalogs now allow you to define
[extension volumes](imagevolume_extensions.md) alongside the operand image,
ensuring that the database and its associated modules are always compatible,
version-aligned, and treated as a single cohesive unit across your entire
infrastructure.
The same catalog mechanism also governs [PgBouncer](connection_pooling.md)
pooler images, making image catalogs a unified supply-chain primitive across
the entire PostgreSQL stack managed by the operator.

### Labels and annotations

You can configure the operator to support inheriting labels and annotations
that are defined in a cluster's metadata. The goal is to improve the organization
of the CloudNativePG deployment in your Kubernetes infrastructure.

### Self-contained instance manager

Instead of relying on an external tool to
coordinate PostgreSQL instances in the Kubernetes cluster pods,
such as Patroni or Stolon, the operator
injects the operator executable inside each pod, in a file named
`/controller/manager`. The application is used to control the underlying
PostgreSQL instance and to reconcile the pod status with the instance
based on the PostgreSQL cluster topology. The instance manager also starts a
web server that's invoked by the `kubelet` for probes. Unix signals invoked
by the `kubelet` are filtered by the instance manager. Where appropriate, they're
forwarded to the `postgres` process for fast and controlled reactions to
external events. The instance manager is written in Go and has no external
dependencies.

### Storage configuration

Storage is a critical component in a database workload. Taking advantage of the
Kubernetes native capabilities and resources in terms of storage, the
operator gives you enough flexibility to choose the right storage for your
workload requirements, based on what the underlying Kubernetes environment
can offer. This implies choosing a particular storage class in
a public cloud environment or fine-tuning the generated PVC through a
PVC template in the CR's `storage` parameter.

For better performance and finer control, you can also choose to host your
cluster's write-ahead log (WAL, also known as `pg_wal`) on a separate volume,
preferably on different storage.
The ["Benchmarking"](benchmarking.md) section of the documentation provides
detailed instructions on benchmarking both storage and the database before
production. It relies on the `cnpg` plugin to ensure optimal performance and
reliability.

### Replica configuration

The operator detects replicas in a cluster
through a single parameter, called `instances`. If set to `1`, the cluster
comprises a single primary PostgreSQL instance with no replica. If higher
than `1`, the operator manages `instances -1` replicas, including high
availability (HA) through automated failover and rolling updates through
switchover operations.

CloudNativePG manages replication slots for all replicas in the
high-availability cluster. It also supports user-defined physical replication
slots on the primary and enables logical decoding failover—natively for
PostgreSQL 17 and later using `sync_replication_slots`, and through the
`pg_failover_slots` extension for earlier versions.

### Service Configuration

By default, CloudNativePG creates three Kubernetes [services](service_management.md)
for applications to access the cluster via the network:

- One pointing to the primary for read/write operations.
- One pointing to replicas for read-only queries.
- A generic one pointing to any instance for read operations.

You can disable the read-only and read services via configuration.
Additionally, you can leverage the service template capability
to create custom service resources, including load balancers, to access
PostgreSQL outside Kubernetes. This is particularly useful for DBaaS purposes.

### Dynamic network access control via pod selectors

CloudNativePG supports the declarative definition of `podSelectorRefs` to
manage `pg_hba.conf` rules dynamically. By using label selectors to identify
client pods, the operator automatically resolves their ephemeral IP addresses
and updates the PostgreSQL host-based authentication rules accordingly. This
ensures that only authorized workloads in the same namespace can connect to the
database, eliminating the need for manual IP management or static CIDR ranges.

### Database configuration

The operator is designed to bootstrap a PostgreSQL cluster with a single
database. The operator transparently manages network access to the cluster
through three Kubernetes services provisioned and managed for read-write,
read, and read-only workloads.
Using the convention-over-configuration approach, the operator creates a
database called `app`, by default owned by a regular Postgres user with the
same name. You can specify both the database name and the user name, if
required, as part of the bootstrap.
In a new cluster, the application database and the `postgres` and `template1`
databases are closed to `PUBLIC` by default: other roles need to be granted
`CONNECT`. The same applies to the databases created from a `Database`
resource. See
[Managing Database Permissions](declarative_database_management.md#managing-database-permissions)
for details.

Additional databases can be created or managed via
[declarative database management](declarative_database_management.md) using
the `Database` CRD, also supporting extensions, schemas, foreign data wrappers
(FDW), foreign servers, and the privileges granted on the database itself.

Although no configuration is required to run the cluster, you can customize
both PostgreSQL runtime configuration and PostgreSQL host-based
authentication rules in the `postgresql` section of the CR.

### Configuration of Postgres roles, users, and groups

CloudNativePG supports
[comprehensive management of PostgreSQL roles, users, and groups](declarative_role_management.md)
through two declarative methods:

- The `DatabaseRole` CRD (Recommended): A standalone resource for granular lifecycle
  management. It includes a `databaseRoleReclaimPolicy` (supporting `retain` or
  `delete`) to define whether the database role should be dropped when the
  Kubernetes resource is removed.

- The `managed` stanza: For simpler requirements, roles can be defined inline
  within the `.spec.managed.roles` section of the `Cluster` resource.

Both methods provide automated reconciliation of role attributes (e.g.,
`login`, `superuser`, `connectionLimit`) and secure, versioned password
management via Kubernetes Secrets. Passwords are SCRAM-SHA-256 encoded
operator-side before they are sent to PostgreSQL, so the cleartext value never
reaches the server log or extensions.

A `DatabaseRole` states how the password is managed through a single
`password.mode` field, and can have the operator generate it into a Secret it
owns and rotate it on a schedule. It can also request a TLS client certificate
that the operator generates and renews automatically, enabling password-free
`cert` authentication.

### Configuration of Postgres extensions

CloudNativePG provides declarative support for managing PostgreSQL extensions
by mounting them as read-only [extension volumes](imagevolume_extensions.md) in
each pod. Since version 1.29, the recommended approach is to leverage [image
catalogs](image_catalog.md), which allow the operator to automatically resolve
image references and directory paths based on the PostgreSQL version.
Image volumes require the `extension_control_path` parameter (PostgreSQL 18+)
and the `ImageVolume` feature (Kubernetes 1.35+).
If these requirements are not met, extensions must be included directly in the
operand image.
Once available on the system, the [`Database` resource](declarative_database_management.md#managing-extensions-in-a-database)
automates the `CREATE EXTENSION` SQL lifecycle.

### Pod security standards

For InfoSec requirements, the operator doesn't require privileged mode for
any container. It enforces a read-only root filesystem to guarantee containers
immutability for both the operator and the operand pods. It also explicitly
sets the required security contexts.

### Affinity

The cluster's `affinity` section enables fine-tuning of how pods and related
resources, such as persistent volumes, are scheduled across the nodes of a
Kubernetes cluster. In particular, the operator supports:

- Pod affinity and anti-affinity
- Node selector
- Taints and tolerations

### Topology spread constraints

The cluster's `topologySpreadConstraints` section enables additional control of
scheduling pods across topologies, enhancing what affinity and
anti-affinity can offer.

### Command-line interface

CloudNativePG doesn't have its own command-line interface.
It relies on the best command-line interface for Kubernetes, kubectl,
by providing a plugin called `cnpg`. This plugin enhances and simplifies your PostgreSQL
cluster management experience.

### Current status of the cluster

The operator continuously updates the status section of the CR with the
observed status of the cluster. The entire PostgreSQL cluster status is
continuously monitored by the instance manager running in each pod. The
instance manager is responsible for applying the required changes to the
controlled PostgreSQL instance to converge to the required status of
the cluster. (For example, if the cluster status reports that pod `-1` is the
primary, pod `-1` needs to promote itself while the other pods need to follow
pod `-1`.) The same status is used by the `cnpg` plugin for kubectl to provide
details.

### Operator's certification authority

The operator creates a certification authority for itself.
It creates and signs with the operator certification authority a leaf certificate
for the webhook server to use. This certificate ensures safe communication between the
Kubernetes API server and the operator.

### Cluster's certification authority

The operator creates a certification authority for every PostgreSQL
cluster. This certification authority is used to issue and renew TLS certificates for clients' authentication,
including streaming replication standby servers (instead of passwords).
Support for a custom certification authority for client certificates is
available through secrets, which also includes integration with cert-manager.
Certificates can be issued with the `cnpg` plugin for kubectl.

### TLS connections

The operator transparently and natively supports TLS/SSL connections
to encrypt client/server communications for increased security using the
cluster's certification authority.
Support for custom server certificates is available through secrets, which also
includes integration with cert-manager.

### Certificate authentication for streaming replication

To authorize streaming replication connections from the standby servers,
the operator relies on TLS client certificate authentication. This method is used
instead of relying on a password (and therefore a secret).

### Continuous configuration management

The operator enables you to apply changes to the `Cluster` resource YAML
section of the PostgreSQL configuration. Depending on the configuration option,
it also makes sure that all instances are properly reloaded or restarted.

:::note
    Changes with `ALTER SYSTEM` aren't detected, meaning
    that the cluster state isn't enforced.
:::

### Import of existing PostgreSQL databases

The operator provides a declarative way to import existing
Postgres databases in a new CloudNativePG cluster in Kubernetes, using
offline migrations.
The same feature also covers offline major upgrades of PostgreSQL databases.
Offline means that applications must stop their write operations at the source
until the database is imported.
The feature extends the `initdb` bootstrap method to create a new PostgreSQL
cluster using a logical snapshot of the data available in another PostgreSQL
database. This data can be accessed by way of the network through a superuser
connection. Import is from any supported version of Postgres. It relies on
`pg_dump` and `pg_restore` being executed from the new cluster primary
for all databases that are part of the operation and, if requested, for roles.

### PostGIS clusters

CloudNativePG supports the installation of clusters with the [PostGIS](postgis.md)
open source extension for geographical databases. This extension is one of the most popular
extensions for PostgreSQL.

### Basic LDAP authentication for PostgreSQL

The operator allows you to configure LDAP authentication for your PostgreSQL
clients, using either the *simple bind* or *search+bind* mode, as described in
the [LDAP authentication section of the PostgreSQL documentation](https://www.postgresql.org/docs/current/auth-ldap.html).

### Multiple installation methods

The operator can be installed through a Kubernetes manifest by way of `kubectl
apply`, to be used in a traditional Kubernetes installation in public
and private cloud environments. CloudNativePG also supports
installation by way of a Helm chart or OLM bundle from OperatorHub.io.

### Convention over configuration

The operator supports the convention-over-configuration paradigm, deciding
standard default values while allowing you to override them and customize
them. You can specify a deployment of a PostgreSQL cluster using
the `Cluster` CRD in a couple of lines of YAML code.

## Level 2: Seamless upgrades

Capability level 2 is about enabling updates of the operator and the actual
workload, in this case PostgreSQL servers. This includes PostgreSQL minor
release updates (security and bug fixes normally) as well as major online
upgrades.

### Operator Upgrade

Upgrading the operator is seamless and can be done as a new deployment. After
upgrading the controller, a rolling update of all deployed PostgreSQL clusters
is initiated. You can choose to update all clusters simultaneously or
distribute their upgrades over time.

Thanks to the instance manager's injection, upgrading the operator does not
require changes to the operand, allowing the operator to manage older versions
of it.

Additionally, CloudNativePG supports [in-place updates of the instance manager](installation_upgrade.md#in-place-updates-of-the-instance-manager)
following an operator upgrade. In-place updates do not require a rolling update
or a subsequent switchover of the cluster.

### Upgrade of the managed workload

The operand is upgraded through a declarative approach by updating the
`Cluster` resource, specifically via the `.spec.imageName` parameter or by
updating the version reference in an [image catalog](image_catalog.md).
This process is typically triggered by security patches or new PostgreSQL minor
versions. In clusters with standby servers, the operator performs a rolling
update starting with the replicas; it deletes the existing pods and replaces
them with new ones using the updated image while reusing the underlying
storage. Depending on the `primaryUpdateStrategy`, the operator can
automatically perform a switchover before updating the former primary
(`unsupervised`) or wait for a manual switchover initiated by the user via the
`cnpg` plugin (`supervised`).
This strategy allows organizations to balance business requirements against the
brief downtime, ranging from seconds to minutes depending on workload, required
for the switchover.

### Offline In-Place Major Upgrades of PostgreSQL

CloudNativePG supports declarative offline in-place major upgrades when a new
operand container image with a higher PostgreSQL major version is applied.
This upgrade can be triggered by updating the `.spec.imageName` directly or by
selecting a higher major version within an image catalog. The use of image
catalogs is particularly beneficial here, as it ensures that any associated
[extension volumes](imagevolume_extensions.md) are simultaneously updated to
versions compatible with the new PostgreSQL major version.

During the process, the operator shuts down all cluster pods to maintain data
consistency and initiates a job to validate upgrade conditions and execute
`pg_upgrade`. This job creates the necessary new directories for `PGDATA`, WAL
files, and tablespaces before re-creating the replicas. This structured
workflow provides a reliable path for major version transitions and supports
automatic rollback cleanup when the user reverts the image after a failure.
Clusters that use Image Volume extensions are also supported: the source- and
target-version extension images are mounted side by side during the upgrade
job, so the old server keeps its libraries and a failed upgrade reverts
cleanly.

### Display cluster availability status during upgrade

At any time, convey the cluster's high availability status, for example,
`Setting up primary`, `Creating a new replica`, `Cluster in healthy state`,
`Switchover in progress`, `Failing over`, `Upgrading cluster`, and `Upgrading
Postgres major version`.

## Level 3: Full lifecycle

Capability level 3 requires the operator to manage aspects of business
continuity and scalability.

*Disaster recovery* is a business continuity component that requires
that both backup and recovery of a database work correctly. While as a
starting point, the goal is to achieve [RPO](before_you_start.md#postgresql-terminology) < 5
minutes, the long-term goal is to implement RPO=0 backup solutions. *High
availability* is the other important component of business continuity. Through
PostgreSQL native physical replication and hot standby replicas, it allows the
operator to perform failover and switchover operations. This area includes
enhancements in:

- Control of PostgreSQL physical replication, such as synchronous replication,
  (cascading) replication clusters, and so on
- Connection pooling, to improve performance and control through a
  connection pooling layer with pgBouncer

### PostgreSQL WAL archive

The operator supports PostgreSQL continuous archiving of WAL files
to an object store (AWS S3 and S3-compatible, Azure Blob Storage, Google Cloud
Storage, and gateways like MinIO).

WAL archiving is defined at the cluster level, declaratively, through the
`backup` parameter in the cluster definition. This is done by specifying an S3 protocol
destination URL (for example, to point to a specific folder in an AWS S3
bucket) and, optionally, a generic endpoint URL.

WAL archiving, a prerequisite for continuous backup, doesn't require any further
user action. The operator transparently sets
the `archive_command` to rely on `barman-cloud-wal-archive` to ship WAL
files to the defined endpoint. You can decide the compression algorithm,
as well as the number of parallel jobs to concurrently upload WAL files
in the archive. In addition, `Instance Manager` checks
the correctness of the archive destination by performing the `barman-cloud-check-wal-archive`
command before beginning to ship the first set of WAL files.

### PostgreSQL Backups

CloudNativePG provides a pluggable interface (CNPG-I) for managing
application-level backups using PostgreSQL’s native physical backup
mechanisms—namely base backups and continuous WAL archiving. This
design enables flexibility and extensibility while ensuring consistency and
performance.

The CloudNativePG Community officially supports the [Barman Cloud Plugin](https://cloudnative-pg.io/plugin-barman-cloud/),
which enables continuous physical backups to object stores, along with full and
Point-In-Time Recovery (PITR) capabilities.

In addition to CNPG-I plugins, CloudNativePG also natively supports backups
using Kubernetes volume snapshots, when supported by the underlying storage
class and CSI driver.

You can initiate base backups in two ways:

- On-demand, using the `Backup` custom resource
- Scheduled, using the `ScheduledBackup` custom resource, with a cron-like
  schedule format

Volume snapshots leverage the Kubernetes API and are particularly effective for
very large databases (VLDBs) due to their speed and storage efficiency.

Both volume snapshots and CNPG-I-based backups support:

- Hot backups: Taken while PostgreSQL is running, ensuring minimal
  disruption.
- Cold backups: Performed by temporarily stopping PostgreSQL to ensure a
  fully consistent snapshot, when required.

### Backups from a standby

The operator supports offloading base backups onto a standby without impacting
the [RPO](before_you_start.md#postgresql-terminology) of the database. This allows resources to
be preserved on the primary, in particular I/O, for standard database
operations.

### Full restore from a backup

The operator enables you to bootstrap a new cluster (with its settings)
starting from an existing and accessible backup, either on a volume snapshot,
or in an object store, or via a plugin.

Once the bootstrap process is completed, the operator initiates the instance in
recovery mode. It replays all available WAL files from the specified archive,
exiting recovery and starting as a primary.
Subsequently, the operator clones the requested number of standby instances
from the primary.
CloudNativePG supports parallel WAL fetching from the archive.

### Point-in-time recovery (PITR) from a backup

The operator enables you to create a new PostgreSQL cluster by recovering
an existing backup to a specific point in time, defined with a timestamp, a
label, or a transaction ID. This capability is built on top of the full restore
one and supports all the options available in
[PostgreSQL for PITR](https://www.postgresql.org/docs/current/runtime-config-wal.html#RUNTIME-CONFIG-WAL-RECOVERY-TARGET).

### Zero-Data-Loss Clusters Through Synchronous Replication

CloudNativePG enables *zero-data-loss (RPO=0)* high-availability clusters by
combining synchronous replication with optional [failover quorum](failover.md#failover-quorum-quorum-based-failover):
you can define how many synchronous standby replicas must be available at any
given time, ensuring that failover only proceeds when data is safely
replicated.
Both quorum-based and priority-based synchronous replication are supported, and
the operator provides full flexibility in configuring the
`synchronous_standby_names` setting to match your durability and performance
requirements.
The selection of the synchronous standbys can also be restricted to instances
in a failure domain different from the primary's, such as another availability
zone, so that a single-zone outage doesn't affect the primary and all its
synchronous replicas at once. See
[Failure Domain-Aware Synchronous Replication](replication.md#failure-domain-aware-synchronous-replication).

### Replica clusters

Establish a robust cross-Kubernetes cluster topology for PostgreSQL clusters,
harnessing the power of native streaming and cascading replication. With the
`replica` option, you can configure an autonomous cluster to consistently
replicate data from another PostgreSQL source of the same major version. This
source can be located anywhere, provided you have access to a WAL archive for
fetching WAL files or a direct streaming connection via TLS between the two
endpoints.

Notably, the source PostgreSQL instance can exist outside the Kubernetes
environment, whether in a physical or virtual setting.

Replica clusters can be instantiated through various methods, including volume
snapshots, a recovery object store (using the Barman Cloud backup format),
or streaming using `pg_basebackup`. Both WAL file shipping and WAL streaming
are supported. The deployment of replica clusters significantly elevates the
business continuity posture of PostgreSQL databases within Kubernetes,
extending across multiple data centers and facilitating hybrid and multi-cloud
setups. (While anticipating Kubernetes federation native capabilities, manual
switchover across data centers remains necessary.)

Additionally, the flexibility extends to creating delayed replica clusters
intentionally lagging behind the primary cluster. This intentional lag aims to
minimize the Recovery Time Objective ([RTO](before_you_start.md#postgresql-terminology)) in the
event of unintended errors, such as incorrect `DELETE` or `UPDATE` SQL operations.

### Distributed Database Topologies

Leverage replica clusters to
define [distributed database topologies](replica_cluster.md#distributed-topology)
for PostgreSQL that span across various Kubernetes clusters, facilitating hybrid
and multi-cloud deployments. With CloudNativePG, you gain powerful capabilities,
including:

- **Declarative Primary Control**: Easily specify which PostgreSQL cluster acts
  as the primary.
- **Seamless Primary Switchover**: Effortlessly demote the current primary and
  promote another PostgreSQL cluster, typically located in a different region,
  without needing to re-clone the former primary.

This setup can efficiently operate across two or more regions, can rely entirely
on object stores for replication, and guarantees a maximum RPO (Recovery Point
Objective) of 5 minutes. This advanced feature is uniquely provided by
CloudNativePG, ensuring robust data integrity and continuity across diverse
environments.

### Tablespace support

CloudNativePG seamlessly integrates robust support for PostgreSQL tablespaces
by facilitating the declarative definition of individual persistent volumes.
This innovative feature empowers you to efficiently distribute I/O operations
across a diverse array of storage devices. Through the transparent
orchestration of tablespaces, CloudNativePG enhances the performance and
scalability of PostgreSQL databases, ensuring a streamlined and optimized
experience for managing large scale data storage in cloud-native environments.
Support for temporary tablespaces is also included.

### Customizable Startup, Liveness, and Readiness Probes

CloudNativePG configures startup, liveness, and readiness probes for PostgreSQL
containers, which are managed by the Kubernetes kubelet. These probes interact
with the `/startupz`, `/healthz`, and `/readyz` endpoints exposed by
the instance manager's web server to monitor the Pod's health and readiness.

All probes are configured with default settings but can be fully customized to
meet specific needs, allowing for fine-tuning to align with your environment
and workloads.

For detailed configuration options and advanced usage,
refer to the [Postgres instance manager](instance_manager.md) documentation.

### Rolling deployments

The operator supports rolling deployments to minimize the downtime. If a
PostgreSQL cluster is exposed publicly, the service load-balances the
read-only traffic only to available pods during the initialization or the
update.

### Scale up and down of replicas

The operator allows you to scale up and down the number of instances in a
PostgreSQL cluster. New replicas are started up from the
primary server and participate in the cluster's HA infrastructure.
The CRD declares a "scale" subresource that allows you to use the
`kubectl scale` command. The scale subresource also publishes the label
selector of the managed instance pods, which lets autoscalers discover them.
See the [Vertical Pod Autoscaler integration](resource_management.md#integration-with-the-vertical-pod-autoscaler-vpa)
for the recommended use, and the
[Horizontal Pod Autoscaler integration](resource_management.md#integration-with-the-horizontal-pod-autoscaler-hpa)
for the caveats that apply to HPA.

### Maintenance window and PodDisruptionBudget for Kubernetes nodes

The operator creates a `PodDisruptionBudget` resource to limit the number of
concurrent disruptions to one primary instance. This configuration prevents the
maintenance operation from deleting all the pods in a cluster, allowing the
specified number of instances to be created. The PodDisruptionBudget is
applied during the node-draining operation, preventing any disruption of the
cluster service.

While this strategy is correct for Kubernetes clusters where
storage is shared among all the worker nodes, it might not be the best solution
for clusters using local storage or for clusters installed in a private
cloud. The operator allows you to specify a maintenance window and
configure the reaction to any underlying node eviction. The `ReusePVC` option
in the maintenance window section enables to specify the strategy to use.
Allocate new storage in a different PVC for the evicted instance, or wait
for the underlying node to be available again.

### Fencing

Fencing is the process of protecting the data in one, more, or even all
instances of a PostgreSQL cluster when they appear to be malfunctioning.
When an instance is fenced, the PostgreSQL server process is
guaranteed to be shut down, while the pod is kept running. This ensures
that, until the fence is lifted, data on the pod isn't modified by PostgreSQL
and that you can investigate file system for debugging and troubleshooting
purposes.

### Hibernation

CloudNativePG supports [hibernation of a running PostgreSQL cluster](declarative_hibernation.md)
in a declarative manner, through the `cnpg.io/hibernation` annotation.
Hibernation enables saving CPU power by removing the database pods while
keeping the database PVCs. This feature simulates scaling to 0 instances.

### Reuse of persistent volumes storage in pods

When the operator needs to create a pod that was deleted by the user or
was evicted by a Kubernetes maintenance operation, it reuses the
`PersistentVolumeClaim`, if available. This ability avoids the need
to clone the data from the primary again.

### CPU and memory requests and limits

The operator allows administrators to control and manage resource usage by
the cluster's pods in the `resources` section of the manifest. In
particular, you can set `requests` and `limits` values for both CPU and RAM.
Because the `Cluster` exposes a label selector through its scale subresource,
it can also be used as a target for the
[Vertical Pod Autoscaler](resource_management.md#integration-with-the-vertical-pod-autoscaler-vpa)
in recommendation-only mode, to obtain sizing suggestions for these values.
With `.spec.resourcesUpdateStrategy` set to `inPlace`, a change to `resources`
resizes the running pods through the Kubernetes `pods/resize` subresource
instead of restarting them, so that, whenever the change can be applied in
place, no restart or switchover is needed. The pods are recreated, as usual,
when the change cannot be applied in place. See
[In-place resource updates](resource_management.md#in-place-resource-updates).

### Connection pooling with PgBouncer

CloudNativePG provides native support for connection pooling with
[PgBouncer](connection_pooling.md), one of the most popular open source
connection poolers for PostgreSQL. From an architectural point of view, the
native implementation of a PgBouncer connection pooler introduces a new layer
to access the database. This optimizes the query flow toward the instances
and makes the use of the underlying PostgreSQL resources more efficient.
Instead of connecting directly to a PostgreSQL service, applications can now
connect to the PgBouncer service and start reusing any existing connection.
The PgBouncer image can be managed centrally through an `ImageCatalog` or
`ClusterImageCatalog` (via `spec.pgbouncer.imageCatalogRef`), and the `Pooler`
metrics endpoint can optionally be served over TLS.

### Logical Replication

CloudNativePG supports PostgreSQL's logical replication in a declarative manner
using the `Publication` and `Subscription` custom resource definitions.

Logical replication is particularly useful for:

- Online data migrations: Moving data from external PostgreSQL instances or
  public DBaaS solutions with minimal downtime.
- Major PostgreSQL upgrades: Facilitating near-zero-downtime upgrades between
  major versions.
- Selective Data Distribution: Replicating specific tables or data sets across
  different clusters for reporting or localized workloads.

## Level 4: Deep insights

Capability level 4 is about *observability*: monitoring,
alerting, trending, and log processing. This might involve the use of external tools,
such as Prometheus, Grafana, and Fluent Bit, as well as extensions in the
PostgreSQL engine for the output of error logs directly in JSON format.

CloudNativePG was designed to provide everything needed
to easily integrate with industry-standard and community-accepted tools for
flexible monitoring and logging.

### Prometheus exporter with configurable queries

The instance manager provides a pluggable framework. By way of its own web server
listening on the `metrics` port (9187), it exposes an endpoint to export metrics
for the [Prometheus](https://prometheus.io/) monitoring and alerting tool.
The operator supports custom monitoring queries defined as `ConfigMap`
or `Secret` objects using a syntax that's compatible with
[`postgres_exporter` for Prometheus](https://github.com/prometheus-community/postgres_exporter).
CloudNativePG provides a set of basic monitoring queries for
PostgreSQL that can be integrated and adapted to your context.

### Grafana dashboard

CloudNativePG comes with a Grafana dashboard that you can use as a base to
monitor all critical aspects of a PostgreSQL cluster, and customize.

### Standard output logging of PostgreSQL error messages in JSON format

Every log message is delivered to standard output in JSON format. The first level is the
definition of the timestamp, the log level, and the type of log entry, such as
`postgres` for the canonical PostgreSQL error message channel.
As a result, every pod managed by CloudNativePG can be easily and directly
integrated with any downstream log processing stack that supports JSON as source
data type.

### Export of logs via OpenTelemetry

The operator, the instance manager, and the PgBouncer instance manager can
also push their logs, including the PostgreSQL and PGAudit records, to an
[OpenTelemetry](https://opentelemetry.io/) collector via OTLP. This removes the
need for a `DaemonSet` reading the node logs. The export is configured with the
standard `OTEL_*` environment variables, so each `Cluster` and `Pooler` can
use its own collector, and it never slows down PostgreSQL: the standard output
is unchanged and keeps every record.
See [Exporting Logs via OpenTelemetry](logging.md#exporting-logs-via-opentelemetry)
for details.

### Real-time query monitoring

CloudNativePG transparently and natively supports:

- The essential [`pg_stat_statements` extension](https://www.postgresql.org/docs/current/pgstatstatements.html),
  which enables tracking of planning and execution statistics of all SQL
  statements executed by a PostgreSQL server
- The [`auto_explain` extension](https://www.postgresql.org/docs/current/auto-explain.html),
  which provides a means for logging execution plans of slow statements
  automatically, without having to manually run `EXPLAIN` (helpful for tracking
  down un-optimized queries)

### Audit

CloudNativePG allows database and security administrators, auditors,
and operators to track and analyze database activities using PGAudit for
PostgreSQL.
Such activities flow directly in the JSON log and can be properly routed to the
correct downstream target using common log brokers like Fluentd.

### Kubernetes events

Record major events as expected by the Kubernetes API, such as creating resources,
removing nodes, and upgrading. Events can be displayed by using
the `kubectl describe` and `kubectl get events` commands.

## Level 5: Auto pilot

Capability level 5 is focused on automated scaling, healing, and
tuning through the discovery of anomalies and insights that emerged
from the observability layer.

### Automated failover for self-healing

In case of detected failure on the primary, the operator changes the
status of the cluster by setting the most aligned replica as the new target
primary. As a consequence, the instance manager in each alive pod
initiates the required procedures to align itself with the requested status of
the cluster. It does this by either becoming the new primary or by following it.
In case the former primary comes back up, the same mechanism avoids a
split-brain by preventing applications from reaching it, running `pg_rewind` on
the server and restarting it as a standby.
The operator further coordinates primary promotion through a per-cluster
Kubernetes `Lease` that acts as a mutex, ensuring at most one instance promotes
at any given time: an instance must hold the lease before acting as primary and
releases it on a clean shutdown, so replicas can promote without waiting for the
full TTL.
If synchronous failover quorum is enabled, the operator's "Auto Pilot" logic
becomes even more sophisticated: it will actively block a promotion if a quorum
of replicas cannot verify the transaction state. This prevents accidental data
loss during complex failure scenarios, such as network partitions affecting
both the primary and its synchronous standby.
The primary also stops on its own when it can no longer renew its lease and its
peers are unreachable, or one of them reports a different target primary, so
that the time it takes to react follows the time a replica waits before
promoting. When a primary steps down on a stale lease, the instance manager
tries a fast shutdown first, which lets the remaining WAL reach the new primary
whenever possible. See
[Safe primary election](failover.md#safe-primary-election).
The primary publishes its position on the lease. When the previous primary
leaves its final position, the new primary promotes only once it has all the
data of the previous one: if it is still catching up, for example from the WAL
archive, it waits and then promotes as soon as it is ready. Otherwise the check
is skipped, see
[When a switchover can lose data](failover.md#when-a-switchover-can-lose-data).
The reason is reported in an event on the `Cluster`, and a switchover in
progress can be canceled with `kubectl cnpg promote --force`. See
[Promotion held back](failover.md#promotion-held-back).
A replica that diverged from the timeline of the primary, for example after a
replica that was not the most advanced one has been promoted, is detected,
kept out of the read services and of the election, and reported in the status
of the `Cluster`.

### Automated recreation of a standby

If the pod hosting a standby is removed, the operator initiates
the procedure to re-create a standby server.
