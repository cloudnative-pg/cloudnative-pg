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

package specs

import (
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Secrets bundle", func() {
	cluster := &apiv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thisCluster",
			Namespace: "default",
		},
	}

	It("names the bundle after the cluster, with a -bundle suffix", func() {
		Expect(GetSecretsBundleName(cluster.Name)).To(Equal("thisCluster-bundle"))
	})

	It("builds an empty bundle when there are no secrets", func() {
		bundle, err := BuildSecretsBundle(cluster, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(bundle.Name).To(Equal("thisCluster-bundle"))
		Expect(bundle.Namespace).To(Equal("default"))
		Expect(bundle.Data).To(BeEmpty())
	})

	It("stores one JSON entry per secret, keyed by secret__<name>, "+
		"decoding straight back into a corev1.Secret with its resourceVersion", func() {
		secrets := map[string]corev1.Secret{
			"superuser": {
				ObjectMeta: metav1.ObjectMeta{
					Name:            "superuser",
					ResourceVersion: "123",
				},
				Data: map[string][]byte{
					"username": []byte("postgres"),
					"password": []byte("secretpassword"),
				},
			},
		}

		bundle, err := BuildSecretsBundle(cluster, secrets)
		Expect(err).ToNot(HaveOccurred())
		Expect(bundle.Data).To(HaveLen(1))
		Expect(bundle.Data).To(HaveKey("secret__superuser"))

		var decoded corev1.Secret
		Expect(json.Unmarshal(bundle.Data["secret__superuser"], &decoded)).To(Succeed())
		Expect(decoded.ResourceVersion).To(Equal("123"))
		Expect(decoded.Data).To(Equal(map[string][]byte{
			"username": []byte("postgres"),
			"password": []byte("secretpassword"),
		}))
	})

	It("mounts the bundles readable by the owner and the group only", func() {
		volume := createBundleVolume(secretsBundleVolumeName, GetSecretsBundleName(cluster.Name))

		Expect(volume.Secret).ToNot(BeNil())
		Expect(volume.Secret.SecretName).To(Equal(GetSecretsBundleName(cluster.Name)))
		Expect(volume.Secret.DefaultMode).To(HaveValue(BeEquivalentTo(0o440)))
	})

	It("mounts both the secrets and the monitoring bundle", func() {
		volumes := createPostgresVolumes(cluster, "pod-1", nil)
		Expect(volumes).To(ContainElements(
			createBundleVolume(secretsBundleVolumeName, "thisCluster-bundle"),
			createBundleVolume(monitoringBundleVolumeName, "thisCluster-monitoring-bundle"),
		))

		mounts := CreatePostgresVolumeMounts(VolumeMountsConfig{Cluster: *cluster})
		Expect(mounts).To(ContainElements(
			corev1.VolumeMount{Name: secretsBundleVolumeName, MountPath: SecretsBundleDirectory, ReadOnly: true},
			corev1.VolumeMount{Name: monitoringBundleVolumeName, MountPath: MonitoringBundleDirectory, ReadOnly: true},
		))
	})
})

var _ = Describe("Monitoring bundle", func() {
	cluster := &apiv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "thisCluster",
			Namespace: "default",
		},
	}

	It("names the bundle after the cluster, with a -monitoring-bundle suffix", func() {
		Expect(GetMonitoringBundleName(cluster.Name)).To(Equal("thisCluster-monitoring-bundle"))
	})

	It("stores secrets and config maps under different keys, decoding back with their resourceVersion", func() {
		bundle, err := BuildMonitoringBundle(
			cluster,
			map[string]corev1.Secret{
				"queries": {
					ObjectMeta: metav1.ObjectMeta{Name: "queries", ResourceVersion: "1"},
					Data:       map[string][]byte{"queries": []byte("secret queries")},
				},
			},
			map[string]corev1.ConfigMap{
				"queries": {
					ObjectMeta: metav1.ObjectMeta{Name: "queries", ResourceVersion: "2"},
					Data:       map[string]string{"queries": "config map queries"},
				},
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(bundle.Name).To(Equal("thisCluster-monitoring-bundle"))
		Expect(bundle.Data).To(HaveLen(2))

		var secret corev1.Secret
		Expect(json.Unmarshal(bundle.Data["secret__queries"], &secret)).To(Succeed())
		Expect(secret.ResourceVersion).To(Equal("1"))
		Expect(secret.Data["queries"]).To(Equal([]byte("secret queries")))

		var configMap corev1.ConfigMap
		Expect(json.Unmarshal(bundle.Data["configmap__queries"], &configMap)).To(Succeed())
		Expect(configMap.ResourceVersion).To(Equal("2"))
		Expect(configMap.Data["queries"]).To(Equal("config map queries"))
	})
})
