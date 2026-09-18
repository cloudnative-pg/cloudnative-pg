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
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Monitoring bundle reconciliation", func() {
	const (
		namespace         = "app"
		operatorNamespace = "cnpg-system"
	)

	var (
		cluster    *apiv1.Cluster
		reconciler *ClusterReconciler
		cli        client.Client
		original   configuration.Data
	)

	getBundle := func(ctx SpecContext) corev1.Secret {
		var bundle corev1.Secret
		Expect(cli.Get(ctx, client.ObjectKey{
			Namespace: namespace,
			Name:      specs.GetMonitoringBundleName(cluster.Name),
		}, &bundle)).To(Succeed())
		return bundle
	}

	decodeConfigMap := func(bundle corev1.Secret, name string) corev1.ConfigMap {
		raw, ok := bundle.Data[specs.ConfigMapsBundlePrefix+name]
		Expect(ok).To(BeTrue(), "the bundle should contain configmap %q", name)
		var configMap corev1.ConfigMap
		Expect(json.Unmarshal(raw, &configMap)).To(Succeed())
		return configMap
	}

	decodeSecret := func(bundle corev1.Secret, name string) corev1.Secret {
		raw, ok := bundle.Data[specs.SecretsBundlePrefix+name]
		Expect(ok).To(BeTrue(), "the bundle should contain secret %q", name)
		var secret corev1.Secret
		Expect(json.Unmarshal(raw, &secret)).To(Succeed())
		return secret
	}

	BeforeEach(func() {
		original = *configuration.Current
		configuration.Current.OperatorNamespace = operatorNamespace
		configuration.Current.MonitoringQueriesConfigmap = "operator-queries"
		configuration.Current.MonitoringQueriesSecret = "operator-secret-queries"

		cluster = &apiv1.Cluster{
			TypeMeta: metav1.TypeMeta{
				Kind:       apiv1.ClusterKind,
				APIVersion: apiv1.SchemeGroupVersion.String(),
			},
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example", Namespace: namespace, UID: "cluster-uid"},
			Spec: apiv1.ClusterSpec{
				Monitoring: &apiv1.MonitoringConfiguration{
					CustomQueriesConfigMap: []apiv1.ConfigMapKeySelector{
						{
							LocalObjectReference: apiv1.LocalObjectReference{Name: apiv1.DefaultMonitoringConfigMapName},
							Key:                  apiv1.DefaultMonitoringKey,
						},
						{
							LocalObjectReference: apiv1.LocalObjectReference{Name: "user-queries"},
							Key:                  "queries.yaml",
						},
					},
					CustomQueriesSecret: []apiv1.SecretKeySelector{
						{
							LocalObjectReference: apiv1.LocalObjectReference{Name: apiv1.DefaultMonitoringSecretName},
							Key:                  apiv1.DefaultMonitoringKey,
						},
						{
							LocalObjectReference: apiv1.LocalObjectReference{Name: "user-secret"},
							Key:                  "queries.yaml",
						},
					},
				},
			},
		}

		cli = fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "operator-queries", Namespace: operatorNamespace},
					Data:       map[string]string{apiv1.DefaultMonitoringKey: "default", "other": "ignored"},
				},
				&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "operator-secret-queries", Namespace: operatorNamespace},
					Data:       map[string][]byte{apiv1.DefaultMonitoringKey: []byte("default secret")},
				},
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "user-queries", Namespace: namespace},
					Data:       map[string]string{"queries.yaml": "user"},
				},
				&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: "user-secret", Namespace: namespace},
					Data:       map[string][]byte{"queries.yaml": []byte("user secret")},
				},
			).
			Build()

		reconciler = &ClusterReconciler{Client: cli, Recorder: record.NewFakeRecorder(10)}
	})

	AfterEach(func() {
		*configuration.Current = original
	})

	It("bundles the objects with the queries of the cluster, owning the bundle", func(ctx SpecContext) {
		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		bundle := getBundle(ctx)
		Expect(bundle.OwnerReferences).To(HaveLen(1))
		Expect(bundle.OwnerReferences[0].Name).To(Equal(cluster.Name))
		Expect(decodeConfigMap(bundle, "user-queries").Data).To(HaveKeyWithValue("queries.yaml", "user"))
		Expect(decodeSecret(bundle, "user-secret").Data).To(HaveKeyWithValue("queries.yaml", []byte("user secret")))
	})

	It("bundles the default queries of the operator namespace under the name the cluster refers to",
		func(ctx SpecContext) {
			Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

			bundle := getBundle(ctx)
			defaultConfigMap := decodeConfigMap(bundle, apiv1.DefaultMonitoringConfigMapName)
			Expect(defaultConfigMap.Name).To(Equal(apiv1.DefaultMonitoringConfigMapName))
			Expect(defaultConfigMap.Data).To(Equal(map[string]string{apiv1.DefaultMonitoringKey: "default"}))

			defaultSecret := decodeSecret(bundle, apiv1.DefaultMonitoringSecretName)
			Expect(defaultSecret.Data).To(Equal(map[string][]byte{apiv1.DefaultMonitoringKey: []byte("default secret")}))
		})

	It("does not copy the default queries in the namespace of the cluster", func(ctx SpecContext) {
		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		var configMap corev1.ConfigMap
		err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: apiv1.DefaultMonitoringConfigMapName}, &configMap)
		Expect(err).To(HaveOccurred())
	})

	It("skips the objects that do not exist", func(ctx SpecContext) {
		Expect(cli.Delete(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "user-queries", Namespace: namespace},
		})).To(Succeed())

		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		Expect(getBundle(ctx).Data).ToNot(HaveKey(specs.ConfigMapsBundlePrefix + "user-queries"))
	})

	It("follows the changes of the default queries", func(ctx SpecContext) {
		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		var source corev1.ConfigMap
		Expect(cli.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: "operator-queries"}, &source)).To(Succeed())
		source.Data[apiv1.DefaultMonitoringKey] = "changed"
		Expect(cli.Update(ctx, &source)).To(Succeed())

		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		Expect(decodeConfigMap(getBundle(ctx), apiv1.DefaultMonitoringConfigMapName).Data).
			To(HaveKeyWithValue(apiv1.DefaultMonitoringKey, "changed"))
	})

	It("skips the default queries when the source has no queries", func(ctx SpecContext) {
		Expect(cli.Update(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "operator-queries", Namespace: operatorNamespace},
			Data:       map[string]string{"other": "ignored"},
		})).To(Succeed())

		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		bundle := getBundle(ctx)
		Expect(bundle.Data).ToNot(HaveKey(specs.ConfigMapsBundlePrefix + apiv1.DefaultMonitoringConfigMapName))
		Expect(bundle.Data).To(HaveKey(specs.SecretsBundlePrefix + apiv1.DefaultMonitoringSecretName))
	})

	It("reads the queries as they are when the default ones are not configured", func(ctx SpecContext) {
		configuration.Current.MonitoringQueriesConfigmap = ""
		Expect(cli.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: apiv1.DefaultMonitoringConfigMapName, Namespace: namespace},
			Data:       map[string]string{apiv1.DefaultMonitoringKey: "mine"},
		})).To(Succeed())

		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		Expect(decodeConfigMap(getBundle(ctx), apiv1.DefaultMonitoringConfigMapName).Data).
			To(HaveKeyWithValue(apiv1.DefaultMonitoringKey, "mine"))
	})

	It("creates an empty bundle for a cluster with no monitoring configuration", func(ctx SpecContext) {
		cluster.Spec.Monitoring = nil

		Expect(reconciler.reconcileMonitoringBundle(ctx, cluster)).To(Succeed())

		Expect(getBundle(ctx).Data).To(BeEmpty())
	})
})
