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

package environment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/image/reference"
	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/postgres/version"
	"github.com/go-logr/logr"
	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/thoas/go-funk"
	corev1 "k8s.io/api/core/v1"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/config"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/namespaces"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	storageutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"

	// Import the client auth plugin package to allow use gke or ake to run tests
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	. "github.com/onsi/ginkgo/v2" //nolint
	. "github.com/onsi/gomega"    //nolint
)

const (
	// RetryTimeout retry timeout (in seconds) when a client api call or kubectl cli request get failed
	RetryTimeout = 60

	// StandardSuffix is the suffix for standard images
	StandardSuffix = "standard-trixie"

	// MinimalSuffix is the suffix for minimal images
	MinimalSuffix = "minimal-trixie"

	// SystemSuffix is the suffix for system images (includes barman-cloud tools)
	SystemSuffix = "system-trixie"

	// PostGISSuffix is the suffix for PostGIS images
	PostGISSuffix = "3-standard-trixie"

	// CatalogTypeMinimal is the type of the official catalogs with minimal
	// images and the image volume extensions
	CatalogTypeMinimal = "minimal"

	// CatalogTypeStandard is the type of the official catalogs with standard images
	CatalogTypeStandard = "standard"

	// CatalogFamilyPostGIS is the family of the official PostGIS catalogs,
	// whose images bundle PostGIS
	CatalogFamilyPostGIS = "postgis"
)

// Versions of the extension images used by the ImageVolume tests.
// The PostgreSQL major in extractVersion is only a Renovate lookup key:
// image tags are computed inside PostgisExtensionImage() and PgvectorExtensionImage(),
// based on the PostgreSQL major currently under test.
//
//nolint:lll
const (
	// renovate: datasource=docker depName=ghcr.io/cloudnative-pg/postgis-extension extractVersion=^(?<version>[\d.]+)-18-trixie$
	postgisExtensionVersion = "3.7.0"
	// renovate: datasource=docker depName=ghcr.io/cloudnative-pg/pgvector extractVersion=^(?<version>[\d.]+)-18-trixie$
	pgvectorExtensionVersion = "1.0.0"
)

// TestingEnvironment struct for operator testing
type TestingEnvironment struct {
	RestClientConfig           *rest.Config
	Client                     client.Client
	Interface                  kubernetes.Interface
	APIExtensionClient         apiextensionsclientset.Interface
	Ctx                        context.Context
	Scheme                     *runtime.Scheme
	Log                        logr.Logger
	PostgresImageName          string
	PostgresImageTag           string
	PostgresVersion            uint64
	DefaultStorageClass        string
	CSIStorageClass            string
	DefaultVolumeSnapshotClass string
	createdNamespaces          *uniqueStringSlice
}

type uniqueStringSlice struct {
	values []string
	mu     sync.RWMutex
}

func (a *uniqueStringSlice) generateUniqueName(prefix string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	process := GinkgoParallelProcess()

	for {
		potentialUniqueName := fmt.Sprintf("%s-%d-%d", prefix, process, funk.RandomInt(0, 9999))
		if !slices.Contains(a.values, potentialUniqueName) {
			a.values = append(a.values, potentialUniqueName)
			return potentialUniqueName
		}
	}
}

