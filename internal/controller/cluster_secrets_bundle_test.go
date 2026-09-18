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
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Secrets bundle reconciliation", func() {
	const namespace = "default"

	var (
		cluster    *apiv1.Cluster
		reconciler *ClusterReconciler
		cli        client.Client
	)

	newSecret := func(name, value string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Data:       map[string][]byte{"value": []byte(value)},
		}
	}

	getBundle := func(ctx SpecContext) corev1.Secret {
		var bundle corev1.Secret
		Expect(cli.Get(ctx, client.ObjectKey{
			Namespace: namespace,
			Name:      specs.GetSecretsBundleName(cluster.Name),
		}, &bundle)).To(Succeed())
		return bundle
	}

	decodeSecret := func(bundle corev1.Secret, name string) corev1.Secret {
		raw, ok := bundle.Data[specs.SecretsBundlePrefix+name]
		Expect(ok).To(BeTrue(), "the bundle should contain secret %q", name)
		var secret corev1.Secret
		Expect(json.Unmarshal(raw, &secret)).To(Succeed())
		return secret
	}

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			TypeMeta: metav1.TypeMeta{
				Kind:       apiv1.ClusterKind,
				APIVersion: apiv1.SchemeGroupVersion.String(),
			},
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: namespace, UID: "cluster-uid"},
		}

		cli = fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(
				newSecret(cluster.GetReplicationSecretName(), "replication"),
				newSecret(cluster.GetClientCASecretName(), "client-ca"),
			).
			WithIndex(&apiv1.DatabaseRole{}, databaseRoleClusterKey, func(obj client.Object) []string {
				return []string{obj.(*apiv1.DatabaseRole).Spec.ClusterRef.Name}
			}).
			Build()

		reconciler = &ClusterReconciler{Client: cli, Recorder: record.NewFakeRecorder(10)}
	})

	It("bundles the secrets the instance manager needs", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		bundle := getBundle(ctx)
		replication := decodeSecret(bundle, cluster.GetReplicationSecretName())
		Expect(replication.Data).To(HaveKeyWithValue("value", []byte("replication")))
		decodeSecret(bundle, cluster.GetClientCASecretName())
	})

	It("makes the cluster own the bundle", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		bundle := getBundle(ctx)
		Expect(bundle.OwnerReferences).To(HaveLen(1))
		Expect(bundle.OwnerReferences[0].Name).To(Equal(cluster.Name))
		Expect(bundle.Labels).To(HaveKeyWithValue("cnpg.io/cluster", cluster.Name))
	})

	It("skips the secrets that do not exist yet", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		bundle := getBundle(ctx)
		Expect(bundle.Data).ToNot(HaveKey(specs.SecretsBundlePrefix + cluster.GetServerTLSSecretName()))
	})

	It("adds a secret to the bundle once it is created", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())
		Expect(getBundle(ctx).Data).ToNot(HaveKey(specs.SecretsBundlePrefix + cluster.GetServerTLSSecretName()))

		Expect(cli.Create(ctx, newSecret(cluster.GetServerTLSSecretName(), "server-tls"))).To(Succeed())
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		decodeSecret(getBundle(ctx), cluster.GetServerTLSSecretName())
	})

	It("updates the bundle when a secret changes", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		var replication corev1.Secret
		Expect(cli.Get(ctx, client.ObjectKey{
			Namespace: namespace, Name: cluster.GetReplicationSecretName(),
		}, &replication)).To(Succeed())
		replication.Data["value"] = []byte("rotated")
		Expect(cli.Update(ctx, &replication)).To(Succeed())

		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		updated := decodeSecret(getBundle(ctx), cluster.GetReplicationSecretName())
		Expect(updated.Data).To(HaveKeyWithValue("value", []byte("rotated")))
	})

	It("removes from the bundle a secret that was deleted", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		Expect(cli.Delete(ctx, newSecret(cluster.GetClientCASecretName(), ""))).To(Succeed())
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		Expect(getBundle(ctx).Data).ToNot(HaveKey(specs.SecretsBundlePrefix + cluster.GetClientCASecretName()))
	})

	It("does not write the bundle again when nothing changed", func(ctx SpecContext) {
		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())
		before := getBundle(ctx)

		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		Expect(getBundle(ctx).ResourceVersion).To(Equal(before.ResourceVersion))
	})

	It("bundles the password secret of a DatabaseRole", func(ctx SpecContext) {
		Expect(cli.Create(ctx, newSecret("role-password", "pwd"))).To(Succeed())
		Expect(cli.Create(ctx, &apiv1.DatabaseRole{
			ObjectMeta: metav1.ObjectMeta{Name: "role", Namespace: namespace},
			Spec: apiv1.DatabaseRoleSpec{
				RoleConfiguration: apiv1.RoleConfiguration{
					Name:           "app",
					PasswordSecret: &apiv1.LocalObjectReference{Name: "role-password"},
				},
				ClusterRef: corev1.LocalObjectReference{Name: cluster.Name},
			},
		})).To(Succeed())

		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		decodeSecret(getBundle(ctx), "role-password")
	})

	It("does not bundle the secrets of the clusters it does not manage", func(ctx SpecContext) {
		Expect(cli.Create(ctx, newSecret("other-password", "pwd"))).To(Succeed())

		Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

		Expect(getBundle(ctx).Data).ToNot(HaveKey(specs.SecretsBundlePrefix + "other-password"))
	})

	It("leaves out the secrets with the monitoring queries, which have their own bundle",
		func(ctx SpecContext) {
			Expect(cli.Create(ctx, newSecret("queries-secret", "queries"))).To(Succeed())
			cluster.Spec.Monitoring = &apiv1.MonitoringConfiguration{
				CustomQueriesSecret: []apiv1.SecretKeySelector{{
					LocalObjectReference: apiv1.LocalObjectReference{Name: "queries-secret"},
					Key:                  "queries.yaml",
				}},
			}

			Expect(reconciler.reconcileBundle(ctx, cluster)).To(Succeed())

			Expect(getBundle(ctx).Data).ToNot(HaveKey(specs.SecretsBundlePrefix + "queries-secret"))
		})
})

