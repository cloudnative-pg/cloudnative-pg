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
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
)

// secretsBundleSuffix is appended to the Cluster name to compute the name
// of the Secret that bundles every Secret the instance manager needs, so it
// can read them from a mounted volume instead of being granted direct API
// access to them.
const secretsBundleSuffix = "-bundle"

// monitoringBundleSuffix is appended to the Cluster name to compute the name
// of the Secret that bundles the Secrets and ConfigMaps with the custom
// monitoring queries. They live in their own bundle so that their size does
// not count against the limit of the secrets bundle.
const monitoringBundleSuffix = "-monitoring-bundle"

// SecretsBundlePrefix is prepended to the original Secret name to compute the
// key it is stored under in a bundle Secret's Data map. It is exported so
// the instance manager can parse the same encoding back out of the mounted
// bundle.
const SecretsBundlePrefix = "secret__"

// ConfigMapsBundlePrefix is the equivalent of SecretsBundlePrefix for the
// ConfigMaps, which are only found in the monitoring bundle.
const ConfigMapsBundlePrefix = "configmap__"

// SecretsBundleDirectory is the directory where the secrets bundle is mounted
const SecretsBundleDirectory = "/controller-secrets"

// MonitoringBundleDirectory is the directory where the monitoring bundle is
// mounted
const MonitoringBundleDirectory = "/controller-monitoring"

// GetSecretsBundleName returns the name of the Secret that bundles every
// Secret referenced by the given Cluster
func GetSecretsBundleName(clusterName string) string {
	return clusterName + secretsBundleSuffix
}

// GetMonitoringBundleName returns the name of the Secret that bundles the
// objects with the custom monitoring queries of the given Cluster
func GetMonitoringBundleName(clusterName string) string {
	return clusterName + monitoringBundleSuffix
}

// BuildSecretsBundle builds the Secret that bundles every Secret the instance
// manager needs, given their already-fetched content. Each bundled object is
// stored as its own JSON serialization (ResourceVersion included), so the
// instance manager can decode it straight back into a corev1.Secret with no
// separate wire format to keep in sync. This is a pure function: the caller
// is responsible for fetching, via GetInvolvedSecretNames, the objects passed
// in secrets.
func BuildSecretsBundle(
	cluster *apiv1.Cluster,
	secrets map[string]corev1.Secret,
) (*corev1.Secret, error) {
	return buildBundle(GetSecretsBundleName(cluster.Name), cluster, secrets, nil)
}

// BuildMonitoringBundle builds the Secret that bundles the Secrets and the
// ConfigMaps with the custom monitoring queries, with the same encoding as
// BuildSecretsBundle.
func BuildMonitoringBundle(
	cluster *apiv1.Cluster,
	secrets map[string]corev1.Secret,
	configMaps map[string]corev1.ConfigMap,
) (*corev1.Secret, error) {
	return buildBundle(GetMonitoringBundleName(cluster.Name), cluster, secrets, configMaps)
}

func buildBundle(
	name string,
	cluster *apiv1.Cluster,
	secrets map[string]corev1.Secret,
	configMaps map[string]corev1.ConfigMap,
) (*corev1.Secret, error) {
	data := make(map[string][]byte, len(secrets)+len(configMaps))

	if err := addToBundle(data, SecretsBundlePrefix, secrets); err != nil {
		return nil, err
	}

	if err := addToBundle(data, ConfigMapsBundlePrefix, configMaps); err != nil {
		return nil, err
	}

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
		},
		Data: data,
	}, nil
}

// addToBundle stores the JSON serialization of every given object in data,
// under its name with the given prefix
func addToBundle[T any](data map[string][]byte, prefix string, objects map[string]T) error {
	for name, object := range objects {
		entry, err := json.Marshal(object)
		if err != nil {
			return fmt.Errorf("while marshalling %q for the bundle: %w", prefix+name, err)
		}

		data[prefix+name] = entry
	}

	return nil
}