// NewTestingEnvironment creates the environment for testing
func NewTestingEnvironment() (*TestingEnvironment, error) {
	var env TestingEnvironment
	var err error
	env.RestClientConfig = ctrl.GetConfigOrDie()
	env.Interface = kubernetes.NewForConfigOrDie(env.RestClientConfig)
	env.APIExtensionClient = apiextensionsclientset.NewForConfigOrDie(env.RestClientConfig)
	env.Ctx = context.Background()
	env.Scheme = runtime.NewScheme()

	if err := volumesnapshotv1.AddToScheme(env.Scheme); err != nil {
		return nil, err
	}

	if err := monitoringv1.AddToScheme(env.Scheme); err != nil {
		return nil, err
	}

	flags := log.NewFlags(zap.Options{
		Development: true,
	})
	log.SetLogLevel(log.DebugLevelString)
	flags.ConfigureLogging()
	env.Log = log.GetLogger().WithName("e2e").GetLogger()
	log.SetLogger(env.Log)

	env.createdNamespaces = &uniqueStringSlice{}

	cfg := config.Current()

	imageReference := reference.New(cfg.Postgres.Image)
	env.PostgresImageName = imageReference.Name
	env.PostgresImageTag = imageReference.Tag

	postgresImageVersion, err := version.FromTag(imageReference.Tag)
	if err != nil {
		return nil, err
	}
	env.PostgresVersion = postgresImageVersion.Major()

	env.Client, err = client.New(env.RestClientConfig, client.Options{Scheme: env.Scheme})
	if err != nil {
		return nil, err
	}

	clientDiscovery, err := utils.GetDiscoveryClient()
	if err != nil {
		return nil, fmt.Errorf("could not get the discovery client: %w", err)
	}

	err = utils.DetectSecurityContextConstraints(clientDiscovery)
	if err != nil {
		return nil, fmt.Errorf("could not detect SeccompProfile support: %w", err)
	}

	// Storage classes left empty in the configuration are detected from
	// the cluster
	if cfg.Storage.StorageClass != "" {
		env.DefaultStorageClass = cfg.Storage.StorageClass
	} else {
		env.DefaultStorageClass, err = storageutils.GetDefaultStorageClassName(env.Ctx, env.Interface)
		if err != nil {
			return nil, fmt.Errorf("detecting default storage class: %w", err)
		}
	}

	if cfg.Storage.CSIStorageClass != "" {
		env.CSIStorageClass = cfg.Storage.CSIStorageClass
	} else {
		env.CSIStorageClass, err = storageutils.GetCSIStorageClassName(env.Ctx, env.Interface)
		if err != nil {
			return nil, fmt.Errorf("detecting CSI storage class: %w", err)
		}
	}

	if cfg.Storage.VolumeSnapshotClass != "" {
		env.DefaultVolumeSnapshotClass = cfg.Storage.VolumeSnapshotClass
	} else {
		env.DefaultVolumeSnapshotClass, err = storageutils.GetDefaultVolumeSnapshotClassName(
			env.Ctx, env.Interface, env.CSIStorageClass)
		if err != nil {
			return nil, fmt.Errorf("detecting default volume snapshot class: %w", err)
		}
	}

	// Write the resolved values back, so that helpers reading the
	// configuration see the detected classes too
	config.UpdateStorage(config.StorageConfiguration{
		StorageClass:        env.DefaultStorageClass,
		CSIStorageClass:     env.CSIStorageClass,
		VolumeSnapshotClass: env.DefaultVolumeSnapshotClass,
	})

	return &env, nil
}

// EventuallyExecCommand wraps the utils.ExecCommand pre-setting values constant during
// tests, wrapping it with an Eventually clause
func (env TestingEnvironment) EventuallyExecCommand(
	ctx context.Context,
	pod corev1.Pod,
	containerName string,
	timeout *time.Duration,
	command ...string,
) (string, string, error) {
	var stdOut, stdErr string
	var err error
	Eventually(func() error {
		stdOut, stdErr, err = utils.ExecCommand(ctx, env.Interface, env.RestClientConfig,
			pod, containerName, timeout, command...)
		if err != nil {
			return err
		}
		return nil
	}, RetryTimeout, objects.PollingTime).Should(Succeed())
	return stdOut, stdErr, err
}

// CreateUniqueTestNamespace creates a namespace by using the passed prefix.
// Return the namespace name and any errors encountered.
// The namespace is automatically cleaned up at the end of the test.
func (env TestingEnvironment) CreateUniqueTestNamespace(
	ctx context.Context,
	crudClient client.Client,
	namespacePrefix string,
	opts ...client.CreateOption,
) (string, error) {
	name := env.createdNamespaces.generateUniqueName(namespacePrefix)

	return name, namespaces.CreateTestNamespace(ctx, crudClient, env.Interface, env.RestClientConfig, name, opts...)
}

// StandardImageName returns the full image name for a standard Postgres image.
// Example: ghcr.io/cloudnative-pg/postgresql:17-standard-trixie
func (env *TestingEnvironment) StandardImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", env.PostgresImageName, tag, StandardSuffix)
}

// MinimalImageName returns the full image name for a minimal Postgres image.
// Example: ghcr.io/cloudnative-pg/postgresql:17-minimal-trixie
func (env *TestingEnvironment) MinimalImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", env.PostgresImageName, tag, MinimalSuffix)
}

// ErrOfficialCatalogNotInstalled is returned by OfficialCatalog when no
// official catalog matching the requested labels is installed in the test
// cluster
var ErrOfficialCatalogNotInstalled = errors.New("official image catalog not installed")

