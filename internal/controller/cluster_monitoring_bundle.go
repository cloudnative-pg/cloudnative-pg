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
	"fmt"

	"github.com/cloudnative-pg/machinery/pkg/log"
	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/configuration"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
)

// monitoringObjectKey returns where the object with the custom monitoring
// queries that the Cluster refers to with the given name is read from, and
// whether it is the default set of queries. The default queries are read from
// the operator namespace, whatever name they have there.
func monitoringObjectKey(
	cluster *apiv1.Cluster,
	name string,
	defaultName string,
	operatorObjectName string,
) (key client.ObjectKey, isDefault bool) {
	if name == defaultName && operatorObjectName != "" {
		return client.ObjectKey{
			Namespace: configuration.Current.OperatorNamespace,
			Name:      operatorObjectName,
		}, true
	}

	return client.ObjectKey{Namespace: cluster.Namespace, Name: name}, false
}

// getMonitoringObject reads the object with the given key, returning false if
// it doesn't exist (yet)
func (r *ClusterReconciler) getMonitoringObject(
	ctx context.Context,
	key client.ObjectKey,
	object client.Object,
) (bool, error) {
	if err := r.Get(ctx, key, object); err != nil {
		if apierrs.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("while getting %q for the monitoring bundle: %w", key.Name, err)
	}

	return true, nil
}

// fetchMonitoringConfigMap fetches the ConfigMap with the custom monitoring
// queries with the given name. It returns nil if there is none.
func (r *ClusterReconciler) fetchMonitoringConfigMap(
	ctx context.Context,
	cluster *apiv1.Cluster,
	name string,
) (*corev1.ConfigMap, error) {
	key, isDefault := monitoringObjectKey(
		cluster, name, apiv1.DefaultMonitoringConfigMapName, configuration.Current.MonitoringQueriesConfigmap)

	var configMap corev1.ConfigMap
	found, err := r.getMonitoringObject(ctx, key, &configMap)
	if err != nil || !found {
		return nil, err
	}

	if !isDefault {
		return &configMap, nil
	}

	queries, ok := configMap.Data[apiv1.DefaultMonitoringKey]
	if !ok {
		log.FromContext(ctx).Warning("key not found while checking default metrics configMap",
			"key", apiv1.DefaultMonitoringKey, "configmap_name", configMap.Name)
		return nil, nil
	}

	// The default queries appear in the bundle with the name the Cluster refers to
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       cluster.Namespace,
			ResourceVersion: configMap.ResourceVersion,
		},
		Data: map[string]string{apiv1.DefaultMonitoringKey: queries},
	}, nil
}

// fetchMonitoringSecret fetches the Secret with the custom monitoring
// queries with the given name. It returns nil if there is none.
func (r *ClusterReconciler) fetchMonitoringSecret(
	ctx context.Context,
	cluster *apiv1.Cluster,
	name string,
) (*corev1.Secret, error) {
	key, isDefault := monitoringObjectKey(
		cluster, name, apiv1.DefaultMonitoringSecretName, configuration.Current.MonitoringQueriesSecret)

	var secret corev1.Secret
	found, err := r.getMonitoringObject(ctx, key, &secret)
	if err != nil || !found {
		return nil, err
	}

	if !isDefault {
		return &secret, nil
	}

	queries, ok := secret.Data[apiv1.DefaultMonitoringKey]
	if !ok {
		log.FromContext(ctx).Warning("key not found while checking default metrics secret",
			"key", apiv1.DefaultMonitoringKey, "secret_name", secret.Name)
		return nil, nil
	}

	// The default queries appear in the bundle with the name the Cluster refers to
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       cluster.Namespace,
			ResourceVersion: secret.ResourceVersion,
		},
		Data: map[string][]byte{apiv1.DefaultMonitoringKey: queries},
	}, nil
}

// reconcileMonitoringBundle ensures that the Secret bundling the objects
// with the custom monitoring queries exists and is up to date. The default
// queries, which the operator used to copy in every namespace with a Cluster,
// are read from the operator namespace and bundled with the other ones.
func (r *ClusterReconciler) reconcileMonitoringBundle(ctx context.Context, cluster *apiv1.Cluster) error {
	secrets := make(map[string]corev1.Secret)
	configMaps := make(map[string]corev1.ConfigMap)

	if monitoring := cluster.Spec.Monitoring; monitoring != nil {
		for _, reference := range monitoring.CustomQueriesConfigMap {
			configMap, err := r.fetchMonitoringConfigMap(ctx, cluster, reference.Name)
			if err != nil {
				return err
			}
			if configMap != nil {
				configMaps[reference.Name] = *configMap
			}
		}

		for _, reference := range monitoring.CustomQueriesSecret {
			secret, err := r.fetchMonitoringSecret(ctx, cluster, reference.Name)
			if err != nil {
				return err
			}
			if secret != nil {
				secrets[reference.Name] = *secret
			}
		}
	}

	proposedBundle, err := specs.BuildMonitoringBundle(cluster, secrets, configMaps)
	if err != nil {
		return fmt.Errorf("while building the monitoring bundle: %w", err)
	}

	return r.createOrPatchBundle(ctx, cluster, proposedBundle)
}
