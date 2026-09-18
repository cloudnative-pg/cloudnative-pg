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

// Package bundleclient provides a client.Client decorator that serves
// Secret and ConfigMap Get calls from the operator-built bundles mounted
// on disk, instead of hitting the Kubernetes API. This is what lets the
// instance manager work without any "secrets"/"configmaps" RBAC.
package bundleclient

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/management"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
)

// Client decorates a client.Client, serving Get calls for Secrets and
// ConfigMaps from the mounted bundles, and passing every other request
// through to the wrapped client unchanged.
type Client struct {
	// Client is the wrapped client, serving everything but Secret and
	// ConfigMap Get calls
	client.Client

	// secretsDirectory is where the secrets bundle is mounted
	secretsDirectory string

	// monitoringDirectory is where the monitoring bundle is mounted
	monitoringDirectory string
}

// NewClient returns a Client reading the secrets bundle, falling back to
// inner for anything that isn't a Secret or ConfigMap Get.
func NewClient(inner client.Client) *Client {
	return &Client{
		Client:              inner,
		secretsDirectory:    specs.SecretsBundleDirectory,
		monitoringDirectory: specs.MonitoringBundleDirectory,
	}
}

// NewControllerRuntimeClient returns a Client wrapping a new
// controller-runtime client built from the in-cluster configuration.
func NewControllerRuntimeClient() (*Client, error) {
	inner, err := management.NewControllerRuntimeClient()
	if err != nil {
		return nil, err
	}

	return NewClient(inner), nil
}

// Get implements client.Reader
func (c *Client) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	switch typed := obj.(type) {
	case *corev1.Secret:
		return c.getSecret(key.Name, typed)
	case *corev1.ConfigMap:
		return c.getConfigMap(key.Name, typed)
	}

	return c.Client.Get(ctx, key, obj, opts...)
}

// getSecret reads a Secret from the secrets bundle or, if it is not there,
// from the monitoring bundle, where the Secrets with the custom monitoring
// queries are
func (c *Client) getSecret(name string, secret *corev1.Secret) error {
	err := readBundleEntry(c.secretsDirectory, specs.SecretsBundlePrefix, name, corev1.Resource("secrets"), secret)
	if !apierrors.IsNotFound(err) {
		return err
	}

	return readBundleEntry(c.monitoringDirectory, specs.SecretsBundlePrefix, name, corev1.Resource("secrets"), secret)
}

// getConfigMap reads a ConfigMap from the monitoring bundle
func (c *Client) getConfigMap(name string, configMap *corev1.ConfigMap) error {
	return readBundleEntry(
		c.monitoringDirectory,
		specs.ConfigMapsBundlePrefix,
		name,
		corev1.Resource("configmaps"),
		configMap,
	)
}

// readBundleEntry reads, from the given directory, the bundle file of the
// object with the given name and JSON-decodes it directly into out, which
// is exactly what was passed to the bundle builder, ResourceVersion included.
// It returns a Kubernetes NotFound error if the object isn't in the bundle,
// and a BadRequest error if the name is not a valid Kubernetes object name,
// so that it can never be used to escape the bundle directory.
func readBundleEntry(
	directory, prefix, name string,
	resource schema.GroupResource,
	out client.Object,
) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		message := fmt.Sprintf("invalid %s name %q: %s", resource.Resource, name, strings.Join(errs, "; "))
		return apierrors.NewBadRequest(message)
	}

	path := filepath.Join(directory, prefix+name)

	content, err := os.ReadFile(path) //nolint:gosec
	if err != nil {
		if os.IsNotExist(err) {
			return apierrors.NewNotFound(resource, name)
		}
		return fmt.Errorf("while reading bundle entry %q: %w", path, err)
	}

	if err := json.Unmarshal(content, out); err != nil {
		return fmt.Errorf("while unmarshalling bundle entry %q: %w", path, err)
	}

	return nil
}
