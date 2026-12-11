---
id: security
sidebar_position: 100
title: Security
---

# Security
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

CloudNativePG is designed to be secure by default, following the "Least Privilege"
principle across all layers of the stack. This document outlines our security
governance, supply chain integrity, and the technical controls analyzed at three
distinct layers: Code, Container, and Cluster.

:::warning
    The information contained in this page must not exonerate you from
    performing regular InfoSec duties on your Kubernetes cluster. Please
    familiarize yourself with the ["Overview of Cloud Native Security"](https://kubernetes.io/docs/concepts/security/overview/)
    page from the Kubernetes documentation.
:::

:::note[About the 4C's Security Model]
    Please refer to ["The 4C’s Security Model in Kubernetes"](https://www.enterprisedb.com/blog/4cs-security-model-kubernetes)
    blog article to get a better understanding and context of the approach EDB
    has taken with security in CloudNativePG.
:::

---

## Governance and Trust

### Vulnerability Reporting

:::important
Please do not report security vulnerabilities through public GitHub issues.
:::

CloudNativePG follows a coordinated disclosure model. For instructions on how to
report a vulnerability privately, please refer to our
[Security Policy on GitHub](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/SECURITY.md).

### Release Integrity and Supply Chain

CloudNativePG follows the [OpenSSF Software Producer Security (OSPS) Baseline](https://baseline.openssf.org/).
All official release assets, including Kubernetes manifests and container
images, are cryptographically signed and verifiable.

For quick-start instructions on verifying these assets during installation,
see the [Installation Guide](installation_upgrade.md#verifying-release-assets).
Detailed information on our [Signatures](#image-signatures) and [Attestations](#attestations)
can be found below.

---

## Code

CloudNativePG's source code undergoes systematic static analysis, including
checks for security vulnerabilities, using the popular open-source linter for
Go, [GolangCI-Lint](https://github.com/golangci/golangci-lint), directly
integrated into the CI/CD pipeline. GolangCI-Lint can run multiple linters on
the same source code.

The following tools are used to identify security issues:

- **[Golang Security Checker](https://github.com/securego/gosec) (`gosec`):** A
  linter that scans the abstract syntax tree of the source code against a set
  of rules designed to detect known vulnerabilities, threats, and weaknesses,
  such as hard-coded credentials, integer overflows, and SQL injections.
  GolangCI-Lint runs `gosec` as part of its suite.

- **[govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck):** This
  tool runs in the CI/CD pipeline and reports known vulnerabilities affecting
  Go code or the compiler. If the operator is built with a version of the Go
  compiler containing a known vulnerability, `govulncheck` will detect it.

- **[CodeQL](https://codeql.github.com/):** Provided by GitHub, this tool scans
  for security issues and blocks any pull request with detected
  vulnerabilities. CodeQL is configured to review only Go code, excluding other
  languages in the repository such as Python or Bash.

- **[Snyk](https://snyk.io/):** Conducts nightly code scans in a scheduled job
  and generates weekly reports highlighting any new findings related to code
  security and licensing issues.

The CloudNativePG repository has the *"Private vulnerability reporting"* option
enabled in the [Security section](https://github.com/cloudnative-pg/cloudnative-pg/security).
This feature allows users to safely report security issues that require careful
handling before being publicly disclosed. If you discover any security bug,
please use this medium to report it.

:::info[Important]
    A failure in the static code analysis phase of the CI/CD pipeline will
    block the entire delivery process of CloudNativePG. Every commit must pass all
    the linters defined by GolangCI-Lint.
:::

## Container

Every container image in CloudNativePG is automatically built via CI/CD
pipelines after every commit. These images include not only the operator's
image but also the operands' images, specifically for every supported
PostgreSQL version.

:::info[Important]
    All operand images are automatically and regularly rebuilt by our pipelines
    to incorporate the latest security updates at both the base image and package
    levels. This ensures that container images distributed to the community receive
    **patch-level updates** regularly.
:::

During the CI/CD process, images are scanned using the following tools:

- **[Dockle](https://github.com/goodwithtech/dockle):** Ensures best practices
  in the container build process.
- **[Snyk](https://snyk.io/):** Detects security issues within the container
  and reports findings via the GitHub interface.

### Image Signatures

The operator and [operand
images](https://github.com/cloudnative-pg/postgres-containers) are
cryptographically signed using [cosign](https://github.com/sigstore/cosign), a
signature tool from [sigstore](https://www.sigstore.dev/).
This process is automated via GitHub Actions and leverages
[short-lived tokens issued through OpenID Connect](https://docs.github.com/en/actions/security-for-github-actions/security-hardening-your-deployments/about-security-hardening-with-openid-connect).

The token issuer is `https://token.actions.githubusercontent.com`, and the
signing identity corresponds to a GitHub workflow executed under the
[cloudnative-pg](https://github.com/cloudnative-pg/cloudnative-pg/) repository.
This workflow uses the [cosign-installer action](https://github.com/marketplace/actions/cosign-installer)
to streamline the signing process.

To verify the authenticity of an operator image, use the following `cosign`
command with the image digest:

```shell
cosign verify ghcr.io/cloudnative-pg/cloudnative-pg@sha256:<DIGEST> \
  --certificate-identity-regexp="^https://github.com/cloudnative-pg/cloudnative-pg/.github/workflows/release-publish.yml@refs/tags/v" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com"
```

### Attestations

Container images include the following attestations for transparency and
traceability:

- **[Software Bill of Materials
  (SBOM)](https://docs.docker.com/build/metadata/attestations/sbom/):** A
  comprehensive list of software artifacts included in the image or used during
  its build process, formatted using the
  [in-toto SPDX predicate standard](https://github.com/in-toto/attestation/blob/main/spec/predicates/spdx.md).
- **Provenance:** Metadata detailing the build process, generated via the
  [SLSA GitHub Generator Github action](https://github.com/slsa-framework/slsa-github-generator).
  This provides [SLSA Level 3 assurance](https://slsa.dev/spec/v1.0/levels)
  that the artifact was built on a trusted, isolated GitHub Actions runner
  directly from the project's source.

You can retrieve the SBOM for a specific image and platform using the following
command:

```shell
docker buildx imagetools inspect <IMAGE> \
  --format '{{ json (index .SBOM "<PLATFORM>").SPDX }}'
```

This command outputs the SBOM in JSON format, providing a detailed view of the
software components and build dependencies.

For the build-level provenance, use:

```shell
docker buildx imagetools inspect <IMAGE> \
  --format '{{ json (index .Provenance "<PLATFORM>").SLSA }}'
```

#### Verifying SLSA provenance

You can verify SLSA Level 3 provenance using
[`slsa-verifier`](https://github.com/slsa-framework/slsa-verifier).

To verify a container image, pass its digest reference:

```shell
slsa-verifier verify-image \
  ghcr.io/cloudnative-pg/cloudnative-pg@sha256:<DIGEST> \
  --source-uri github.com/cloudnative-pg/cloudnative-pg
```

### Guidelines and Frameworks for Container Security

The following guidelines and frameworks have been considered for ensuring
container-level security:

- **["Container Image Creation and Deployment Guide"](https://dl.dod.cyber.mil/wp-content/uploads/devsecops/pdf/DevSecOps_Enterprise_Container_Image_Creation_and_Deployment_Guide_2.6-Public-Release.pdf):**
  Developed by the Defense Information Systems Agency (DISA) of the United States
  Department of Defense (DoD).
- **["CIS Benchmark for Docker"](https://www.cisecurity.org/benchmark/docker/):**
  Developed by the Center for Internet Security (CIS).

:::note[About Container-Level Security]
    For more information on the approach that EDB has taken regarding security
    at the container level in CloudNativePG, please refer to the blog article
    ["Security and Containers in CloudNativePG"](https://www.enterprisedb.com/blog/security-and-containers-cloud-native-postgresql).
:::

## Cluster

Security at the cluster level takes into account all Kubernetes components that
form both the control plane and the nodes, as well as the applications that run in
the cluster (PostgreSQL included). We start by defining the trust model and the
security boundaries that frame the rest of this section.

### Trust Model and Security Boundaries

CloudNativePG follows a clear separation of responsibilities between the
operator and the Kubernetes platform for enforcing security policies. The
subsections below describe who is trusted to influence the PostgreSQL Pods,
where the enforcement boundary actually lies, how the operator confines the
resources it manages, and how access to all of this is governed by RBAC.

#### Trusted Cluster Resource Writers

Any user with create or update permissions on the `Cluster` custom resource is
trusted to define the full specification of the PostgreSQL Pods that the
operator manages. This includes security-sensitive fields such as
`spec.securityContext`, `spec.podSecurityContext`, and
`spec.serviceAccountName`. The operator applies these settings as instructed.
When a Cluster writer does not override them, the operator applies a hardened
default Pod and container security context (see
[Pod and Container Security Contexts](#pod-and-container-security-contexts)).

This is consistent with how all Kubernetes operators work: the operator acts as
a privileged agent that translates high-level intent into low-level Kubernetes
resources. Granting someone write access to a Cluster resource is equivalent
to granting them control over the resulting Pods, Services, PVCs, and other
managed resources.

The same principle applies to [CNPG-I plugins](cnpg_i.md). A plugin hooks into
the Pod lifecycle and can modify any field of the Pod specification before the
Pod is created. Installing a plugin is therefore an explicit trust decision
made by the cluster administrator, on par with granting write access to a
Cluster resource.

The same authority extends into the database itself: because the operator
reconciles PostgreSQL as the superuser, a Cluster writer gains superuser-level
influence over the resulting cluster through documented, intended fields,
including:

- the bootstrap SQL hooks `postInitSQL`, `postInitApplicationSQL`, and
  `postInitTemplateSQL`, executed as the `postgres` superuser at initialization
  (see [Executing Queries After Initialization](bootstrap.md#executing-queries-after-initialization));
- [inline managed roles](declarative_role_management.md#inline-managed-roles)
  (`spec.managed.roles`), which may set `superuser: true` or grant membership of
  existing roles, and can use PostgreSQL features such as `COPY ... FROM PROGRAM`
  to run commands inside the operand Pod;
- custom PostgreSQL configuration, including
  [`pg_hba`](postgresql_conf.md#the-pg_hba-section) rules (for example `trust`
  authentication) and parameters that shape the cluster's security posture and
  durability, such as `password_encryption`, `fsync`, and memory-related
  settings.

This is the intended trust model, not a privilege escalation.

Code running in the operand Pod also runs under its mounted `ServiceAccount`,
which can read the Secrets associated with its own cluster (see
[Calls to the API server made by the instance manager](#calls-to-the-api-server-made-by-the-instance-manager)
and ["Secrets"](applications.md#secrets)). A Cluster writer can therefore read
those Secrets, confined by [Namespace Isolation](#namespace-isolation) to the
Cluster's own namespace.

:::note
These trust boundaries are also covered in the project's
[self security assessment](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/.github/threat-catalog.yaml).
:::

#### Kubernetes Admission Control

The operator creates Pods through the standard Kubernetes API, meaning every
Pod goes through the full admission control chain configured on the cluster.
This includes
[Pod Security Admission](https://kubernetes.io/docs/concepts/security/pod-security-admission/)
(PSA), the built-in Kubernetes mechanism that enforces
[Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/)
at the namespace level, as well as any third-party policy engine in use. If a
namespace enforces the PSA `restricted` or `baseline` profile, the Kubernetes
API server rejects any Pod that violates the policy, including Pods created by
the operator.

Because the trusted Cluster writers described above can set any Pod field, this
admission control chain (not the operator) is the boundary that enforces Pod
security policies in your environment.

#### Namespace Isolation

The operator confines all managed resources to the namespace of their parent
Cluster. Instance Pods are always created in the same namespace as their
Cluster, set explicitly and deterministically rather than inferred from any
other relationship. Because Kubernetes owner references are confined to a
single namespace, the operator also cannot establish ownership of resources in
any other namespace.

#### RBAC on Custom Resources

Access to CloudNativePG custom resources is governed by standard Kubernetes
RBAC. Since write access to a Cluster resource implies control over the
resulting Pods, annotations like `cnpg.io/podPatch` (which applies a
user-supplied patch to the managed Pods), `cnpg.io/validation`, and
`cnpg.io/reconciliationLoop` are subject to the same RBAC rules as the
Cluster resource itself.

In particular, setting `cnpg.io/validation` to `disabled` bypasses the
operator's own validating admission webhook for that Cluster, including the
syntactic and applicability checks performed on `cnpg.io/podPatch`.
CloudNativePG's webhook validation is therefore advisory: it can be turned off
by the same actor who can write the Cluster, so it is not a security boundary.
Kubernetes admission control still applies to the resulting Pods regardless of
this annotation.

The same reasoning applies to the `DatabaseRole` resource: its specification
allows `superuser: true` and membership of any existing role through
`inRoles`, including the `postgres` role itself. Write access to
`DatabaseRole` objects in a namespace is therefore equivalent to superuser
access on the PostgreSQL clusters in that namespace, and deserves the same
care as write access to the `Cluster` resource.

A `DatabaseRole` can also name the Secret that holds its password
(`password.secret`, or the deprecated `passwordSecret`). The operator adds
that name to the Kubernetes RBAC `Role` of the ServiceAccount of the instance
Pods, so that the instance manager can read the password. It does not check
that the author of the `DatabaseRole` is allowed to read that Secret. A user
who can write `DatabaseRole` objects can therefore give that ServiceAccount
`get` and `watch` on any Secret in the namespace, if they know its name.
Anything running with that ServiceAccount can then read the Secret, for
example a shell opened through `pods/exec` on an instance Pod. The same
applies to the `passwordSecret` of the
[inline managed roles](declarative_role_management.md#inline-managed-roles)
of a `Cluster`.

:::warning
    Give write access to `DatabaseRole` only to users who are allowed to
    read every Secret in the namespace.
:::

A similar consideration applies to the `Pooler` resource: its `authQuery`
field accepts arbitrary SQL that PgBouncer runs against the `postgres`
database to authenticate client connections, and the `auth_user` parameter (see
[Connection Pooling](connection_pooling.md#pgbouncer-configuration-options))
selects the role that query runs as. Write access to a `Pooler` therefore
already implies the ability to run arbitrary SQL as any role for which
PostgreSQL authentication succeeds, and deserves the same care as write
access to the `Cluster` resource.

Treat write access to these resources as a high-privilege grant: for
multi-tenant deployments, isolate tenants in separate namespaces and scope it
per namespace with Kubernetes RBAC, relying on
[Namespace Isolation](#namespace-isolation) to bound the impact.

The RBAC discussed here governs access to CloudNativePG's own custom resources.
The next sections cover two complementary topics: the permissions to grant to
a read-only Database Administrator (detailed in [RBAC for Users](rbac.md)), and
the RBAC that the operator itself relies on to manage Kubernetes resources on
your behalf.

### RBAC for Database Administrators

Human users, such as Database Administrators (DBAs), should not need
`cluster-admin` to inspect Clusters and connect to PostgreSQL. The
[RBAC for Users](rbac.md) page describes a read-only persona, with the
`cnpg-viewer-role` shipped with the operator and sample roles for the
additional permissions a DBA needs, and shows which `kubectl cnpg` commands
each one enables.

### RBAC for automation

Automation (CI/CD, GitOps controllers) that writes CloudNativePG resources in a
namespace should not need `cluster-admin` either, nor a widened `cnpg-manager`
role. The [RBAC for Users](rbac.md#editor-roles-for-automation) page describes
the editor roles shipped with the operator.

### Role Based Access Control (RBAC)

This section covers the operator's *own* RBAC (the service account and roles it
uses to manage Kubernetes resources on your behalf), as opposed to the user
access to custom resources discussed in
[RBAC on Custom Resources](#rbac-on-custom-resources) and
[RBAC for Users](rbac.md) above.

The operator interacts with the Kubernetes API server using a dedicated service
account named `cnpg-manager`. This service account is typically installed in
the operator namespace, commonly `cnpg-system`. However, the namespace may vary
based on the deployment method (see the subsection below).

In the same namespace, there is a binding between the `cnpg-manager` service
account and a role. The specific name and type of this role (either `Role` or
`ClusterRole`) also depend on the deployment method. This role defines the
necessary permissions required by the operator to function correctly. To learn
more about these roles, you can use the `kubectl describe clusterrole` or
`kubectl describe role` commands, depending on the deployment method.

:::info[Important]
    The above permissions are exclusively reserved for the operator's service
    account to interact with the Kubernetes API server.  They are not directly
    accessible by the users of the operator that interact only with `Cluster`,
    `Pooler`, `Backup`, `ScheduledBackup`, `Database`, `Publication`,
    `Subscription`, `ImageCatalog` and `ClusterImageCatalog` resources.
:::

Below we provide some examples and, most importantly, the reasons why
CloudNativePG requires full or partial management of standard Kubernetes
namespaced or non-namespaced resources.

`configmaps`
: The operator needs to create and manage default config maps for
  the Prometheus exporter monitoring metrics.

`deployments`
: The operator needs to manage a PgBouncer connection pooler
  using a standard Kubernetes `Deployment` resource.

`jobs`
: The operator needs to handle jobs to manage different `Cluster`'s phases.

`persistentvolumeclaims`
: The volume where the `PGDATA` resides is the
  central element of a PostgreSQL `Cluster` resource; the operator needs
  to interact with the selected storage class to dynamically provision
  the requested volumes, based on the defined scheduling policies.

`pods`
: The operator needs to manage `Cluster`'s instances.

`secrets`
: Unless you provide certificates and passwords to your `Cluster`
  objects, the operator adopts the "convention over configuration" paradigm by
  self-provisioning random generated passwords and TLS certificates, and by
  storing them in secrets.

`serviceaccounts`
: The operator needs to create a service account that
  enables the instance manager (which is the *PID 1* process of the container
  that controls the PostgreSQL server) to safely communicate with the
  Kubernetes API server to coordinate actions and continuously provide
  a reliable status of the `Cluster`.

`services`
: The operator needs to control network access to the PostgreSQL cluster
  (or the connection pooler) from applications, and properly manage
  failover/switchover operations in an automated way (by assigning, for example,
  the correct end-point of a service to the proper primary PostgreSQL instance).

`validatingwebhookconfigurations` and `mutatingwebhookconfigurations`
: The operator injects its self-signed webhook CA into both webhook
  configurations, which are needed to validate and mutate all the resources it
  manages. For more details, please see the
  [Kubernetes documentation](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/).

`volumesnapshots`
: The operator needs to generate `VolumeSnapshots` objects in order to take
  backups of a PostgreSQL server. VolumeSnapshots are read too in order to
  validate them before starting the restore process.

`nodes`
: The operator needs to get the labels for Affinity and AntiAffinity so it can
  decide in which nodes a pod can be scheduled. This is useful, for example, to
  prevent the replicas from being scheduled in the same node - especially
  important if nodes are in different availability zones. This
  permission is also used to determine whether a node is scheduled, preventing
  the creation of pods on unscheduled nodes, or triggering a switchover if
  the primary lives in an unscheduled node.


#### Deployments and `ClusterRole` Resources

As mentioned above, each deployment method may have variations in the namespace
location of the service account, as well as the names and types of role
bindings and respective roles.

##### Via Kubernetes Manifest

When installing CloudNativePG using the Kubernetes manifest, permissions are
set to `ClusterRoleBinding` by default. You can inspect the permissions
required by the operator by running:

```sh
kubectl describe clusterrole cnpg-manager
```

##### Via OLM

From a security perspective, the Operator Lifecycle Manager (OLM) provides a
more flexible deployment method. It allows you to configure the operator to
watch either all namespaces or specific namespaces, enabling more granular
permission management.

:::info
   OLM allows you to deploy the operator in its own namespace and configure it
   to watch specific namespaces used for CloudNativePG clusters. This setup helps
   to contain permissions and restrict access more effectively.
:::

#### Why Are ClusterRole Permissions Needed?

The operator currently requires `ClusterRole` permissions to read `nodes` and
`ClusterImageCatalog` objects. All other permissions can be namespace-scoped (i.e., `Role`) or
cluster-wide (i.e., `ClusterRole`).

Even with these permissions, if someone gains access to the `ServiceAccount`,
they will only have `get`, `list`, and `watch` permissions, which are limited
to viewing resources. However, if an unauthorized user gains access to the
`ServiceAccount`, it indicates a more significant security issue.

Therefore, it's crucial to prevent users from accessing the operator's
`ServiceAccount` and any other `ServiceAccount` with elevated permissions.

### Restricted RBAC Mode

You can restrict the operator's RBAC permissions by configuring `WATCH_NAMESPACE`
to the same namespace as the operator deployment. This way all namespaced resource
policies can be created in a `Role`, and the `ClusterRole` only needs to contain
- admissionregistration.k8s.io resources (mutatingwebhookconfigurations,
validatingwebhookconfigurations) with get, patch verbs
- postgresql.cnpg.io/clusterimagecatalogs with get, list, watch verbs
- nodes with get, list, watch verbs

#### Disable Node Watching

Set `WATCH_NODES` to `false` to disable node access:

When `WATCH_NODES` is set to `false`:
- The operator will not require nodes resource permissions with get, list, watch verbs

### Known Limitations with Restricted Nodes RBAC

#### SyncReplicaElectionConstraint

`cluster.Spec.PostgresConfiguration.SyncReplicaElectionConstraint` is used to
enforce deployment constraints for synchronous replicas during election.
This feature will not work with restricted RBAC because the operator needs to
read node labels (specified in nodeLabelsAntiAffinity) to determine pod topology.
Without get, list, and watch permissions on the nodes resource, the operator
cannot extract label values from nodes where pods are scheduled, making it
impossible to enforce topology-based synchronous replica election constraints.

#### PodDisruptionBudget

:::warning
    When running with restricted RBAC and PodDisruptionBudget (PDB) enabled,
    node drain operations may fail.
:::

CloudNativePG creates `PodDisruptionBudget` to protect PostgreSQL instances
during voluntary disruptions. However, with restricted RBAC, a critical limitation exists:

- The Kubernetes node drain process requires cluster-level permissions to evict
 pods protected by PDBs
- With restricted RBAC, the operator lacks the necessary cluster-wide
permissions to properly coordinate with the node drain controller
- This can result in node drain operations timing out or failing when
attempting to evict PostgreSQL pods

**Workarounds:**

1. **Disable PDB**: Set `spec.enablePDB: false` in your `Cluster` specification
when using restricted RBAC
2. **Manual intervention**: Manually delete or scale down PostgreSQL pods before
draining nodes
3. **Use full RBAC**: If node drain automation is critical, consider using the
default cluster-wide RBAC configuration

### Calls to the API server made by the instance manager

The instance manager, which is the entry point of the operand container, needs
to make some calls to the Kubernetes API server to ensure that the status of
some resources is correctly updated and to access the config maps and secrets
that are associated with that Postgres cluster. Such calls are performed through
a dedicated `ServiceAccount` created by the operator that shares the same
PostgreSQL `Cluster` resource name.

:::info[Important]
    The operand can only access a specific and limited subset of resources
    through the API server. A service account is the
    [recommended way to access the API server from within a Pod](https://kubernetes.io/docs/tasks/run-application/access-api-from-pod/).
:::

#### Disabling the automatic mount of the ServiceAccount token

Some hardened environments enforce admission policies that require
`automountServiceAccountToken: false` on every Pod and on the
`ServiceAccount` itself. You can comply with such policies by setting the
`automountServiceAccountToken` field in the cluster specification:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  automountServiceAccountToken: false
  instances: 3
  storage:
    size: 1Gi
```

The value is copied verbatim to the specification of the instance Pods, to
the pod template of the Jobs run by the operator, and to the
`ServiceAccount` generated by the operator.

Since the instance manager requires access to the Kubernetes API server, when
the automatic mount is disabled the operator adds to those Pods and Jobs an
explicit projected volume named `kube-api-access`, equivalent to the volume
that Kubernetes would have automounted, and mounts it on every container at
`/var/run/secrets/kubernetes.io/serviceaccount`. As a result, the workload
keeps the same API server access it would have with the default settings,
while satisfying policies that check the `automountServiceAccountToken`
fields.

Changing the field triggers a rolling update of the cluster.

:::note
When a shared `ServiceAccount` is referenced through `serviceAccountName`
(see below), the operator does not modify it: setting
`automountServiceAccountToken: false` on the `ServiceAccount` itself is your
responsibility in that case.
:::

#### Using a shared ServiceAccount

By default, CloudNativePG creates a dedicated `ServiceAccount` for each cluster,
named after the cluster itself. However, in cloud environments using IAM roles
(such as AWS IRSA, GCP Workload Identity, or Azure Workload Identity), each
cluster creating its own `ServiceAccount` requires individual IAM configuration
for every new cluster, making it difficult to scale when managing multiple
clusters.

CloudNativePG allows multiple clusters to share a single `ServiceAccount` by
specifying the `serviceAccountName` field in the cluster specification. This
enables one-time IAM configuration that works across all clusters using that
`ServiceAccount`.

:::important
When using a shared `ServiceAccount`, you are responsible for creating and
managing the `ServiceAccount` yourself. The operator will validate that the
specified `ServiceAccount` exists but will not create or modify it.
:::

Here's an example of using a shared `ServiceAccount`:

```yaml
# Create the shared ServiceAccount once
apiVersion: v1
kind: ServiceAccount
metadata:
  name: postgres-cloud-sa
  annotations:
    # AWS IRSA annotation
    eks.amazonaws.com/role-arn: arn:aws:iam:us-east-1:123456789012:role/PostgresRole
---
# Reference it from multiple clusters
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-prod
spec:
  serviceAccountName: postgres-cloud-sa
  instances: 3
  storage:
    size: 100Gi
```

:::note
The `serviceAccountName` field is mutually exclusive with
`serviceAccountTemplate`. You can either let the operator manage the
`ServiceAccount` (optionally customizing it with `serviceAccountTemplate`)
or reference an existing one with `serviceAccountName`, but not both.
:::

:::warning
The `serviceAccountName` field is immutable once set. If you need to change
the `ServiceAccount`, you must recreate the cluster.
:::

:::note
When multiple clusters share a `ServiceAccount`, the operator creates
a separate `Role` and `RoleBinding` for each cluster. The shared
`ServiceAccount` accumulates the Kubernetes RBAC permissions of all
clusters using it. Each `Role` is narrowly scoped to the specific
cluster's resources, so this does not constitute a privilege escalation.
:::

#### Using a shared ServiceAccount with Poolers

The same shared `ServiceAccount` feature is available for `Pooler` resources.
When deploying PgBouncer poolers in cloud environments with IAM integration,
you can specify the `serviceAccountName` field in the Pooler spec to reference
an existing `ServiceAccount` instead of having the operator create one per pooler.

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: pooler-prod
spec:
  cluster:
    name: cluster-prod
  serviceAccountName: pgbouncer-cloud-sa
  instances: 3
  pgbouncer:
    poolMode: session
```

:::warning
As with clusters, the `serviceAccountName` field on poolers is immutable
once set. If you need to change the `ServiceAccount`, you must recreate
the pooler.
:::

For transparency, the permissions associated with the service account are defined in the
[roles.go](https://github.com/cloudnative-pg/cloudnative-pg/blob/main/pkg/specs/roles.go)
file. For example, to retrieve the permissions of a generic `mypg` cluster in the
`myns` namespace, you can type the following command:

```bash
kubectl get role -n myns mypg -o yaml
```

Then verify that the role is bound to the service account:

```bash
kubectl get rolebinding -n myns mypg -o yaml
```

:::info[Important]
    Remember that **roles are limited to a given namespace**.
:::

Below we provide a quick summary of the permissions associated with the service
account for generic Kubernetes resources.

`configmaps`
: The instance manager can only read config maps that are related to the same
  cluster, such as custom monitoring queries

`secrets`
: The instance manager can only read secrets that are related to the same
  cluster, namely: streaming replication user, application user, super user,
  LDAP authentication user, client CA, server CA, server certificate, backup
  credentials, custom monitoring queries

`events`
: The instance manager can create an event for the cluster, informing the
  API server about a particular aspect of the PostgreSQL instance lifecycle

Here instead, we provide the same summary for resources specific to
CloudNativePG.

`clusters`
: The instance manager requires read-only permissions, namely `get`, `list` and
  `watch`, just for its own `Cluster` resource

`clusters/status`
: The instance manager requires to `update` and `patch` the status of just its
  own `Cluster` resource

`backups`
: The instance manager requires `get` and `list` permissions to read any
  `Backup` resource in the namespace. Additionally, it requires the `delete`
  permission to clean up the Kubernetes cluster by removing the `Backup` objects
  that do not have a counterpart in the object store - typically because of
  retention policies

`backups/status`
: The instance manager requires to `update` and `patch` the status of any
  `Backup` resource in the namespace

### Pod and Container Security Contexts

A [Security Context](https://kubernetes.io/docs/tasks/configure-pod-container/security-context/)
defines privilege and access control settings for a pod or container.

CloudNativePG does not require *privileged* mode for container execution.
The PostgreSQL containers run as the `postgres` system user. No component
whatsoever requires running as `root`.

Likewise, Volume access does not require *privileged* mode nor `root`
privileges. Proper permissions must be assigned by the Kubernetes platform
and/or administrators. The PostgreSQL containers run with a read-only root
filesystem (i.e. no writable layer).

The operator manages the setting of security contexts for all pods and
containers of a PostgreSQL cluster. The [Seccomp Profile](https://kubernetes.io/docs/tutorials/security/seccomp/)
to be used for the PostgreSQL containers can be configured with the
`spec.seccompProfile` section of the `Cluster` resource. If this section is left
blank, the containers will use a seccompProfile `Type` of `RuntimeDefault`, that
is, the container runtime default.

The security context of PostgreSQL containers using the default `seccompProfile`
will look like this:

```
securityContext:
  allowPrivilegeEscalation: false
  capabilities:
    drop:
    - ALL
  privileged: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  seccompProfile:
    type: RuntimeDefault
```

#### Customizing Security Contexts

CloudNativePG provides fine-grained control over security contexts for both
pods and containers through the `spec.podSecurityContext` and
`spec.securityContext` fields respectively.

:::info[Important]
    Changing security contexts can significantly affect the security posture
    of your PostgreSQL clusters and may prevent pods from starting or
    operating correctly. Before making changes, review which fields you will
    override and how they merge with the operator defaults, test changes
    in a non-production environment, and apply the minimal, well-documented
    modifications necessary.
:::

**Pod Security Context** (`spec.podSecurityContext`):
This allows you to override the default `PodSecurityContext` applied to all
PostgreSQL cluster pods. When specified, it will merge with the operator's
default settings, with your values taking precedence for explicitly set fields.

Example:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3
  podSecurityContext:
    runAsUser: 26
    runAsGroup: 26
    fsGroup: 26
    supplementalGroups: [2000, 3000]
    fsGroupChangePolicy: "OnRootMismatch"
```

**Container Security Context** (`spec.securityContext`):
This allows you to override the default `SecurityContext` applied to all
containers within the PostgreSQL cluster pods. Like `podSecurityContext`, it
merges with the operator's defaults.

Example:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3
  securityContext:
    allowPrivilegeEscalation: false
    # Note: capabilities are not merged with operator defaults.
    # If specified, they fully replace any defaults.
    capabilities:
      drop:
      - ALL
      add:
      - NET_BIND_SERVICE
    readOnlyRootFilesystem: true
    runAsNonRoot: true
```

:::info[Important]
    For any fields you don't explicitly set, the operator will apply its
    secure defaults. This ensures that even partial configurations maintain
    security best practices.
:::

:::note
    These fields are particularly useful when working with the
    [Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/)
    `restricted` profile, which has strict requirements for pod and container
    security contexts. As described in
    [Kubernetes Admission Control](#kubernetes-admission-control), it is this
    admission chain (not the operator) that enforces such profiles on the
    resulting Pods.
:::

#### Security Context Constraints

When running in an environment that is utilizing
[Security Context Constraints (SCC)](https://docs.openshift.com/container-platform/latest/authentication/managing-security-context-constraints.html)
the operator does not explicitly set the security context of the PostgreSQL
cluster pods, but rather allows the pods to inherit the restricted Security
Context Constraints that are already defined.

### Restricting Pod access using AppArmor

You can assign an
[AppArmor](https://kubernetes.io/docs/tutorials/security/apparmor/) profile to
the `postgres`, `initdb`, `join`, `full-recovery` and `bootstrap-controller` containers inside every `Cluster` pod through the
`container.apparmor.security.beta.kubernetes.io` annotation.
For example:

```yaml
kind: Cluster
metadata:
  name: cluster-apparmor
  annotations:
    container.apparmor.security.beta.kubernetes.io/postgres: runtime/default
    container.apparmor.security.beta.kubernetes.io/initdb: runtime/default
    container.apparmor.security.beta.kubernetes.io/join: runtime/default
```

:::warning
    Using this kind of annotations can result in your cluster to stop working.
    If this is the case, the annotation can be safely removed from the `Cluster`.
:::

The AppArmor configuration must be at Kubernetes node level, meaning that the
underlying operating system must have this option enable and properly
configured.

In case this is not the situation, and the annotations were added at the
`Cluster` creation time, pods will not be created. On the other hand, if you
add the annotations after the `Cluster` was created the pods in the cluster will
be unable to start and you will get an error like this:

```
metadata.annotations[container.apparmor.security.beta.kubernetes.io/postgres]: Forbidden: may not add AppArmor annotations]
```

In such cases, please refer to your Kubernetes administrators and ask for the
proper AppArmor profile to use.

### Network Policies

The pods created by the `Cluster` resource can be controlled by Kubernetes
[network policies](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
to enable/disable inbound and outbound network access at IP and TCP level.
You can find more information in the [networking document](networking.md).

:::info[Important]
    The operator needs to communicate to each instance on TCP port 8000
    to get information about the status of the PostgreSQL server. Please
    make sure you keep this in mind in case you add any network policy,
    and refer to the "Exposed Ports" section below for a list of ports used by
    CloudNativePG for finer control.
:::

Network policies are beyond the scope of this document.
Please refer to the ["Network policies"](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
section of the Kubernetes documentation for further information.

#### Exposed Ports

CloudNativePG exposes ports at operator, instance manager and operand
levels, as listed in the table below:

| System           | Port number | Exposing            | Name             | TLS      | Authentication |
|:-----------------|:------------|:--------------------|:-----------------|:---------|:---------------|
| operator         | 9443        | webhook server      | `webhook-server` | Yes      | Yes            |
| operator         | 8080        | metrics             | `metrics`        | No       | No             |
| instance manager | 9187        | metrics             | `metrics`        | Optional | No             |
| instance manager | 8000        | status              | `status`         | Yes      | Partial (1)    |
| operand          | 5432        | PostgreSQL instance | `postgresql`     | Optional | Yes            |

(1) Status, health, and probe endpoints are unauthenticated. Sensitive
endpoints (backup, `pg_controldata`, partial WAL archive, and instance-manager
upgrade) require the operator's client certificate, as described in
[Operator-to-instance authentication](#operator-to-instance-authentication)
below.

#### Operator-to-instance authentication

The operator generates a self-signed ECDSA client certificate in memory at
startup and publishes its SHA-256 public-key fingerprint in the cluster's
`.status.operatorCertificateFingerprint`. The instance manager pins that
fingerprint and rejects any call to its sensitive endpoints (backup,
`pg_controldata`, partial WAL archive, and instance-manager upgrade) that does
not present a matching certificate. Status, health, and probe endpoints remain
unauthenticated.

The certificate is never written to disk and is regenerated on every operator
restart, so trust derives from fingerprint pinning rather than CA validation.

A client certificate can only be presented over a TLS connection, and the
instance manager always serves the status port over TLS, so this protection is
unconditional.

### PostgreSQL

The current implementation of CloudNativePG automatically creates
passwords and `.pgpass` files for the database owner and, only
if requested by setting `enableSuperuserAccess` to `true`, for the
`postgres` superuser.

:::warning
    `enableSuperuserAccess` is set to `false` by default to improve the
    security-by-default posture of the operator, fostering a microservice approach
    where changes to PostgreSQL are performed in a declarative way through the
    `spec` of the `Cluster` resource, while providing developers with full powers
    inside the database through the database owner user.
:::

As far as password encryption is concerned, CloudNativePG follows
the default behavior of PostgreSQL: starting from PostgreSQL 14,
`password_encryption` is by default set to `scram-sha-256`, while on earlier
versions it is set to `md5`.

:::info[Important]
    Please refer to the ["Password authentication"](https://www.postgresql.org/docs/current/auth-password.html)
    section in the PostgreSQL documentation for details.
:::

:::note
    The operator supports toggling the `enableSuperuserAccess` option. When you
    disable it on a running cluster, the operator will ignore the content of the secret,
    remove it (if previously generated by the operator) and set the password of the
    `postgres` user to `NULL` (de facto disabling remote access through password authentication).
:::

:::info[Important]
    PostgreSQL may include cleartext role passwords in its logs for some role
    operations, as mentioned in the [PostgreSQL documentation](https://www.postgresql.org/docs/current/sql-createrole.html).
    CloudNativePG ensures that `postgres` logging (statement, error statement,
    duration, sampled statement and parse tree logging) is temporarily
    suppressed for CREATE/ALTER ROLE operations with passwords, preventing the
    password from appearing in the PostgreSQL server log. The statement text can
    still be visible in `pg_stat_statements` to superusers and members of
    `pg_read_all_stats`.
:::

See the ["Secrets" section in the "Connecting from an application" page](applications.md#secrets) for more information.

You can use those files to configure application access to the database.

By default, every replica is automatically configured to connect in **physical
async streaming replication** with the current primary instance, with a special
user called `streaming_replica`. The connection between nodes is **encrypted**
and authentication is via **TLS client certificates** (please refer to the
["Client TLS/SSL Connections"](ssl_connections.md#"Client TLS/SSL Connections") page
for details). By default, the operator requires TLS v1.3 connections.

Currently, the operator allows administrators to add `pg_hba.conf` lines directly in the manifest
as part of the `pg_hba` section of the `postgresql` configuration. The lines defined in the
manifest are added to a default `pg_hba.conf`.

For further detail on how `pg_hba.conf` is managed by the operator, see the
["PostgreSQL Configuration" page](postgresql_conf.md#the-pg_hba-section) of the documentation.

The administrator can also customize the content of the `pg_ident.conf` file that by default
only maps the local postgres user to the postgres user in the database.

For further detail on how `pg_ident.conf` is managed by the operator, see the
["PostgreSQL Configuration" page](postgresql_conf.md#the-pg_ident-section) of the documentation.

:::info[Important]
    Examples assume that the Kubernetes cluster runs in a private and secure network.
:::

#### Schema resolution and `search_path` hardening

A user with privileges on a database can plant objects (functions,
operators, tables, or types) in a writable schema such as `public` and
change the database- or role-level `search_path` (for example with
`ALTER DATABASE ... SET search_path` or `ALTER ROLE ... SET
search_path`). A privileged session that later connects to that database
inherits the tenant-controlled `search_path`, so an unqualified
reference in one of its queries could resolve to the planted object
instead of the intended one. This is a privilege-escalation vector
analogous to
[CWE-426 (Untrusted Search Path)](https://cwe.mitre.org/data/definitions/426.html),
and the same class of issue as the well-known
[CVE-2018-1058](https://www.postgresql.org/support/security/CVE-2018-1058/).

To prevent this, CloudNativePG pins the `search_path` on every
connection it opens to PostgreSQL to a fixed value of
`pg_catalog, public, pg_temp`, regardless of any `search_path`
configured on the database or the connecting role:

- `pg_catalog` is searched first, so a built-in object always takes
  precedence over a same-named object planted in another schema;
- `pg_temp` (the session-private temporary schema) is searched last
  rather than first, so it cannot shadow relations or data types.

In addition, the `SECURITY DEFINER` lookup function used by the
PgBouncer integration is created with its own pinned `search_path`, and
the monitoring queries run inside a transaction whose `search_path` is
pinned as described in the ["Monitoring" page](monitoring.md).

:::note
User-authored SQL — `postInitSQL`/`postInitApplicationSQL`/`postInitTemplateSQL`
during bootstrap, and the post-import queries of a logical import — runs
with the standard `"$user", public` resolution so that it keeps behaving
as it would in a plain PostgreSQL session. Schema-qualify object
references in those scripts if you need them to be independent of the
`search_path`.
:::

#### Child shell processes reported by runtime threat detection

Runtime threat detection tools, such as the Google Cloud Security Command
Center, may flag `postgres` starting a shell that runs
`/controller/manager wal-restore` or `wal-archive`. This is expected: the
operator sets `restore_command` and `archive_command` to these commands, and
PostgreSQL always runs them through `/bin/sh -c`, as described in the
[PostgreSQL documentation](https://www.postgresql.org/docs/current/runtime-config-wal.html#GUC-RESTORE-COMMAND).
The only values substituted are the WAL file name and path generated by
PostgreSQL, which users cannot control, so this is not an injection path.

If your tool reports this pattern, add an exception for the parent `postgres`
process and the `/controller/manager` command line. A shell started by any
other process, or running a different command, remains worth investigating.

### Storage

CloudNativePG delegates encryption at rest to the underlying storage class. For
data protection in production environments, we highly recommend that you choose
a storage class that supports encryption at rest.
