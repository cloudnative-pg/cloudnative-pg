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

package postgres

import (
	"context"
	"strconv"
	"strings"

	"github.com/cloudnative-pg/machinery/pkg/image/reference"
	"github.com/cloudnative-pg/machinery/pkg/postgres/version"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/versions"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
)

const (
	// PGLocalSocketDir is the directory containing the PostgreSQL local socket
	PGLocalSocketDir = "/controller/run"
	// AppUser for app user
	AppUser = "app"
	// PostgresUser for postgres user
	PostgresUser = "postgres"
	// AppDBName database name app
	AppDBName = "app"
	// PostgresDBName database name postgres
	PostgresDBName = "postgres"
	// TablespaceDefaultName is the default tablespace location
	TablespaceDefaultName = "pg_default"
)

// CountReplicas counts the number of replicas attached to an instance
func CountReplicas(
	ctx context.Context,
	crudClient client.Client,
	kubeInterface kubernetes.Interface,
	restConfig *rest.Config,
	pod *corev1.Pod,
	retryTimeout int,
) (int, error) {
	query := "SELECT count(*) FROM pg_catalog.pg_stat_replication"
	stdOut, _, err := exec.EventuallyExecQueryInInstancePod(
		ctx, crudClient, kubeInterface, restConfig,
		exec.PodLocator{
			Namespace: pod.Namespace,
			PodName:   pod.Name,
		}, AppDBName,
		query,
		retryTimeout,
		objects.PollingTime,
	)
	if err != nil {
		return 0, nil
	}
	return strconv.Atoi(strings.Trim(stdOut, "\n"))
}

// GetCurrentTimestamp getting current time stamp from postgres server
func GetCurrentTimestamp(
	ctx context.Context,
	crudClient client.Client,
	kubeInterface kubernetes.Interface,
	restConfig *rest.Config,
	namespace, clusterName string,
) (string, error) {
	row, err := RunQueryRowOverForward(
		ctx,
		crudClient,
		kubeInterface,
		restConfig,
		namespace,
		clusterName,
		AppDBName,
		apiv1.ApplicationUserSecretSuffix,
		"select TO_CHAR(CURRENT_TIMESTAMP,'YYYY-MM-DD HH24:MI:SS.US');",
	)
	if err != nil {
		return "", err
	}

	var currentTimestamp string
	if err = row.Scan(&currentTimestamp); err != nil {
		return "", err
	}

	return currentTimestamp, nil
}

// GetCurrentTimestampRFC3339 gets the current time stamp from the postgres
// server, formatted as an RFC3339 string in UTC
func GetCurrentTimestampRFC3339(
	ctx context.Context,
	crudClient client.Client,
	kubeInterface kubernetes.Interface,
	restConfig *rest.Config,
	namespace, clusterName string,
) (string, error) {
	row, err := RunQueryRowOverForward(
		ctx,
		crudClient,
		kubeInterface,
		restConfig,
		namespace,
		clusterName,
		AppDBName,
		apiv1.ApplicationUserSecretSuffix,
		`select TO_CHAR(CURRENT_TIMESTAMP AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"');`,
	)
	if err != nil {
		return "", err
	}

	var currentTimestamp string
	if err = row.Scan(&currentTimestamp); err != nil {
		return "", err
	}

	return currentTimestamp, nil
}

// BumpPostgresImageMajorVersion returns a postgresImage incrementing the major version of the argument (if available)
func BumpPostgresImageMajorVersion(postgresImage string) (string, error) {
	imageReference := reference.New(postgresImage)

	postgresImageVersion, err := version.FromTag(imageReference.Tag)
	if err != nil {
		return "", err
	}

	targetPostgresImageMajorVersionInt := postgresImageVersion.Major() + 1

	defaultImageVersion, err := version.FromTag(reference.New(versions.DefaultImageName).Tag)
	if err != nil {
		return "", err
	}

	if targetPostgresImageMajorVersionInt >= defaultImageVersion.Major() {
		return postgresImage, nil
	}

	// Keep the variant (e.g. "-system-trixie"): bare major tags are frozen legacy aliases.
	tag := strconv.FormatUint(targetPostgresImageMajorVersionInt, 10)
	if _, variant, found := strings.Cut(imageReference.Tag, "-"); found {
		tag += "-" + variant
	}
	imageReference.Tag = tag

	return imageReference.GetNormalizedName(), nil
}

// IsLatestMajor returns true if the given postgresImage is using latest Postgres major version
func IsLatestMajor(postgresImage string) bool {
	// Get the current tag
	currentImageReference := reference.New(postgresImage)
	currentImageVersion, err := version.FromTag(currentImageReference.Tag)
	if err != nil {
		return false
	}
	// Get the default tag
	defaultImageReference := reference.New(versions.DefaultImageName)
	defaultImageVersion, err := version.FromTag(defaultImageReference.Tag)
	if err != nil {
		return false
	}

	return currentImageVersion.Major() >= defaultImageVersion.Major()
}
