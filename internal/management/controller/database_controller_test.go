/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package controller

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const databaseDetectionQuery = `SELECT count(*)
			FROM pg_catalog.pg_database
			WHERE datname = $1`

// expectCreateDatabase expects the creation of a database: the check of the
// metrics exporter role, the creation itself, and the restriction of the
// CONNECT privilege
func expectCreateDatabase(mock sqlmock.Sqlmock, createQuery string, createResult driver.Result, name string) {
	mock.ExpectQuery("SELECT COUNT(*) > 0 FROM pg_catalog.pg_roles WHERE rolname = $1").
		WithArgs(apiv1.MetricsExporterUserName).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectExec(createQuery).WillReturnResult(createResult)
	mock.ExpectBegin()
	mock.ExpectExec(fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC",
		pgx.Identifier{name}.Sanitize())).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s",
		pgx.Identifier{name}.Sanitize(), apiv1.MetricsExporterUserName)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
}

var _ = Describe("Managed Database status", func() {
	var (
		dbMock     sqlmock.Sqlmock
		db         *sql.DB
		database   *apiv1.Database
		cluster    *apiv1.Cluster
		r          *DatabaseReconciler
		fakeClient client.Client
		err        error
	)

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-example",
				Namespace: "default",
			},
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "cluster-example-1",
				TargetPrimary:  "cluster-example-1",
			},
		}
		database = &apiv1.Database{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "db-one",
				Namespace:  "default",
				Generation: 1,
			},
			Spec: apiv1.DatabaseSpec{
				ClusterRef: corev1.LocalObjectReference{
					Name: cluster.Name,
				},
				ReclaimPolicy: apiv1.DatabaseReclaimDelete,
				Name:          "db-one",
				Owner:         "app",
			},
		}

		db, dbMock, err = sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		Expect(err).ToNot(HaveOccurred())

		pgInstance := postgres.NewInstance().
			WithNamespace("default").
			WithPodName("cluster-example-1").
			WithClusterName("cluster-example")

		fakeClient = fake.NewClientBuilder().WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster, database).
			WithStatusSubresource(&apiv1.Cluster{}, &apiv1.Database{}).
			Build()

		r = &DatabaseReconciler{
			Client:   fakeClient,
			Scheme:   schemeBuilder.BuildWithAllKnownScheme(),
			instance: pgInstance,
			getSuperUserDB: func() (*sql.DB, error) {
				return db, nil
			},
		}
		r.finalizerReconciler = newFinalizerReconciler(
			fakeClient,
			utils.DatabaseFinalizerName,
			r.evaluateDropDatabase,
		)
	})

	AfterEach(func() {
		Expect(dbMock.ExpectationsWereMet()).To(Succeed())
	})

	It("adds finalizer and sets status ready on success", func(ctx SpecContext) {
		expectedValue := sqlmock.NewRows([]string{""}).AddRow("0")
		dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
			WillReturnRows(expectedValue)

		expectedCreate := sqlmock.NewResult(0, 1)
		expectedQuery := fmt.Sprintf(
			"CREATE DATABASE %s OWNER %s",
			pgx.Identifier{database.Spec.Name}.Sanitize(),
			pgx.Identifier{database.Spec.Owner}.Sanitize(),
		)
		expectCreateDatabase(dbMock, expectedQuery, expectedCreate, database.Spec.Name)

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.GetStatusMessage()).Should(BeEmpty())
		Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
		Expect(database.GetFinalizers()).NotTo(BeEmpty())
	})

	It("does not create the database while the metrics exporter role is missing", func(ctx SpecContext) {
		dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
			WillReturnRows(sqlmock.NewRows([]string{""}).AddRow("0"))
		dbMock.ExpectQuery("SELECT COUNT(*) > 0 FROM pg_catalog.pg_roles WHERE rolname = $1").
			WithArgs(apiv1.MetricsExporterUserName).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: database.GetNamespace(),
			Name:      database.GetName(),
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(metricsExporterRoleRetryInterval))

		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(database), database)).To(Succeed())
		Expect(database.Status.Applied).To(BeNil())
		Expect(database.GetStatusMessage()).Should(ContainSubstring("waiting for the cnpg_metrics_exporter role"))
	})

	It("database object inherits error after patching", func(ctx SpecContext) {
		expectedError := fmt.Errorf("no permission")
		expectedValue := sqlmock.NewRows([]string{""}).AddRow("1")
		dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
			WillReturnRows(expectedValue)

		expectedQuery := fmt.Sprintf("ALTER DATABASE %s OWNER TO %s",
			pgx.Identifier{database.Spec.Name}.Sanitize(),
			pgx.Identifier{database.Spec.Owner}.Sanitize(),
		)
		dbMock.ExpectExec(expectedQuery).WillReturnError(expectedError)

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).Should(HaveValue(BeFalse()))
		Expect(database.GetStatusMessage()).Should(ContainSubstring(expectedError.Error()))
	})

	Context("with database permissions", func() {
		BeforeEach(func(ctx SpecContext) {
			database.Spec.Permissions = &apiv1.DatabasePermissionsSpec{
				Connect: []apiv1.UsageSpec{
					{Name: "ghost", Type: apiv1.GrantUsageSpecType},
					{Name: "public", Type: apiv1.RevokeUsageSpecType},
				},
			}
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
				WillReturnRows(sqlmock.NewRows([]string{""}).AddRow("1"))
			dbMock.ExpectExec(fmt.Sprintf("ALTER DATABASE %s OWNER TO %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
				pgx.Identifier{database.Spec.Owner}.Sanitize(),
			)).WillReturnResult(sqlmock.NewResult(0, 0))
			dbMock.ExpectQuery(expectedACLQuery).WithArgs(database.Spec.Name).
				WillReturnRows(sqlmock.NewRows([]string{"grantee", "privilege_type"}).
					AddRow(0, "CONNECT").AddRow(10, "CONNECT"))
			dbMock.ExpectQuery(expectedRoleOidQuery).WithArgs("ghost").
				WillReturnRows(sqlmock.NewRows([]string{"oid"}))
		})

		It("applies them and is not ready until every entry is applied", func(ctx SpecContext) {
			dbMock.ExpectExec(fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
			)).WillReturnResult(sqlmock.NewResult(0, 0))

			Expect(reconcileDatabase(ctx, fakeClient, r, database)).To(Succeed())

			Expect(database.Status.Permissions).To(ConsistOf(
				apiv1.DatabasePermissionStatus{
					Privilege: "CONNECT", Name: "ghost", Type: apiv1.GrantUsageSpecType,
					Applied: false, Message: "role does not exist",
				},
				apiv1.DatabasePermissionStatus{
					Privilege: "CONNECT", Name: "public", Type: apiv1.RevokeUsageSpecType,
					Applied: true,
				},
			))
			Expect(database.Status.Applied).Should(HaveValue(BeFalse()))
		})
	})

	Context("with database settings", func() {
		BeforeEach(func(ctx SpecContext) {
			database.Spec.Settings = []apiv1.SettingSpec{
				{Name: "max_connections", Value: "10"},
				{Name: "statement_timeout", Value: "30s"},
			}
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
				WillReturnRows(sqlmock.NewRows([]string{""}).AddRow("1"))
			dbMock.ExpectExec(fmt.Sprintf("ALTER DATABASE %s OWNER TO %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
				pgx.Identifier{database.Spec.Owner}.Sanitize(),
			)).WillReturnResult(sqlmock.NewResult(0, 0))
			dbMock.ExpectQuery(expectedSettingsQuery).WithArgs(database.Spec.Name).
				WillReturnRows(sqlmock.NewRows([]string{"unnest"}))
		})

		It("applies them and is not ready until every entry is applied", func(ctx SpecContext) {
			rejected := errors.New(`parameter "max_connections" cannot be changed without restarting the server`)
			dbMock.ExpectExec(`ALTER DATABASE "db-one" SET "max_connections" TO '10'`).
				WillReturnError(rejected)
			dbMock.ExpectExec(`ALTER DATABASE "db-one" SET "statement_timeout" TO '30s'`).
				WillReturnResult(sqlmock.NewResult(0, 0))

			Expect(reconcileDatabase(ctx, fakeClient, r, database)).To(Succeed())

			Expect(database.Status.Settings).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "max_connections", Applied: false, Message: rejected.Error()},
				{Name: "statement_timeout", Applied: true},
			}))
			Expect(database.Status.Applied).Should(HaveValue(BeFalse()))
		})

		It("is ready when every entry is applied", func(ctx SpecContext) {
			dbMock.ExpectExec(`ALTER DATABASE "db-one" SET "max_connections" TO '10'`).
				WillReturnResult(sqlmock.NewResult(0, 0))
			dbMock.ExpectExec(`ALTER DATABASE "db-one" SET "statement_timeout" TO '30s'`).
				WillReturnResult(sqlmock.NewResult(0, 0))

			Expect(reconcileDatabase(ctx, fakeClient, r, database)).To(Succeed())

			Expect(database.Status.Settings).To(Equal([]apiv1.DatabaseObjectStatus{
				{Name: "max_connections", Applied: true},
				{Name: "statement_timeout", Applied: true},
			}))
			Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
		})
	})

	When("reclaim policy is delete", func() {
		It("on deletion it removes finalizers and drops DB", func(ctx SpecContext) {
			// Mocking DetectDB
			expectedValue := sqlmock.NewRows([]string{""}).AddRow("0")
			dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
				WillReturnRows(expectedValue)

			// Mocking CreateDB
			expectedCreate := sqlmock.NewResult(0, 1)
			expectedQuery := fmt.Sprintf(
				"CREATE DATABASE %s OWNER %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
				pgx.Identifier{database.Spec.Owner}.Sanitize(),
			)
			expectCreateDatabase(dbMock, expectedQuery, expectedCreate, database.Spec.Name)

			// Mocking Drop Database
			expectedDrop := fmt.Sprintf("DROP DATABASE IF EXISTS %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
			)
			dbMock.ExpectExec(expectedDrop).WillReturnResult(sqlmock.NewResult(0, 1))

			err := reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).ToNot(HaveOccurred())

			// Plain successful reconciliation, finalizers have been created
			Expect(database.GetFinalizers()).NotTo(BeEmpty())
			Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
			Expect(database.Status.Message).Should(BeEmpty())

			// The next 2 lines are a hacky bit to make sure the next reconciler
			// call doesn't skip on account of Generation == ObservedGeneration.
			// See fake.Client known issues with `Generation`
			// https://pkg.go.dev/sigs.k8s.io/controller-runtime/pkg/client/fake@v0.19.0#NewClientBuilder
			database.SetGeneration(database.GetGeneration() + 1)
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			// We now look at the behavior when we delete the Database object
			Expect(fakeClient.Delete(ctx, database)).To(Succeed())

			err = reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	When("reclaim policy is delete but the object never reconciled", func() {
		It("on deletion it removes finalizers and does NOT drop the DB", func(ctx SpecContext) {
			// Model the state of a conflicting duplicate: it carries the
			// finalizer, but the exclusivity check blocked it before it could
			// apply anything, so it has no recorded reconciliation.
			database.Finalizers = []string{utils.DatabaseFinalizerName}
			Expect(fakeClient.Update(ctx, database)).To(Succeed())
			Expect(fakeClient.Delete(ctx, database)).To(Succeed())

			// No SQL is expected: dbMock would fail on any statement.
			err := reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	When("reclaim policy is retain", func() {
		It("on deletion it removes finalizers and does NOT drop the DB", func(ctx SpecContext) {
			database.Spec.ReclaimPolicy = apiv1.DatabaseReclaimRetain
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			// Mocking DetectDB
			expectedValue := sqlmock.NewRows([]string{""}).AddRow("0")
			dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
				WillReturnRows(expectedValue)

			// Mocking CreateDB
			expectedCreate := sqlmock.NewResult(0, 1)
			expectedQuery := fmt.Sprintf(
				"CREATE DATABASE %s OWNER %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
				pgx.Identifier{database.Spec.Owner}.Sanitize(),
			)
			expectCreateDatabase(dbMock, expectedQuery, expectedCreate, database.Spec.Name)

			err := reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).ToNot(HaveOccurred())

			// Plain successful reconciliation, finalizers have been created
			Expect(database.GetFinalizers()).NotTo(BeEmpty())
			Expect(database.Status.Applied).Should(HaveValue(BeTrue()))
			Expect(database.Status.Message).Should(BeEmpty())

			// The next 2 lines are a hacky bit to make sure the next reconciler
			// call doesn't skip on account of Generation == ObservedGeneration.
			// See fake.Client known issues with `Generation`
			// https://pkg.go.dev/sigs.k8s.io/controller-runtime/pkg/client/fake@v0.19.0#NewClientBuilder
			database.SetGeneration(database.GetGeneration() + 1)
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			// We now look at the behavior when we delete the Database object
			Expect(fakeClient.Delete(ctx, database)).To(Succeed())

			err = reconcileDatabase(ctx, fakeClient, r, database)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	When("the cluster is a replica", func() {
		It("on deletion it releases the finalizer without dropping the DB", func(ctx SpecContext) {
			// Mocking DetectDB
			expectedValue := sqlmock.NewRows([]string{""}).AddRow("0")
			dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
				WillReturnRows(expectedValue)

			// Mocking CreateDB
			expectedCreate := sqlmock.NewResult(0, 1)
			expectedQuery := fmt.Sprintf(
				"CREATE DATABASE %s OWNER %s",
				pgx.Identifier{database.Spec.Name}.Sanitize(),
				pgx.Identifier{database.Spec.Owner}.Sanitize(),
			)
			expectCreateDatabase(dbMock, expectedQuery, expectedCreate, database.Spec.Name)

			err := reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).ToNot(HaveOccurred())
			Expect(database.GetFinalizers()).NotTo(BeEmpty())

			// Demote the cluster to a replica after the finalizer was added.
			cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
				Enabled: ptr.To(true),
			}
			Expect(fakeClient.Update(ctx, cluster)).To(Succeed())

			// A real apiserver bumps the generation when deletionTimestamp is
			// set, which the fake client does not; simulate it so the reconciler
			// does not skip on Generation == ObservedGeneration.
			database.SetGeneration(database.GetGeneration() + 1)
			Expect(fakeClient.Update(ctx, database)).To(Succeed())

			// Deleting on a replica must release the finalizer without issuing a
			// DROP: no DROP is mocked, so any attempt would fail the AfterEach
			// ExpectationsWereMet check.
			Expect(fakeClient.Delete(ctx, database)).To(Succeed())

			err = reconcileDatabase(ctx, fakeClient, r, database)
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	It("fails reconciliation if cluster isn't found (deleted cluster)", func(ctx SpecContext) {
		// Since the fakeClient has the `cluster-example` cluster, let's reference
		// another cluster `cluster-other` that is not found by the fakeClient
		pgInstance := postgres.NewInstance().
			WithNamespace("default").
			WithPodName("cluster-other-1").
			WithClusterName("cluster-other")

		r = &DatabaseReconciler{
			Client:   fakeClient,
			Scheme:   schemeBuilder.BuildWithAllKnownScheme(),
			instance: pgInstance,
			getSuperUserDB: func() (*sql.DB, error) {
				return db, nil
			},
		}

		// Updating the Database object to reference the newly created Cluster
		database.Spec.ClusterRef.Name = "cluster-other"
		Expect(fakeClient.Update(ctx, database)).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).Should(HaveValue(BeFalse()))
		Expect(database.Status.Message).Should(ContainSubstring(
			fmt.Sprintf("%q not found", database.Spec.ClusterRef.Name)))
	})

	It("skips reconciliation if database object isn't found (deleted database)", func(ctx SpecContext) {
		// Initialize a new Database but without creating it in the K8S Cluster
		otherDatabase := &apiv1.Database{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "db-other",
				Namespace:  "default",
				Generation: 1,
			},
			Spec: apiv1.DatabaseSpec{
				ClusterRef: corev1.LocalObjectReference{
					Name: cluster.Name,
				},
				Name:  "db-one",
				Owner: "app",
			},
		}

		// Reconcile the database that hasn't been created in the K8S Cluster
		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: otherDatabase.Namespace,
			Name:      otherDatabase.Name,
		}})

		// Expect the reconciler to exit silently, since the object doesn't exist
		Expect(err).ToNot(HaveOccurred())
		Expect(result).Should(BeZero()) // nothing to do, since the DB is being deleted
	})

	It("drops database with ensure absent option", func(ctx SpecContext) {
		// Update the obj to set EnsureAbsent
		database.Spec.Ensure = apiv1.EnsureAbsent
		Expect(fakeClient.Update(ctx, database)).To(Succeed())

		expectedValue := sqlmock.NewResult(0, 1)
		expectedQuery := fmt.Sprintf(
			"DROP DATABASE IF EXISTS %s",
			pgx.Identifier{database.Spec.Name}.Sanitize(),
		)
		dbMock.ExpectExec(expectedQuery).WillReturnResult(expectedValue)

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).To(HaveValue(BeTrue()))
		Expect(database.Status.Message).To(BeEmpty())
		Expect(database.Status.ObservedGeneration).To(BeEquivalentTo(1))
	})

	It("marks as failed if the target Database is already being managed", func(ctx SpecContext) {
		// Let's force the database to have a past reconciliation
		database.Status.ObservedGeneration = 2
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		// A new Database Object targeting the same "db-one"
		dbDuplicate := &apiv1.Database{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "db-duplicate",
				Namespace:  "default",
				Generation: 1,
			},
			Spec: apiv1.DatabaseSpec{
				ClusterRef: corev1.LocalObjectReference{
					Name: cluster.Name,
				},
				Name:  "db-one",
				Owner: "app",
			},
		}

		// Expect(fakeClient.Create(ctx, currentManager)).To(Succeed())
		Expect(fakeClient.Create(ctx, dbDuplicate)).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, dbDuplicate)
		Expect(err).ToNot(HaveOccurred())

		expectedError := fmt.Sprintf("%q is already managed by object %q",
			dbDuplicate.Spec.Name, database.Name)
		Expect(dbDuplicate.Status.Applied).To(HaveValue(BeFalse()))
		Expect(dbDuplicate.Status.Message).To(ContainSubstring(expectedError))
		Expect(dbDuplicate.Status.ObservedGeneration).To(BeZero())
	})

	It("properly signals a database is on a replica cluster", func(ctx SpecContext) {
		initialCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
			Enabled: ptr.To(true),
		}
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(initialCluster))).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).Should(BeNil())
		Expect(database.Status.Message).Should(ContainSubstring("waiting for the cluster to become primary"))
		// The replica gate runs before the finalizer reconciler, so no
		// finalizer is added while the cluster is a replica.
		Expect(database.GetFinalizers()).Should(BeEmpty())
	})

	// The demotion behavior is identical across the three managed-object
	// controllers, and so are its tests.
	It("reports the replica condition when the cluster is demoted after apply", func(ctx SpecContext) { //nolint:dupl
		database.Status.Applied = ptr.To(true)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		initialCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
			Enabled: ptr.To(true),
		}
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(initialCluster))).To(Succeed())

		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: database.GetNamespace(),
			Name:      database.GetName(),
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(result.RequeueAfter).To(Equal(databaseReconciliationInterval))

		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(database), database)).To(Succeed())
		Expect(database.Status.Applied).To(BeNil())
		Expect(database.Status.Message).To(ContainSubstring("waiting for the cluster to become primary"))
		// the recorded reconciliation is kept, so the database retains the
		// ownership of the managed Postgres database
		Expect(database.Status.ObservedGeneration).To(Equal(database.Generation))
	})

	It("keeps an applied database untouched on pods other than the designated primary", func(ctx SpecContext) {
		database.Status.Applied = ptr.To(true)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		initialCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
			Enabled: ptr.To(true),
		}
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(initialCluster))).To(Succeed())
		cluster.Status.CurrentPrimary = "another-pod"
		cluster.Status.TargetPrimary = "another-pod"
		Expect(fakeClient.Status().Update(ctx, cluster)).To(Succeed())

		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: database.GetNamespace(),
			Name:      database.GetName(),
		}})
		Expect(err).ToNot(HaveOccurred())
		// the demotion may be racing a failover: poll until the designated
		// primary has reported the replica condition
		Expect(result.RequeueAfter).To(Equal(databaseReconciliationInterval))

		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(database), database)).To(Succeed())
		Expect(database.Status.Applied).To(HaveValue(BeTrue()))
		Expect(database.Status.ObservedGeneration).NotTo(BeZero())
	})

	It("re-applies a database when the cluster is promoted back", func(ctx SpecContext) {
		database.Status.Applied = ptr.To(true)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		initialCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
			Enabled: ptr.To(true),
		}
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(initialCluster))).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())
		Expect(database.Status.Applied).To(BeNil())

		demotedCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster.Enabled = ptr.To(false)
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(demotedCluster))).To(Succeed())

		expectedValue := sqlmock.NewRows([]string{""}).AddRow("1")
		dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
			WillReturnRows(expectedValue)
		expectedQuery := fmt.Sprintf("ALTER DATABASE %s OWNER TO %s",
			pgx.Identifier{database.Spec.Name}.Sanitize(),
			pgx.Identifier{database.Spec.Owner}.Sanitize(),
		)
		dbMock.ExpectExec(expectedQuery).WillReturnResult(sqlmock.NewResult(0, 1))

		err = reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).To(HaveValue(BeTrue()))
		Expect(database.Status.Message).To(BeEmpty())
		Expect(database.Status.ObservedGeneration).To(Equal(database.Generation))
	})

	It("retries the apply at the same generation after a failed reconciliation", func(ctx SpecContext) {
		// A previously failed reconciliation that left the recorded
		// reconciliation in place: the generation gate must not let it sit
		// at applied=false, the object has to be evaluated again.
		database.Status.Applied = ptr.To(false)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		expectedValue := sqlmock.NewRows([]string{""}).AddRow("1")
		dbMock.ExpectQuery(databaseDetectionQuery).WithArgs(database.Spec.Name).
			WillReturnRows(expectedValue)
		expectedQuery := fmt.Sprintf("ALTER DATABASE %s OWNER TO %s",
			pgx.Identifier{database.Spec.Name}.Sanitize(),
			pgx.Identifier{database.Spec.Owner}.Sanitize(),
		)
		dbMock.ExpectExec(expectedQuery).WillReturnResult(sqlmock.NewResult(0, 1))

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).To(HaveValue(BeTrue()))
		Expect(database.Status.Message).To(BeEmpty())
	})

	It("retains the ownership of the managed database across a demotion", func(ctx SpecContext) {
		database.Status.Applied = ptr.To(true)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		initialCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{
			Enabled: ptr.To(true),
		}
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(initialCluster))).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())
		Expect(database.Status.Applied).To(BeNil())

		// A second object targeting the same Postgres database, created
		// while the cluster is demoted
		dbDuplicate := &apiv1.Database{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "db-duplicate",
				Namespace:  "default",
				Generation: 1,
			},
			Spec: apiv1.DatabaseSpec{
				ClusterRef: corev1.LocalObjectReference{
					Name: cluster.Name,
				},
				Name:  database.Spec.Name,
				Owner: "app",
			},
		}
		Expect(fakeClient.Create(ctx, dbDuplicate)).To(Succeed())

		demotedCluster := cluster.DeepCopy()
		cluster.Spec.ReplicaCluster.Enabled = ptr.To(false)
		Expect(fakeClient.Patch(ctx, cluster, client.MergeFrom(demotedCluster))).To(Succeed())

		err = reconcileDatabase(ctx, fakeClient, r, dbDuplicate)
		Expect(err).ToNot(HaveOccurred())

		expectedError := fmt.Sprintf("%q is already managed by object %q",
			dbDuplicate.Spec.Name, database.Name)
		Expect(dbDuplicate.Status.Applied).To(HaveValue(BeFalse()))
		Expect(dbDuplicate.Status.Message).To(ContainSubstring(expectedError))
	})

	// The cluster-fetch behavior is identical across the three
	// managed-object controllers, and so are its tests.
	It("keeps a reconciled database status when the cluster cannot be fetched", func(ctx SpecContext) { //nolint:dupl
		database.Status.Applied = ptr.To(true)
		database.Status.ObservedGeneration = database.Generation
		Expect(fakeClient.Status().Update(ctx, database)).To(Succeed())

		Expect(fakeClient.Delete(ctx, cluster)).To(Succeed())

		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: database.GetNamespace(),
			Name:      database.GetName(),
		}})
		Expect(err).ToNot(HaveOccurred())
		Expect(result).To(Equal(ctrl.Result{}))

		Expect(fakeClient.Get(ctx, client.ObjectKeyFromObject(database), database)).To(Succeed())
		Expect(database.Status.Applied).To(HaveValue(BeTrue()))
		Expect(database.Status.Message).To(BeEmpty())
	})

	It("marks an unreconciled database as failed when the cluster cannot be fetched", func(ctx SpecContext) {
		Expect(fakeClient.Delete(ctx, cluster)).To(Succeed())

		err := reconcileDatabase(ctx, fakeClient, r, database)
		Expect(err).ToNot(HaveOccurred())

		Expect(database.Status.Applied).To(HaveValue(BeFalse()))
		Expect(database.Status.Message).To(ContainSubstring("while fetching the cluster"))
	})

	It("enqueues only the Databases of this instance's cluster on cluster events", func(ctx SpecContext) {
		mapFn := mapClusterToManagedResources(r.instance, fakeClient,
			func() client.ObjectList { return &apiv1.DatabaseList{} })

		// A database targeting another cluster in the same namespace
		other := database.DeepCopy()
		other.Name = "obj-other-cluster"
		other.ResourceVersion = ""
		other.Spec.ClusterRef.Name = "another-cluster"
		Expect(fakeClient.Create(ctx, other)).To(Succeed())

		Expect(mapFn(ctx, cluster)).To(ConsistOf(reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: database.GetNamespace(), Name: database.GetName()},
		}))
	})
})

func reconcileDatabase(
	ctx context.Context,
	fakeClient client.Client,
	r *DatabaseReconciler,
	database *apiv1.Database,
) error {
	GinkgoT().Helper()
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{
		Namespace: database.GetNamespace(),
		Name:      database.GetName(),
	}})
	Expect(err).ToNot(HaveOccurred())
	return fakeClient.Get(ctx, client.ObjectKey{
		Namespace: database.GetNamespace(),
		Name:      database.GetName(),
	}, database)
}
