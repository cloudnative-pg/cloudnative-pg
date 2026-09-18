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

package bundleclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("bundle client", func() {
	var (
		directory           string
		monitoringDirectory string
		cli                 *Client
	)

	writeEntryIn := func(dir, name string, obj any) {
		content, err := json.Marshal(obj)
		Expect(err).ToNot(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, name), content, 0o600)).To(Succeed())
	}
	writeEntry := func(name string, obj any) { writeEntryIn(directory, name, obj) }

	BeforeEach(func() {
		directory = GinkgoT().TempDir()
		monitoringDirectory = GinkgoT().TempDir()

		// The wrapped client holds a Secret that is not in the bundle, to tell
		// apart an object served from the bundle from one served by the API
		// server, and a ConfigMap that is not in the bundle either.
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		inner := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "a-pod", Namespace: "default"}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "only-in-api", Namespace: "default"}},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "a-config", Namespace: "default"},
				Data:       map[string]string{"queries": "SELECT 1"},
			},
		).Build()
		cli = NewClient(inner)
		cli.secretsDirectory = directory
		cli.monitoringDirectory = monitoringDirectory
	})

	It("reads a Secret from the bundle, not from the API server", func() {
		writeEntry(specs.SecretsBundlePrefix+"my-secret", corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "my-secret", ResourceVersion: "42"},
			Data:       map[string][]byte{"password": []byte("s3cret")},
		})

		var secret corev1.Secret
		Expect(cli.Get(context.Background(), client.ObjectKey{Name: "my-secret"}, &secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue("password", []byte("s3cret")))
		Expect(secret.ResourceVersion).To(Equal("42"))

		err := cli.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "only-in-api"}, &secret)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("reads a ConfigMap from the monitoring bundle, not from the API server", func() {
		writeEntryIn(monitoringDirectory, specs.ConfigMapsBundlePrefix+"queries", corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "queries", ResourceVersion: "7"},
			Data:       map[string]string{"queries": "SELECT 2"},
		})

		var configMap corev1.ConfigMap
		Expect(cli.Get(context.Background(), client.ObjectKey{Name: "queries"}, &configMap)).To(Succeed())
		Expect(configMap.Data).To(HaveKeyWithValue("queries", "SELECT 2"))
		Expect(configMap.ResourceVersion).To(Equal("7"))

		err := cli.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "a-config"}, &configMap)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("reads a Secret that is only in the monitoring bundle", func() {
		writeEntryIn(monitoringDirectory, specs.SecretsBundlePrefix+"queries", corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "queries"},
			Data:       map[string][]byte{"queries": []byte("SELECT 3")},
		})

		var secret corev1.Secret
		Expect(cli.Get(context.Background(), client.ObjectKey{Name: "queries"}, &secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue("queries", []byte("SELECT 3")))
	})

	It("prefers the secrets bundle when a Secret is in both bundles", func() {
		for dir, value := range map[string]string{directory: "credentials", monitoringDirectory: "monitoring"} {
			writeEntryIn(dir, specs.SecretsBundlePrefix+"shared", corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "shared"},
				Data:       map[string][]byte{"key": []byte(value)},
			})
		}

		var secret corev1.Secret
		Expect(cli.Get(context.Background(), client.ObjectKey{Name: "shared"}, &secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue("key", []byte("credentials")))
	})

	It("rejects invalid ConfigMap names", func() {
		var configMap corev1.ConfigMap
		err := cli.Get(context.Background(), client.ObjectKey{Name: "../../etc/passwd"}, &configMap)
		Expect(apierrors.IsBadRequest(err)).To(BeTrue())
	})

	It("reports a corrupted entry as an error, not as a missing object", func() {
		Expect(os.WriteFile(
			filepath.Join(directory, specs.SecretsBundlePrefix+"broken"), []byte("not json"), 0o600,
		)).To(Succeed())

		var secret corev1.Secret
		err := cli.Get(context.Background(), client.ObjectKey{Name: "broken"}, &secret)
		Expect(err).To(HaveOccurred())
		Expect(apierrors.IsNotFound(err)).To(BeFalse())
	})

	It("passes every other request to the wrapped client", func() {
		var pod corev1.Pod
		Expect(cli.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "a-pod"}, &pod)).To(Succeed())
	})

	DescribeTable("rejects names that are not valid object names",
		func(name string) {
			var secret corev1.Secret
			err := cli.Get(context.Background(), client.ObjectKey{Name: name}, &secret)
			Expect(apierrors.IsBadRequest(err)).To(BeTrue())
		},
		Entry("empty", ""),
		Entry("parent directory", "../../etc/passwd"),
		Entry("path separator", "a/b"),
		Entry("upper case", "Foo"),
	)

	It("reports a valid but missing name as not found", func() {
		var secret corev1.Secret
		err := cli.Get(context.Background(), client.ObjectKey{Name: "missing"}, &secret)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
})
