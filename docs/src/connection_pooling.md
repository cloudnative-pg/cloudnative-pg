---
id: connection_pooling
sidebar_position: 350
title: Connection Pooling
---

# Connection pooling
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

CloudNativePG provides native support for connection pooling with
[PgBouncer](https://www.pgbouncer.org/), one of the most popular open source
connection poolers for PostgreSQL, through the `Pooler` custom resource definition (CRD).

In brief, a pooler in CloudNativePG is a deployment of PgBouncer pods that sits
between your applications and a PostgreSQL service, for example, the `rw`
service. It creates a separate, scalable, configurable, and highly available
database access layer.

:::warning
    CloudNativePG requires the `auth_dbname` feature in PgBouncer.
    Make sure to use a PgBouncer container image version **1.19 or higher**.
:::

## Architecture

The following diagram highlights how introducing a database access layer based
on PgBouncer changes the architecture of CloudNativePG. Instead of directly
connecting to the PostgreSQL primary service, applications can connect to the
equivalent service for PgBouncer. This ability enables reuse of existing
connections for faster performance and better resource management on the
PostgreSQL side.

![Applications writing to the single primary via PgBouncer](./images/pgbouncer-architecture-rw.png)

## Quick start

This example helps to show how CloudNativePG implements a PgBouncer
pooler:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example

  instances: 3
  type: rw
  pgbouncer:
    poolMode: session
    parameters:
      max_client_conn: "1000"
      default_pool_size: "10"
```

:::info[Important]
    The pooler name can't be the same as any cluster name in the same namespace.
:::

:::warning
    The `spec.cluster` field is immutable after creation. To point a pooler at
    a different `Cluster`, create a new `Pooler` resource instead of updating
    an existing one.
:::

This example creates a `Pooler` resource called `pooler-example-rw`
that's strictly associated with the Postgres `Cluster` resource called
`cluster-example`. It points to the primary, identified by the read/write
service (`rw`, therefore `cluster-example-rw`).

The `Pooler` resource must live in the same namespace as the Postgres cluster.
It consists of a Kubernetes deployment of 3 pods running the
[latest stable image of PgBouncer](https://ghcr.io/cloudnative-pg/pgbouncer),
configured with the [`session` pooling mode](https://www.pgbouncer.org/config.html#pool-mode)
and accepting up to 1000 connections each. The default pool size is 10
user/database pairs toward PostgreSQL.

:::info[Important]
    The `Pooler` resource sets only the `*` fallback database in PgBouncer. This setting means that
    that all parameters in the connection strings passed from the client are
    relayed to the PostgreSQL server. For details, see ["Section [databases]"
    in the PgBouncer documentation](https://www.pgbouncer.org/config.html#section-databases).
:::

CloudNativePG also creates a secret with the same name as the pooler containing
the configuration files used with PgBouncer.

:::note[API reference]
    For details, see [`PgBouncerSpec`](cloudnative-pg.v1.md#pgbouncerspec)
    in the API reference.
:::

## Pooler resource lifecycle

`Pooler` resources are not managed automatically by the operator. You create
them manually when needed, and you can deploy multiple poolers for the same
PostgreSQL cluster.

The key point to understand is that the lifecycles of the `Cluster` and
`Pooler` resources are independent. Deleting a cluster does not automatically
remove its poolers, and deleting a pooler does not affect the cluster.

:::info
    Once you are familiar with how poolers work, you have complete flexibility
    in designing your architecture. You can run clusters without poolers, clusters
    with a single pooler, or clusters with multiple poolers (for example, one per
    application).
:::

:::info[Important]
    When the operator itself is upgraded, pooler pods will also undergo a
    rolling upgrade. This ensures that the instance manager inside the pooler
    pods is upgraded consistently.
:::

## Security

Any PgBouncer pooler is transparently integrated with CloudNativePG support for
in-transit encryption by way of TLS connections, both on the client
(application) and server (PostgreSQL) side of the pool.

Containers run as the `pgbouncer` system user, and access to the `pgbouncer`
administration database is allowed only by way of local connections, through
peer authentication.

### Certificates

By default, a PgBouncer pooler reuses the same certificates as the PostgreSQL
cluster. It relies on TLS client certificate authentication to connect to the
PostgreSQL server and run the `auth_query` used for client password
authentication (see ["Authentication"](#authentication)).

Supplying your own secrets disables the built-in integration. From that point,
you gain complete control (and responsibility) for managing authentication.
Supported secret formats are:

1. Basic Auth
2. TLS
3. Opaque

For Opaque secrets, the `Pooler` resource expects the following keys:

- `tls.crt`
- `tls.key`

In practice, this means you can treat an Opaque secret as a TLS secret,
starting from the same structure.

## Authentication

### Default authentication method

By default, CloudNativePG natively supports password-based authentication for
PgBouncer clients connecting to the PostgreSQL database.

This built-in mechanism leverages PgBouncer’s `auth_dbname` (introduced in
version 1.19), together with the `auth_user` and `auth_query` options.

:::info[Important]
    If you provide your own certificate secrets, the built-in integration is
    disabled. In that case, you are fully responsible for configuring and
    managing PgBouncer authentication.
:::

The built-in integration performs the following tasks:

- Creates a dedicated user called `cnpg_pooler_pgbouncer` in the PostgreSQL
  server
- Creates the lookup function in the `postgres` database and grants execution
  privileges to `cnpg_pooler_pgbouncer` (following PoLA principles)
- Issues a TLS certificate for this user
- Configures PgBouncer to use `cnpg_pooler_pgbouncer` as the `auth_user` and
  `postgres` as the `auth_dbname`
- Configures PgBouncer to authenticate `cnpg_pooler_pgbouncer` against
  PostgreSQL using the issued TLS certificate
- Cleans up all of the above automatically when no poolers are associated with
  the cluster

#### SQL instructions

As part of the built-in integration, CloudNativePG automatically executes a set
of SQL statements during reconciliation. These statements are run by the
instance manager using the `postgres` user against the `postgres` database.

Role creation:

```sql
CREATE ROLE cnpg_pooler_pgbouncer WITH LOGIN;
```

Grant access to the `postgres` database:

```sql
GRANT CONNECT ON DATABASE postgres TO cnpg_pooler_pgbouncer;
```

Create the lookup function for password verification. This function is created
in the `postgres` database with `SECURITY DEFINER` privileges and is used by
PgBouncer’s `auth_query` option. Because it runs as the function owner, its
`search_path` is pinned to `pg_catalog, pg_temp` so that the function body
cannot resolve operators or objects through a caller- or
tenant-controlled `search_path`:

```sql
CREATE OR REPLACE FUNCTION public.user_search(uname TEXT)
  RETURNS TABLE (usename name, passwd text)
  LANGUAGE sql SECURITY DEFINER
  SET search_path = pg_catalog, pg_temp AS
  'SELECT usename, passwd FROM pg_catalog.pg_shadow WHERE usename=$1;';
```

:::note
Clusters created with an earlier version of CloudNativePG carry a
`user_search` function without the pinned `search_path`. The operator
recreates the function with the `SET search_path` clause automatically
during reconciliation when the cluster is upgraded.
:::

Restrict and grant permissions on the lookup function:

```sql
REVOKE ALL ON FUNCTION public.user_search(text)
  FROM public;

GRANT EXECUTE ON FUNCTION public.user_search(text)
  TO cnpg_pooler_pgbouncer;
```

### Custom authentication method

Providing your own certificate secrets disables the built-in integration.

This gives you the flexibility — and responsibility — to manage the
authentication process yourself. You can follow the instructions above to
replicate similar behavior to the default setup.

If PgBouncer needs to authenticate as a different user than the one derived
from your secret, you can override it with the `auth_user` parameter (see
[PgBouncer configuration options](#pgbouncer-configuration-options)).

:::warning
    The role that PgBouncer uses to run the `auth_query` connects to the
    `postgres` database. A new cluster doesn't let `PUBLIC` connect to that
    database, so grant `CONNECT` to the role, in addition to the privileges it
    needs to run the query:

    ```sql
    GRANT CONNECT ON DATABASE postgres TO pgbouncer;
    ```

    Replace `pgbouncer` with the name of your role. Without the grant,
    PgBouncer can't authenticate the clients, and logs `permission denied for
    database "postgres"`.

    If you declare the role in `.spec.managed.roles`, run the command once the
    role has been created: it doesn't exist while the cluster is bootstrapped,
    so the `postInit` queries can't grant it by name. You can't use a
    `Database` resource, as `postgres` is a reserved database name. If you
    can't run the command, see the `allowPublicConnectToPostgres` option in the
    [`initdb` bootstrap](bootstrap.md#bootstrap-an-empty-cluster-initdb).

    The role of the built-in integration, `cnpg_pooler_pgbouncer`, is granted
    `CONNECT` automatically.
:::

## Pod templates


The `Pooler` resource allows you to customize the underlying pods via the
`template` section. This provides full access to the Kubernetes `PodSpec` for
advanced configurations like scheduling constraints, custom security contexts,
or resource overrides.

For a complete list of supported fields, see the
[`PoolerSpec`](cloudnative-pg.v1.md#poolerspec) API reference.

### Key requirements

- **The `pgbouncer` container name:** When overriding container settings (like
  images or resources), the name of the container **must** be set to
  `pgbouncer`. The operator looks for this specific name to manage the
  PgBouncer process.

- **Mandatory `containers` field:** Since `template` follows the standard
  Kubernetes `PodSpec` schema, the `containers` field is mandatory.

- If you aren't modifying container-level settings, you must set it to an empty
  array: `containers: []`.

- If the `containers` field is missing, the API server will throw a
  `ValidationError`.

### Examples

#### High availability with pod anti-affinity

This configuration uses `podAntiAffinity` to ensure that PgBouncer pods are
distributed across different nodes, preventing a single node failure from
taking down the entire pool.

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example
  instances: 3
  type: rw

  template:
    metadata:
      labels:
        app: pooler
    spec:
      containers: []
      affinity:
        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
          - labelSelector:
              matchExpressions:
              - key: app
                operator: In
                values:
                - pooler
            topologyKey: "kubernetes.io/hostname"
```

#### Resource limits

You can define resource requests and limits by adding a container named
`pgbouncer` to the `template` section:

```yaml
# ...
  template:
    metadata:
      # ...
    spec:
      containers:
        # This name MUST be "pgbouncer"
        - name: pgbouncer
          resources:
            requests:
              cpu: "0.1"
              memory: 100Mi
            limits:
              cpu: "0.5"
              memory: 500Mi
```

## PgBouncer image

By default, CloudNativePG deploys the
[latest stable PgBouncer image](https://ghcr.io/cloudnative-pg/pgbouncer)
the operator was built against. You can override that default in three ways.
When more than one is set, the sources are evaluated top-down — the first
match in the list below is used; if none match, the operator's built-in
default applies:

1. An explicit image set on the `pgbouncer` container inside
   `spec.template.spec.containers` (escape hatch — see
   [Pod-template override](#pod-template-override) below).
2. `spec.pgbouncer.image` — an image reference set directly on the `Pooler`.
3. `spec.pgbouncer.imageCatalogRef` — a reference to an entry in an
   `ImageCatalog` or `ClusterImageCatalog`.

`spec.pgbouncer.image` and `spec.pgbouncer.imageCatalogRef` are mutually
exclusive — set at most one.

:::warning[Policy gating]
    If you enforce admission policies that restrict which PgBouncer images
    may run, those policies **must gate all three** image sources:
    `spec.pgbouncer.image`, `spec.pgbouncer.imageCatalogRef`, and the
    `image` field on a `pgbouncer` container inside
    `spec.template.spec.containers`. A policy that covers only the first
    two leaves the pod-template override as an unguarded escape hatch.
    The same consideration applies to `Cluster.spec.imageName` and
    `Cluster.spec.imageCatalogRef`.
:::

### Setting an explicit image

Use `spec.pgbouncer.image` to pin a specific PgBouncer version or pull from
a private registry:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example
  instances: 3
  type: rw
  pgbouncer:
    poolMode: session
    image: ghcr.io/cloudnative-pg/pgbouncer:1.25.1
```

### Using an image catalog

The `Pooler` resource can manage the PgBouncer container image centrally via
an `ImageCatalog` or `ClusterImageCatalog`, following the same pattern as
`Cluster` resources (see [Image Catalog](image_catalog.md)). The catalog
entry is selected by the `key` defined in the catalog's `componentImages`
list.

Reference a catalog entry with `spec.pgbouncer.imageCatalogRef`:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example
  instances: 3
  type: rw
  pgbouncer:
    poolMode: session
    imageCatalogRef:
      apiGroup: postgresql.cnpg.io
      kind: ImageCatalog
      name: my-catalog
      key: pgbouncer
```

To use a cluster-wide catalog instead, set `kind: ClusterImageCatalog` and
point `name` at the corresponding resource — the rest of the spec is
identical.

When a catalog entry is updated, the operator automatically reconciles all
poolers referencing it and rolls out the new image without any change to the
`Pooler` spec.

### Pod-template override

The pod template can also carry an `image` on the `pgbouncer` container, in
which case it overrides every other source (including `spec.pgbouncer.image`
and `spec.pgbouncer.imageCatalogRef`). Treat this as an **escape hatch** —
use it only when you need to customize other container-level settings
(resources, environment, security context) and happen to want to pin the
image in the same place. For routine image changes, prefer
`spec.pgbouncer.image` or an image catalog: those fields are validated,
mutually exclusive, and visible to admission policies that gate the
PgBouncer image (see [Pod templates](#pod-templates) for the broader
template mechanics):

```yaml
# ...
  template:
    spec:
      containers:
        - name: pgbouncer
          image: my-pgbouncer:latest
```

### Monitoring the resolved image

The operator stores the resolved image in `status.image` and reflects the
outcome in `status.phase`, one of `active`, `paused`, `inactive`, or
`failed`. On `failed`, `status.phaseReason` describes the cause (for
example, if the catalog or key does not exist). You can inspect the
current state with:

```shell
kubectl get pooler pooler-example-rw -o jsonpath='{.status.image}'
```

:::note[API reference]
    For details, see [`PgBouncerSpec`](cloudnative-pg.v1.md#pgbouncerspec)
    in the API reference.
:::

## Service Template

Sometimes, your pooler will require some different labels, annotations, or
even a different Service type. You can achieve that by using the
`serviceTemplate` field:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example
  instances: 3
  type: rw
  serviceTemplate:
    metadata:
      labels:
        app: pooler
    spec:
      type: LoadBalancer
  pgbouncer:
    poolMode: session
    parameters:
      max_client_conn: "1000"
      default_pool_size: "10"
```
The operator by default adds a `ServicePort` with the following data:
```
  ports:
  - name: pgbouncer
    port: 5432
    protocol: TCP
    targetPort: pgbouncer
```

:::warning
    Specifying a `ServicePort` with the name `pgbouncer` or the port `5432`  will prevent the default `ServicePort` from being added.
    This because `ServicePort` entries with the same `name` or `port` are not allowed on Kubernetes and result in errors.
:::

## High availability (HA)

Because of Kubernetes' deployments, you can configure your pooler to run on a
single instance or over multiple pods. The exposed service makes sure that your
clients are randomly distributed over the available pods running PgBouncer,
which then manages and reuses connections toward the underlying server (if
using the `rw` service) or servers (if using the `ro` service with multiple
replicas).

:::warning
    If your infrastructure spans multiple availability zones with high latency
    across them, be aware of network hops. Consider, for example, the case of your
    application running in zone 2, connecting to PgBouncer running in zone 3, and
    pointing to the PostgreSQL primary in zone 1.
:::

## PgBouncer configuration options

The operator manages most of the [configuration options for PgBouncer](https://www.pgbouncer.org/config.html),
allowing you to modify only a subset of them.

:::warning
The operator passes these settings directly to PgBouncer without validation.
To prevent configuration errors or crash loops, ensure each parameter is
supported by your specific PgBouncer image version.
:::

These are the PgBouncer options you can customize, with links to the PgBouncer
documentation for each parameter. Unless stated otherwise, the default values
are the ones directly set by PgBouncer.

- [`auth_type`](https://www.pgbouncer.org/config.html#auth_type): the default,
  `hba`, resolves each client's authentication method from the Pooler's own
  `.spec.pgbouncer.pg_hba` list (not to be confused with the `Cluster`'s
  `.spec.postgresql.pg_hba`, which governs PostgreSQL's own client
  authentication).
- [`auth_user`](https://www.pgbouncer.org/config.html#auth_user): overrides the
  user PgBouncer connects with to run the authentication query. By default it is
  derived from the auth query secret (the `username` key for basic-auth secrets,
  the certificate common name for TLS secrets). Setting it is meant for setups
  with a custom `authQuerySecret`, since the built-in integration provisions
  everything for the default `cnpg_pooler_pgbouncer` user; with a basic-auth
  secret only the username changes. PgBouncer still uses the secret's password
  field to authenticate its own auth_query connection, so that field must
  contain the actual PostgreSQL password for the overridden `auth_user` role,
  not the password of the secret's original username. An empty value is
  ignored. Once you customize the `auth_user`, ensure that the
  user exists in PostgreSQL and has the necessary privileges to run the
  `auth_query` (see ["Authentication"](#authentication)).

  If the auth query secret is certificate-based, overriding `auth_user` only
  changes the role PgBouncer requests during the auth query; it does not
  change the certificate PgBouncer presents. The operator's built-in
  `pg_hba`/`pg_ident` rules only match the literal `cnpg_pooler_pgbouncer`
  user, so a custom `auth_user` needs its own `pg_hba` rule and a matching
  `pg_ident` entry on the `Cluster` to map the certificate's common name to
  the new role (see the [`pg_hba`](postgresql_conf.md#the-pg_hba-section) and
  [`pg_ident`](postgresql_conf.md#the-pg_ident-section) sections), for
  example:

  ```yaml
  postgresql:
    pg_ident:
      - poolermap pooler-client-cn pgbouncer
    pg_hba:
      - hostssl all pgbouncer all cert map=poolermap
  ```

  Without this mapping, the auth_query connection will fail authentication
  once `auth_user` no longer matches the certificate identity recognized by
  the fixed rules.

  PgBouncer only consults `auth_query`/`auth_user` when the client-facing
  method resolved by `auth_type` is password-based (`md5`/`scram`); with a
  `peer`, `cert`, or `trust` rule in the Pooler's own `pg_hba`, the override
  has no effect for that client.
- [`application_name_add_host`](https://www.pgbouncer.org/config.html#application_name_add_host)
- [`autodb_idle_timeout`](https://www.pgbouncer.org/config.html#autodb_idle_timeout)
- [`cancel_wait_timeout`](https://www.pgbouncer.org/config.html#cancel_wait_timeout)
- [`client_idle_timeout`](https://www.pgbouncer.org/config.html#client_idle_timeout)
- [`client_login_timeout`](https://www.pgbouncer.org/config.html#client_login_timeout)
- [`client_tls_ciphers`](https://www.pgbouncer.org/config.html#client_tls_ciphers)
- [`client_tls_sslmode`](https://www.pgbouncer.org/config.html#client_tls_sslmode)
- [`client_tls13_ciphers`](https://www.pgbouncer.org/config.html#client_tls13_ciphers) (1.25+)
- [`default_pool_size`](https://www.pgbouncer.org/config.html#default_pool_size)
- [`disable_pqexec`](https://www.pgbouncer.org/config.html#disable_pqexec)
- [`dns_max_ttl`](https://www.pgbouncer.org/config.html#dns_max_ttl)
- [`dns_nxdomain_ttl`](https://www.pgbouncer.org/config.html#dns_nxdomain_ttl)
- [`idle_transaction_timeout`](https://www.pgbouncer.org/config.html#idle_transaction_timeout)
- [`ignore_startup_parameters`](https://www.pgbouncer.org/config.html#ignore_startup_parameters):
  to be appended to `extra_float_digits,options` - required by CloudNativePG
- [`listen_backlog`](https://www.pgbouncer.org/config.html#listen_backlog)
- [`log_connections`](https://www.pgbouncer.org/config.html#log_connections)
- [`log_disconnections`](https://www.pgbouncer.org/config.html#log_disconnections)
- [`log_pooler_errors`](https://www.pgbouncer.org/config.html#log_pooler_errors)
- [`log_stats`](https://www.pgbouncer.org/config.html#log_stats): by default
  disabled (`0`), given that statistics are already collected by the Prometheus
  export as described in the ["Monitoring"](#monitoring) section below
- [`max_client_conn`](https://www.pgbouncer.org/config.html#max_client_conn)
- [`max_db_connections`](https://www.pgbouncer.org/config.html#max_db_connections)
- [`max_packet_size`](https://www.pgbouncer.org/config.html#max_packet_size)
- [`max_prepared_statements`](https://www.pgbouncer.org/config.html#max_prepared_statements)
- [`max_user_connections`](https://www.pgbouncer.org/config.html#max_user_connections)
- [`min_pool_size`](https://www.pgbouncer.org/config.html#min_pool_size)
- [`pkt_buf`](https://www.pgbouncer.org/config.html#pkt_buf)
- [`pool_idle_timeout`](https://www.pgbouncer.org/config.html#pool_idle_timeout) (requires PgBouncer 1.26 or later)
- [`query_timeout`](https://www.pgbouncer.org/config.html#query_timeout)
- [`query_wait_timeout`](https://www.pgbouncer.org/config.html#query_wait_timeout)
- [`reserve_pool_size`](https://www.pgbouncer.org/config.html#reserve_pool_size)
- [`reserve_pool_timeout`](https://www.pgbouncer.org/config.html#reserve_pool_timeout)
- [`sbuf_loopcnt`](https://www.pgbouncer.org/config.html#sbuf_loopcnt)
- [`server_check_delay`](https://www.pgbouncer.org/config.html#server_check_delay)
- [`server_check_query`](https://www.pgbouncer.org/config.html#server_check_query)
- [`server_connect_timeout`](https://www.pgbouncer.org/config.html#server_connect_timeout)
- [`server_fast_close`](https://www.pgbouncer.org/config.html#server_fast_close)
- [`server_idle_timeout`](https://www.pgbouncer.org/config.html#server_idle_timeout)
- [`server_lifetime`](https://www.pgbouncer.org/config.html#server_lifetime)
- [`server_login_retry`](https://www.pgbouncer.org/config.html#server_login_retry)
- [`server_reset_query`](https://www.pgbouncer.org/config.html#server_reset_query)
- [`server_reset_query_always`](https://www.pgbouncer.org/config.html#server_reset_query_always)
- [`server_round_robin`](https://www.pgbouncer.org/config.html#server_round_robin)
- [`server_tls_ciphers`](https://www.pgbouncer.org/config.html#server_tls_ciphers)
- [`server_tls13_ciphers`](https://www.pgbouncer.org/config.html#server_tls13_ciphers) (1.25+)
- [`server_tls_protocols`](https://www.pgbouncer.org/config.html#server_tls_protocols)
- [`server_tls_sslmode`](https://www.pgbouncer.org/config.html#server_tls_sslmode)
- [`stats_period`](https://www.pgbouncer.org/config.html#stats_period)
- [`suspend_timeout`](https://www.pgbouncer.org/config.html#suspend_timeout)
- [`tcp_defer_accept`](https://www.pgbouncer.org/config.html#tcp_defer_accept)
- [`tcp_keepalive`](https://www.pgbouncer.org/config.html#tcp_keepalive)
- [`tcp_keepcnt`](https://www.pgbouncer.org/config.html#tcp_keepcnt)
- [`tcp_keepidle`](https://www.pgbouncer.org/config.html#tcp_keepidle)
- [`tcp_keepintvl`](https://www.pgbouncer.org/config.html#tcp_keepintvl)
- [`tcp_user_timeout`](https://www.pgbouncer.org/config.html#tcp_user_timeout)
- [`tcp_socket_buffer`](https://www.pgbouncer.org/config.html#tcp_socket_buffer)
- [`track_extra_parameters`](https://www.pgbouncer.org/config.html#track_extra_parameters)
- [`verbose`](https://www.pgbouncer.org/config.html#verbose)

Customizations of the PgBouncer configuration are written declaratively in the
`.spec.pgbouncer.parameters` map.

The operator reacts to the changes in the pooler specification, and every
PgBouncer instance reloads the updated configuration without disrupting the
service.

:::warning
    Every PgBouncer pod has the same configuration, aligned
    with the parameters in the specification. A mistake in these
    parameters might disrupt the operability of the whole pooler.
    The operator doesn't validate the value of any option.
:::

## Monitoring

The PgBouncer implementation of the `Pooler` comes with a default
Prometheus exporter. It makes available several
metrics having the `cnpg_pgbouncer_` prefix by running:

- `SHOW LISTS` (prefix: `cnpg_pgbouncer_lists`)
- `SHOW POOLS` (prefix: `cnpg_pgbouncer_pools`)
- `SHOW STATS` (prefix: `cnpg_pgbouncer_stats`)

Like the CloudNativePG instance, the exporter runs on port
`9127` of each pod running PgBouncer and also provides metrics related to the
Go runtime (with the prefix `go_*`).

:::info
    You can inspect the exported metrics on a pod running PgBouncer. For instructions, see
    [How to inspect the exported metrics](monitoring.md#how-to-inspect-the-exported-metrics).
    Make sure that you use the correct IP and the `9127` port.
:::

This example shows the output for `cnpg_pgbouncer` metrics:

```text
# HELP cnpg_pgbouncer_collection_duration_seconds Collection time duration in seconds
# TYPE cnpg_pgbouncer_collection_duration_seconds gauge
cnpg_pgbouncer_collection_duration_seconds{collector="Collect.up"} 0.002338805
# HELP cnpg_pgbouncer_collection_errors_total Total errors occurred accessing PostgreSQL for metrics.
# TYPE cnpg_pgbouncer_collection_errors_total counter
# HELP cnpg_pgbouncer_collections_total Total number of times PostgreSQL was accessed for metrics.
# TYPE cnpg_pgbouncer_collections_total counter
cnpg_pgbouncer_collections_total 5
# HELP cnpg_pgbouncer_last_collection_error 1 if the last collection ended with error, 0 otherwise.
# TYPE cnpg_pgbouncer_last_collection_error gauge
cnpg_pgbouncer_last_collection_error 0
# HELP cnpg_pgbouncer_lists_databases Count of databases.
# TYPE cnpg_pgbouncer_lists_databases gauge
cnpg_pgbouncer_lists_databases 1
# HELP cnpg_pgbouncer_lists_dns_names Count of DNS names in the cache.
# TYPE cnpg_pgbouncer_lists_dns_names gauge
cnpg_pgbouncer_lists_dns_names 0
# HELP cnpg_pgbouncer_lists_dns_pending Not used.
# TYPE cnpg_pgbouncer_lists_dns_pending gauge
cnpg_pgbouncer_lists_dns_pending 0
# HELP cnpg_pgbouncer_lists_dns_queries Count of in-flight DNS queries.
# TYPE cnpg_pgbouncer_lists_dns_queries gauge
cnpg_pgbouncer_lists_dns_queries 0
# HELP cnpg_pgbouncer_lists_dns_zones Count of DNS zones in the cache.
# TYPE cnpg_pgbouncer_lists_dns_zones gauge
cnpg_pgbouncer_lists_dns_zones 0
# HELP cnpg_pgbouncer_lists_free_clients Count of free clients.
# TYPE cnpg_pgbouncer_lists_free_clients gauge
cnpg_pgbouncer_lists_free_clients 49
# HELP cnpg_pgbouncer_lists_free_servers Count of free servers.
# TYPE cnpg_pgbouncer_lists_free_servers gauge
cnpg_pgbouncer_lists_free_servers 0
# HELP cnpg_pgbouncer_lists_login_clients Count of clients in login state.
# TYPE cnpg_pgbouncer_lists_login_clients gauge
cnpg_pgbouncer_lists_login_clients 0
# HELP cnpg_pgbouncer_lists_pools Count of pools.
# TYPE cnpg_pgbouncer_lists_pools gauge
cnpg_pgbouncer_lists_pools 1
# HELP cnpg_pgbouncer_lists_used_clients Count of used clients.
# TYPE cnpg_pgbouncer_lists_used_clients gauge
cnpg_pgbouncer_lists_used_clients 1
# HELP cnpg_pgbouncer_lists_used_servers Count of used servers.
# TYPE cnpg_pgbouncer_lists_used_servers gauge
cnpg_pgbouncer_lists_used_servers 0
# HELP cnpg_pgbouncer_lists_users Count of users.
# TYPE cnpg_pgbouncer_lists_users gauge
cnpg_pgbouncer_lists_users 2
# HELP cnpg_pgbouncer_pools_cl_active Client connections that are linked to server connection and can process queries.
# TYPE cnpg_pgbouncer_pools_cl_active gauge
cnpg_pgbouncer_pools_cl_active{database="pgbouncer",user="pgbouncer"} 1
# HELP cnpg_pgbouncer_pools_cl_active_cancel_req Client connections that have forwarded query cancellations to the server and are waiting for the server response.
# TYPE cnpg_pgbouncer_pools_cl_active_cancel_req gauge
cnpg_pgbouncer_pools_cl_active_cancel_req{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_cl_cancel_req Client connections that have not forwarded query cancellations to the server yet.
# TYPE cnpg_pgbouncer_pools_cl_cancel_req gauge
cnpg_pgbouncer_pools_cl_cancel_req{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_cl_waiting Client connections that have sent queries but have not yet got a server connection.
# TYPE cnpg_pgbouncer_pools_cl_waiting gauge
cnpg_pgbouncer_pools_cl_waiting{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_cl_waiting_cancel_req Client connections that have not forwarded query cancellations to the server yet.
# TYPE cnpg_pgbouncer_pools_cl_waiting_cancel_req gauge
cnpg_pgbouncer_pools_cl_waiting_cancel_req{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_load_balance_hosts The host load balancing mode in use. 1 for disable, 2 for round-robin, 0 when the pool has a single host, -1 if unknown
# TYPE cnpg_pgbouncer_pools_load_balance_hosts gauge
cnpg_pgbouncer_pools_load_balance_hosts{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_maxwait How long the first (oldest) client in the queue has waited, in seconds. If this starts increasing, then the current pool of servers does not handle requests quickly enough. The reason may be either an overloaded server or just too small of a pool_size setting.
# TYPE cnpg_pgbouncer_pools_maxwait gauge
cnpg_pgbouncer_pools_maxwait{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_maxwait_us Microsecond part of the maximum waiting time.
# TYPE cnpg_pgbouncer_pools_maxwait_us gauge
cnpg_pgbouncer_pools_maxwait_us{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_pool_mode The pooling mode in use. 1 for session, 2 for transaction, 3 for statement, -1 if unknown
# TYPE cnpg_pgbouncer_pools_pool_mode gauge
cnpg_pgbouncer_pools_pool_mode{database="pgbouncer",user="pgbouncer"} 3
# HELP cnpg_pgbouncer_pools_sv_active Server connections that are linked to a client.
# TYPE cnpg_pgbouncer_pools_sv_active gauge
cnpg_pgbouncer_pools_sv_active{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_active_cancel Server connections that are currently forwarding a cancel request
# TYPE cnpg_pgbouncer_pools_sv_active_cancel gauge
cnpg_pgbouncer_pools_sv_active_cancel{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_idle Server connections that are unused and immediately usable for client queries.
# TYPE cnpg_pgbouncer_pools_sv_idle gauge
cnpg_pgbouncer_pools_sv_idle{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_login Server connections currently in the process of logging in.
# TYPE cnpg_pgbouncer_pools_sv_login gauge
cnpg_pgbouncer_pools_sv_login{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_tested Server connections that are currently running either server_reset_query or server_check_query.
# TYPE cnpg_pgbouncer_pools_sv_tested gauge
cnpg_pgbouncer_pools_sv_tested{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_used Server connections that have been idle for more than server_check_delay, so they need server_check_query to run on them before they can be used again.
# TYPE cnpg_pgbouncer_pools_sv_used gauge
cnpg_pgbouncer_pools_sv_used{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_pools_sv_wait_cancels Servers that normally could become idle, but are waiting to do so until all in-flight cancel requests have completed that were sent to cancel a query on this server.
# TYPE cnpg_pgbouncer_pools_sv_wait_cancels gauge
cnpg_pgbouncer_pools_sv_wait_cancels{database="pgbouncer",user="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_bind_count Average number of prepared statements readied for execution by clients and forwarded to PostgreSQL by pgbouncer.
# TYPE cnpg_pgbouncer_stats_avg_bind_count gauge
cnpg_pgbouncer_stats_avg_bind_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_client_parse_count Average number of prepared statements created by clients.
# TYPE cnpg_pgbouncer_stats_avg_client_parse_count gauge
cnpg_pgbouncer_stats_avg_client_parse_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_query_count Average queries per second in last stat period.
# TYPE cnpg_pgbouncer_stats_avg_query_count gauge
cnpg_pgbouncer_stats_avg_query_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_query_time Average query duration, in microseconds.
# TYPE cnpg_pgbouncer_stats_avg_query_time gauge
cnpg_pgbouncer_stats_avg_query_time{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_recv Average received (from clients) bytes per second.
# TYPE cnpg_pgbouncer_stats_avg_recv gauge
cnpg_pgbouncer_stats_avg_recv{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_sent Average sent (to clients) bytes per second.
# TYPE cnpg_pgbouncer_stats_avg_sent gauge
cnpg_pgbouncer_stats_avg_sent{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_server_assignment_count Average number of times a server was assigned to a client per second in the last stat period.
# TYPE cnpg_pgbouncer_stats_avg_server_assignment_count gauge
cnpg_pgbouncer_stats_avg_server_assignment_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_server_parse_count Average number of prepared statements created by pgbouncer on a server.
# TYPE cnpg_pgbouncer_stats_avg_server_parse_count gauge
cnpg_pgbouncer_stats_avg_server_parse_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_wait_time Time spent by clients waiting for a server, in microseconds (average per second).
# TYPE cnpg_pgbouncer_stats_avg_wait_time gauge
cnpg_pgbouncer_stats_avg_wait_time{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_xact_count Average transactions per second in last stat period.
# TYPE cnpg_pgbouncer_stats_avg_xact_count gauge
cnpg_pgbouncer_stats_avg_xact_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_avg_xact_time Average transaction duration, in microseconds.
# TYPE cnpg_pgbouncer_stats_avg_xact_time gauge
cnpg_pgbouncer_stats_avg_xact_time{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_bind_count Total number of prepared statements readied for execution by clients and forwarded to PostgreSQL by pgbouncer
# TYPE cnpg_pgbouncer_stats_total_bind_count gauge
cnpg_pgbouncer_stats_total_bind_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_client_parse_count Total number of prepared statements created by clients.
# TYPE cnpg_pgbouncer_stats_total_client_parse_count gauge
cnpg_pgbouncer_stats_total_client_parse_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_query_count Total number of SQL queries pooled by pgbouncer.
# TYPE cnpg_pgbouncer_stats_total_query_count gauge
cnpg_pgbouncer_stats_total_query_count{database="pgbouncer"} 15
# HELP cnpg_pgbouncer_stats_total_query_time Total number of microseconds spent by pgbouncer when actively connected to PostgreSQL, executing queries.
# TYPE cnpg_pgbouncer_stats_total_query_time gauge
cnpg_pgbouncer_stats_total_query_time{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_received Total volume in bytes of network traffic received by pgbouncer.
# TYPE cnpg_pgbouncer_stats_total_received gauge
cnpg_pgbouncer_stats_total_received{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_sent Total volume in bytes of network traffic sent by pgbouncer.
# TYPE cnpg_pgbouncer_stats_total_sent gauge
cnpg_pgbouncer_stats_total_sent{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_server_assignment_count Total number of times a server was assigned to a client.
# TYPE cnpg_pgbouncer_stats_total_server_assignment_count gauge
cnpg_pgbouncer_stats_total_server_assignment_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_server_parse_count Total number of prepared statements created by pgbouncer on a server.
# TYPE cnpg_pgbouncer_stats_total_server_parse_count gauge
cnpg_pgbouncer_stats_total_server_parse_count{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_wait_time Time spent by clients waiting for a server, in microseconds.
# TYPE cnpg_pgbouncer_stats_total_wait_time gauge
cnpg_pgbouncer_stats_total_wait_time{database="pgbouncer"} 0
# HELP cnpg_pgbouncer_stats_total_xact_count Total number of SQL transactions pooled by pgbouncer.
# TYPE cnpg_pgbouncer_stats_total_xact_count gauge
cnpg_pgbouncer_stats_total_xact_count{database="pgbouncer"} 15
# HELP cnpg_pgbouncer_stats_total_xact_time Total number of microseconds spent by pgbouncer when connected to PostgreSQL in a transaction, either idle in transaction or executing queries.
# TYPE cnpg_pgbouncer_stats_total_xact_time gauge
cnpg_pgbouncer_stats_total_xact_time{database="pgbouncer"} 0
```

:::info
    For a better understanding of the metrics please refer to the PgBouncer documentation.
:::

As for clusters, a specific pooler can be monitored using the
[Prometheus operator's](https://github.com/prometheus-operator/prometheus-operator)
[`PodMonitor` resource](https://github.com/prometheus-operator/prometheus-operator/blob/main/Documentation/api-reference/api.md#monitoring.coreos.com/v1.PodMonitor).

You can deploy a `PodMonitor` for a specific pooler using the following basic example, and change it as needed:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: <POOLER_NAME>
spec:
  selector:
    matchLabels:
      cnpg.io/poolerName: <POOLER_NAME>
  podMetricsEndpoints:
  - port: metrics
```

### TLS for the Metrics Endpoint

Set `.spec.monitoring.tls.enabled: true` to serve the metrics endpoint over
HTTPS. By default, the cluster's server certificate is being used.
The certificate is reloaded on every TLS handshake, so rotations are
picked up without restarting the pod.

```yaml
spec:
  monitoring:
    tls:
      enabled: true
```

When `.spec.pgbouncer.clientTLSSecret` is set, the metrics server presents
that certificate instead.

```yaml
spec:
  pgbouncer:
    clientTLSSecret:
      name: <CLIENT_TLS_SECRET>
  monitoring:
    tls:
      enabled: true
```

The generated `PodMonitor` scrapes with `insecureSkipVerify=true` because
Prometheus scrapes pods by IP and the certificate's SANs do not generally
cover the pod IP.

If you need strict verification, set `.spec.monitoring.enablePodMonitor: false`
and manage the `PodMonitor` yourself: the operator-generated one is hardcoded
to `insecureSkipVerify=true` and overwrites its spec on every reconcile, so a
manual patch on the generated `PodMonitor` would not survive.

### Deprecation of Automatic `PodMonitor` Creation

:::warning[Feature Deprecation Notice]
    The `.spec.monitoring.enablePodMonitor` field in the `Pooler` resource is
    now deprecated and will be removed in a future version of the operator.
:::

If you are currently using this feature, we strongly recommend you either
remove or set `.spec.monitoring.enablePodMonitor` to `false` and manually
create a `PodMonitor` resource for your pooler as described above.
This change ensures that you have complete ownership of your monitoring
configuration, preventing it from being managed or overwritten by the operator.

## Logging

Logs are directly sent to standard output, in JSON format, like in the
following example:

```json
{
  "level": "info",
  "ts": SECONDS.MICROSECONDS,
  "msg": "record",
  "pipe": "stderr",
  "record": {
    "timestamp": "YYYY-MM-DD HH:MM:SS.MS UTC",
    "pid": "<PID>",
    "level": "LOG",
    "msg": "kernel file descriptor limit: 1048576 (hard: 1048576); max_client_conn: 100, max expected fd use: 112"
  }
}
```

The logs can also be exported to an OpenTelemetry Collector, as described in
["Exporting Logs via OpenTelemetry"](logging.md#exporting-logs-via-opentelemetry).

## Pausing connections

The `Pooler` specification allows you to take advantage of PgBouncer's `PAUSE`
and `RESUME` commands, using only declarative configuration. You can do this
using the `paused` option, which by default is set to `false`. When set to
`true`, the operator internally invokes the `PAUSE` command in PgBouncer,
which:

1. Closes all active connections toward the PostgreSQL server, after waiting
   for the queries to complete
2. Pauses any new connection coming from the client

When the `paused` option is reset to `false`, the operator invokes the
`RESUME` command in PgBouncer, reopening the taps toward the PostgreSQL
service defined in the `Pooler` resource.

:::note[PAUSE]
    For more information, see
    [`PAUSE` in the PgBouncer documentation](https://www.pgbouncer.org/usage.html#pause-db).
:::

### Automatic pause during switchover/failover

CloudNativePG can automatically pause and resume a pooler during
switchover or failover operations on the referenced cluster. This reduces
client connection errors during primary transitions by holding new connections
at the PgBouncer layer until the new primary is ready.

To enable this feature, set `pauseDuringSwitchover` to `true` in the
`pgbouncer` section of the `Pooler` spec:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-example-rw
spec:
  cluster:
    name: cluster-example
  instances: 3
  type: rw
  pgbouncer:
    poolMode: session
    pauseDuringSwitchover: true
    pauseDuringSwitchoverTimeout: "120s"
```

The following options are available:

- **`pauseDuringSwitchover`** (boolean, default: `false`): When `true`, the
  operator automatically pauses the pooler when a switchover or failover is
  detected on the referenced cluster, and resumes it once the operation
  completes.

- **`pauseDuringSwitchoverTimeout`** (duration, default: `120s`): Maximum time
  to keep the pooler paused. If the switchover doesn't complete within this
  time, the pooler is automatically resumed to prevent indefinite service
  disruption. A warning event is emitted when a timeout occurs.

#### How it works

1. The pooler controller watches the referenced cluster for changes in
   `currentPrimary` and `targetPrimary` status fields.
2. When a switchover or failover is detected (`currentPrimary != targetPrimary`),
   the pooler is paused by setting `status.pausedForSwitchover` and adding the
   `cnpg.io/pausedDuringSwitchover` annotation. The operator never writes to the
   pooler `spec`, so a GitOps controller has nothing to revert. The pooler
   instance manager reads that status and issues the PgBouncer `PAUSE` command.
3. When the operation completes (`currentPrimary == targetPrimary`), the status
   flag and the annotation are cleared and the instance manager issues `RESUME`.
4. Each reconcile checks if the pause duration exceeds the configured timeout,
   and force-resumes if needed.

#### Events

The following Kubernetes events are emitted on the `Pooler` resource:

| Event | Type | Description |
| --- | --- | --- |
| `PoolerPaused` | Normal | Pooler paused for switchover/failover |
| `PoolerResumed` | Normal | Pooler resumed after switchover/failover completed |
| `PoolerPauseTimeout` | Warning | Force resumed pooler after timeout |

#### Behavior details

- **Opt-in**: The feature is disabled by default. No behavior change occurs
  without explicit configuration.
- **Automated integration only**: Only poolers using the built-in authentication
  integration are eligible. Poolers with a custom `authQuery`, `authQuerySecret`,
  or `serverTLSSecret` are skipped.
- **No spec mutation (GitOps-friendly)**: The automatic pause is driven entirely
  by operator-owned fields (`status.pausedForSwitchover` and the annotation). The
  user-owned `spec.pgbouncer.paused` is never changed, so tools like Argo CD or
  Flux do not see drift and do not fight the operator during a switchover.
- **Respects manual pause**: If a pooler is already manually paused (via
  `spec.pgbouncer.paused`, without the `cnpg.io/pausedDuringSwitchover`
  annotation), it is not modified by the automatic pause/resume logic.
- **Per-pooler state**: Each pooler independently tracks its own pause state
  via `status.pausedForSwitchover` and `status.pausedForSwitchoverTimestamp`.
- **Safe resume**: Only poolers that were automatically paused (identified by
  the annotation) are resumed. This preserves the intent of any manual pause.

#### Limitations

- Pause happens after the switchover/failover is detected, not before the
  primary change is initiated.
- In-flight queries on existing connections may still fail when the backend
  connection is severed.
- Some transient connection errors during the switchover window are expected.
- The pooler controller relies on a watch predicate that fires on cluster
  status changes. If the event is missed, the pooler catches up on its next
  regular reconcile.

## Limitations

### Single PostgreSQL cluster

The current implementation of the pooler is designed to work as part of a
specific CloudNativePG cluster (a service). It isn't currently possible to
create a pooler that spans multiple clusters.

### Controlled configurability

CloudNativePG transparently manages several configuration options that are used
for the PgBouncer layer to communicate with PostgreSQL. Such options aren't
configurable from outside and include TLS certificates, authentication
settings, the `databases` section, and the `users` section. Also, considering
the specific use case for the single PostgreSQL cluster, the adopted criteria
is to explicitly list the options that can be configured by users.

:::note
    The adopted solution likely addresses the majority of
    use cases. It leaves room for the future implementation of a separate
    operator for PgBouncer to complete the gamma with more advanced and customized
    scenarios.
:::