// OfficialCatalog returns the official ClusterImageCatalog of the given
// family and type (CatalogTypeMinimal or CatalogTypeStandard) installed in
// the test cluster. An empty family is the one set in the e2e configuration,
// that is the PostgreSQL catalogs. The catalog is selected by its
// images.cnpg.io labels: the family, the type, and the publisher and Debian
// release set in the e2e configuration.
// It returns ErrOfficialCatalogNotInstalled when no catalog matches, and an
// error when more than one does.
func (env *TestingEnvironment) OfficialCatalog(family, catalogType string) (*apiv1.ClusterImageCatalog, error) {
	catalogs := &apiv1.ClusterImageCatalogList{}
	catalogsConfig := config.Current().ImageCatalogs
	if family == "" {
		family = catalogsConfig.Family
	}
	selector := client.MatchingLabels{
		"images.cnpg.io/publisher": catalogsConfig.Publisher,
		"images.cnpg.io/type":      catalogType,
		"images.cnpg.io/family":    family,
		"images.cnpg.io/os":        catalogsConfig.OS,
	}
	if err := env.Client.List(env.Ctx, catalogs, selector); err != nil {
		return nil, fmt.Errorf("while listing the official %s %s image catalogs: %w", family, catalogType, err)
	}
	if len(catalogs.Items) == 0 {
		return nil, fmt.Errorf("%w: %s %s, with labels %v",
			ErrOfficialCatalogNotInstalled, family, catalogType, map[string]string(selector))
	}
	if len(catalogs.Items) > 1 {
		return nil, fmt.Errorf("expected exactly one official %s %s image catalog with labels %v, found %d",
			family, catalogType, map[string]string(selector), len(catalogs.Items))
	}
	return &catalogs.Items[0], nil
}

// PostGISImageName returns the full image name for the official CloudNativePG PostGIS image.
// Example: ghcr.io/cloudnative-pg/postgis:17-3-standard-trixie
func (env *TestingEnvironment) PostGISImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", config.Current().Postgres.PostGISImageRepository, tag, PostGISSuffix)
}

// OfficialStandardImageName returns the full image name for the official CloudNativePG standard Postgres image.
// This is used for major upgrade tests where source images must come from the official registry.
// Example: ghcr.io/cloudnative-pg/postgresql:16-standard-trixie
func (env *TestingEnvironment) OfficialStandardImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", config.Current().Postgres.ImageRepository, tag, StandardSuffix)
}

// OfficialMinimalImageName returns the full image name for the official CloudNativePG minimal Postgres image.
// This is used for major upgrade tests where source images must come from the official registry.
// Example: ghcr.io/cloudnative-pg/postgresql:16-minimal-trixie
func (env *TestingEnvironment) OfficialMinimalImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", config.Current().Postgres.ImageRepository, tag, MinimalSuffix)
}

// SystemImageName returns the full image name for a system Postgres image.
// System images include barman-cloud tools for backup and recovery.
// Example: ghcr.io/cloudnative-pg/postgresql:17-system-trixie
func (env *TestingEnvironment) SystemImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", env.PostgresImageName, tag, SystemSuffix)
}

// OfficialSystemImageName returns the full image name for the official CloudNativePG system Postgres image.
// This is used for major upgrade tests where source images must come from the official registry.
// System images include barman-cloud tools for backup and recovery.
// Example: ghcr.io/cloudnative-pg/postgresql:16-system-trixie
func (env *TestingEnvironment) OfficialSystemImageName(tag string) string {
	return fmt.Sprintf("%s:%s-%s", config.Current().Postgres.ImageRepository, tag, SystemSuffix)
}

// PostgisExtensionImage returns the PostGIS extension image matching the
// PostgreSQL major version under test.
func (env *TestingEnvironment) PostgisExtensionImage() string {
	return fmt.Sprintf("ghcr.io/cloudnative-pg/postgis-extension:%s-%d-trixie",
		postgisExtensionVersion, env.PostgresVersion)
}

// PgvectorExtensionImage returns the pgvector extension image matching the
// PostgreSQL major version under test.
func (env *TestingEnvironment) PgvectorExtensionImage() string {
	return fmt.Sprintf("ghcr.io/cloudnative-pg/pgvector:%s-%d-trixie",
		pgvectorExtensionVersion, env.PostgresVersion)
}