var _ = Describe("Pods created before the bundles", func() {
	const namespace = "default"

	var (
		cluster    *apiv1.Cluster
		reconciler *ClusterReconciler
	)

	newInstancePod := func(name string, volumes ...corev1.Volume) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels: map[string]string{
					utils.ClusterLabelName: cluster.Name,
					utils.PodRoleLabelName: string(utils.PodRoleInstance),
				},
			},
			Spec: corev1.PodSpec{Volumes: volumes},
		}
	}

	bundleVolumes := func() []corev1.Volume {
		return []corev1.Volume{{Name: "monitoring-bundle"}}
	}

	build := func(pods ...client.Object) {
		reconciler = &ClusterReconciler{
			Client: fake.NewClientBuilder().
				WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
				WithObjects(pods...).
				Build(),
		}
	}

	BeforeEach(func() {
		cluster = &apiv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: namespace}}
	})

	It("is detected when an instance Pod doesn't mount the bundles", func(ctx SpecContext) {
		build(newInstancePod("cluster-example-1", bundleVolumes()...), newInstancePod("cluster-example-2"))

		found, err := reconciler.hasPodsWithoutBundles(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(found).To(BeTrue())
	})

	It("is not detected when every instance Pod mounts the bundles", func(ctx SpecContext) {
		build(newInstancePod("cluster-example-1", bundleVolumes()...))

		found, err := reconciler.hasPodsWithoutBundles(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(found).To(BeFalse())
	})

	It("ignores the Pods that are not instances of the cluster", func(ctx SpecContext) {
		pooler := newInstancePod("pooler")
		pooler.Labels[utils.PodRoleLabelName] = string(utils.PodRolePooler)
		other := newInstancePod("other-cluster-1")
		other.Labels[utils.ClusterLabelName] = "other-cluster"
		build(pooler, other)

		found, err := reconciler.hasPodsWithoutBundles(ctx, cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(found).To(BeFalse())
	})
})
