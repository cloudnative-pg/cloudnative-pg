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
	"errors"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/certs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres/webserver/metricserver"
	instancecertificate "github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/instance/certificate"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// invalidClusterValidator drives the admission guard's validation-failure path,
// so EnsureResourceIsAdmitted short-circuits the reconcile loop with a requeue,
// reproducing an invalid cached Cluster.
type invalidClusterValidator struct{}

func (invalidClusterValidator) ValidateCreate(context.Context, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, errors.New("cluster is invalid")
}

func (invalidClusterValidator) ValidateUpdate(
	context.Context, *apiv1.Cluster, *apiv1.Cluster,
) (admission.Warnings, error) {
	return nil, nil
}

func (invalidClusterValidator) ValidateDelete(context.Context, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, nil
}

var _ = Describe("instance reconciler health probe certificate", func() {
	It("loads the server certificate even when the cached Cluster fails admission validation",
		func(ctx SpecContext) {
			const (
				namespace        = "default"
				clusterName      = "cluster-example"
				serverSecretName = clusterName + "-server"
			)

			root, err := certs.CreateRootCA("common-name", "organization-unit")
			Expect(err).ToNot(HaveOccurred())
			pair, err := root.CreateAndSignPair("host", certs.CertTypeServer, nil)
			Expect(err).ToNot(HaveOccurred())
			serverSecret := pair.GenerateCertificateSecret(namespace, serverSecretName)

			cluster := &apiv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
				Status: apiv1.ClusterStatus{
					Certificates: apiv1.CertificatesStatus{
						CertificatesConfiguration: apiv1.CertificatesConfiguration{
							ServerTLSSecret: serverSecretName,
						},
					},
				},
			}

			fakeClient := fake.NewClientBuilder().
				WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
				WithObjects(cluster, serverSecret).
				Build()

			pgInstance := postgres.NewInstance().
				WithNamespace(namespace).
				WithPodName(clusterName + "-1").
				WithClusterName(clusterName)

			reconciler := &InstanceReconciler{
				client:                fakeClient,
				instance:              pgInstance,
				certificateReconciler: instancecertificate.NewReconciler(fakeClient, pgInstance),
				admission:             &guard.Admission[*apiv1.Cluster]{Validator: invalidClusterValidator{}},
			}

			result, err := reconciler.Reconcile(ctx, reconcile.Request{})

			// The guard requeued without error: the loop short-circuited, so
			// nothing below the guard (RefreshSecrets included) ran.
			Expect(err).ToNot(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			// The probe certificate was still loaded, because the load runs
			// before the guard. This fails if the call is moved back below it.
			Expect(pgInstance.GetServerCertificate()).ToNot(BeNil())
		})
})

var _ = Describe("refreshConfigurationFiles", func() {
	It("reports the files it changed before failing", func(ctx SpecContext) {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cluster-example"},
		}

		// Without PG_VERSION the PostgreSQL configuration cannot be generated,
		// and that happens after pg_hba.conf and pg_ident.conf are written
		pgInstance := postgres.NewInstance()
		pgInstance.PgData = GinkgoT().TempDir()
		reconciler := &InstanceReconciler{instance: pgInstance}

		reloadNeeded, err := reconciler.refreshConfigurationFiles(ctx, cluster)

		Expect(err).To(HaveOccurred())
		Expect(reloadNeeded).To(BeTrue())
	})
})

// validClusterValidator lets every Cluster through the admission guard
type validClusterValidator struct{ invalidClusterValidator }

func (validClusterValidator) ValidateCreate(context.Context, *apiv1.Cluster) (admission.Warnings, error) {
	return nil, nil
}

var _ = Describe("instance reconciler fencing", func() {
	It("requests the fence before refreshing the secrets, which can fail", func(ctx SpecContext) {
		const (
			namespace        = "default"
			clusterName      = "cluster-example"
			serverSecretName = clusterName + "-server"
		)

		root, err := certs.CreateRootCA("common-name", "organization-unit")
		Expect(err).ToNot(HaveOccurred())
		pair, err := root.CreateAndSignPair("host", certs.CertTypeServer, nil)
		Expect(err).ToNot(HaveOccurred())
		serverSecret := pair.GenerateCertificateSecret(namespace, serverSecretName)

		// The secret of the client CA is missing: refreshing the secrets fails
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   namespace,
				Name:        clusterName,
				Annotations: map[string]string{utils.FencedInstanceAnnotation: `["cluster-example-1"]`},
			},
			Status: apiv1.ClusterStatus{
				Certificates: apiv1.CertificatesStatus{
					CertificatesConfiguration: apiv1.CertificatesConfiguration{
						ServerTLSSecret:      serverSecretName,
						ClientCASecret:       clusterName + "-ca",
						ReplicationTLSSecret: clusterName + "-replication",
					},
				},
			},
		}

		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster, serverSecret).
			Build()

		pgInstance := postgres.NewInstance().
			WithNamespace(namespace).
			WithPodName(clusterName + "-1").
			WithClusterName(clusterName)
		pgInstance.PgData = GinkgoT().TempDir()

		reconciler := &InstanceReconciler{
			client:                fakeClient,
			instance:              pgInstance,
			certificateReconciler: instancecertificate.NewReconciler(fakeClient, pgInstance),
			admission:             &guard.Admission[*apiv1.Cluster]{Validator: validClusterValidator{}},
			metricsServerExporter: metricserver.NewExporter(pgInstance, nil),
		}
		reconciler.firstReconcileDone.Store(true)

		received := make(chan postgres.InstanceCommand, 1)
		go func() {
			select {
			case req := <-pgInstance.GetInstanceCommandChan():
				received <- req
			case <-time.After(30 * time.Second):
			}
		}()

		result, _ := reconciler.Reconcile(ctx, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: namespace, Name: clusterName},
		})
		Eventually(received, 5*time.Second).Should(Receive(Equal(postgres.InstanceCommand("FenceOn"))))
		// The rest of the Cluster, as a new target for the lease, is applied by the next reconcile
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		// The shutdown uses the timeouts of this Cluster
		Expect(pgInstance.GetClusterOrDefault().Name).To(Equal(clusterName))
	})
})
