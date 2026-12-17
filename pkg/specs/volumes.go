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
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
)

// PgWalVolumePath is the path used by the WAL volume when present
const PgWalVolumePath = "/var/lib/postgresql/wal"

// kubeAPIAccessVolumeName is the name of the volume projecting the
// ServiceAccount token when the automatic mount is disabled
const kubeAPIAccessVolumeName = "kube-api-access"

// kubeAPIAccessMountPath is the canonical path where Kubernetes clients
// expect the ServiceAccount credentials to be mounted
const kubeAPIAccessMountPath = "/var/run/secrets/kubernetes.io/serviceaccount"

// PgWalVolumePgWalPath is the path of pg_wal directory inside the WAL volume when present
const PgWalVolumePgWalPath = "/var/lib/postgresql/wal/pg_wal"

// PgTablespaceVolumePath is the base path used by tablespace when present
const PgTablespaceVolumePath = "/var/lib/postgresql/tablespaces"

// pgdataVolumeName is the name of the PGDATA volume
const pgdataVolumeName = "pgdata"

// bundleFileMode is the permission of the files of the bundles
const bundleFileMode int32 = 0o440

// secretsBundleVolumeName is the name of the volume mounting the secrets bundle
const secretsBundleVolumeName = "secrets-bundle"

// monitoringBundleVolumeName is the name of the volume mounting the
// monitoring bundle
const monitoringBundleVolumeName = "monitoring-bundle"

// MountForTablespace returns the normalized tablespace volume name for a given
// tablespace, on a cluster pod
func MountForTablespace(tablespaceName string) string {
	return path.Join(PgTablespaceVolumePath, tablespaceName)
}

// LocationForTablespace returns the data location for tablespace on a cluster pod
func LocationForTablespace(tablespaceName string) string {
	return path.Join(MountForTablespace(tablespaceName), "data")
}

// convertPostgresIDToK8sName returns a postgres identifier without the characters
// that are illegal in K8s names and domains. (Lowercase RFC 1123)
func convertPostgresIDToK8sName(tablespaceName string) string {
	name := convertPostgresIDToK8s(tablespaceName)
	name = strings.ReplaceAll(name, "_", "-") // reversible
	name = strings.ToLower(name)              // irreversible
	return name
}

// convertPostgresIDToK8s transforms a postgres identifier to be a valid K8s
// label.
//
// NOTE: this is a reversible transformation, as we swap invalid K8s chars into invalid PG chars
func convertPostgresIDToK8s(tablespaceName string) string {
	// Postgres identifiers can begin with _ or a letter, K8's must begin
	// with an alphanumeric. We convert _ to 1 in this edge case
	if strings.HasPrefix(tablespaceName, "_") {
		tablespaceName = strings.Replace(tablespaceName, "_", "1", 1)
	}
	name := strings.ReplaceAll(tablespaceName, "$", "-")
	return name
}

// PvcNameForTablespace returns the normalized tablespace PVC name for a given
// tablespace, on a cluster pod
func PvcNameForTablespace(podName, tablespaceName string) string {
	return podName + apiv1.TablespaceVolumeInfix + convertPostgresIDToK8sName(tablespaceName)
}

// VolumeMountNameForTablespace returns the normalized tablespace volume name for a given
// tablespace, on a cluster pod
func VolumeMountNameForTablespace(tablespaceName string) string {
	return "tbs-" + convertPostgresIDToK8sName(tablespaceName)
}

// SnapshotBackupNameForTablespace returns the volume snapshot backup name for the tablespace
func SnapshotBackupNameForTablespace(backupName, tablespaceName string) string {
	return backupName + apiv1.TablespaceVolumeInfix + convertPostgresIDToK8sName(tablespaceName)
}

func createPostgresVolumes(
	cluster *apiv1.Cluster,
	podName string,
	extensions []apiv1.ExtensionConfiguration,
) []corev1.Volume {
	result := []corev1.Volume{
		{
			Name: pgdataVolumeName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: podName,
				},
			},
		},
		createEphemeralVolume(cluster),
		{
			Name: "shm",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					Medium:    "Memory",
					SizeLimit: cluster.Spec.EphemeralVolumesSizeLimit.GetShmLimit(),
				},
			},
		},
	}

	if cluster.ShouldCreateWalArchiveVolume() {
		result = append(result,
			corev1.Volume{
				Name: "pg-wal",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
						ClaimName: podName + apiv1.WalArchiveVolumeSuffix,
					},
				},
			})
	}

	// we should create volumeMounts in fixed sequence as podSpec will store it in annotation and
	// later it will be  retrieved to do deepEquals
	if cluster.ContainsTablespaces() {
		// Try to get a fix order of name
		tbsNames := getSortedTablespaceList(cluster)
		for i := range tbsNames {
			result = append(result,
				corev1.Volume{
					Name: VolumeMountNameForTablespace(tbsNames[i]),
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: PvcNameForTablespace(podName, tbsNames[i]),
						},
					},
				},
			)
		}
	}

	if cluster.ShouldCreateProjectedVolume() {
		result = append(result, createProjectedVolume(cluster))
	}

	result = append(result, createKubeAPIAccessVolume())

	result = append(result,
		createBundleVolume(secretsBundleVolumeName, GetSecretsBundleName(cluster.Name)),
		createBundleVolume(monitoringBundleVolumeName, GetMonitoringBundleName(cluster.Name)),
	)

	result = append(result, CreateExtensionVolumes(extensions)...)

	return result
}

// MountsBundles returns whether the given Pod mounts the bundles with the
// Secrets and the ConfigMaps the instance manager needs. The Pods created by
// previous versions of the operator don't.
func MountsBundles(pod *corev1.Pod) bool {
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == monitoringBundleVolumeName {
			return true
		}
	}

	return false
}

// createBundleVolume creates the volume mounting a Secret that bundles the
// objects the instance manager needs. It is mounted
// with no Items filter: kubelet then projects whatever keys currently exist
// in the bundle, so the Pod spec never needs to change again when the set
// of bundled objects changes. The files are readable by the owner and the
// group only: kubelet gives the group to the fsGroup of the Pod, which is the
// user running the instance manager.
func createBundleVolume(volumeName, secretName string) corev1.Volume {
	return corev1.Volume{
		Name: volumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  secretName,
				DefaultMode: ptr.To(bundleFileMode),
			},
		},
	}
}

func createVolumesAndVolumeMountsForSQLRefs(
	folder postInitFolder,
	refs *apiv1.SQLRefs,
) ([]corev1.Volume, []corev1.VolumeMount) {
	var suffix string
	switch folder {
	case postInitApplicationSQLRefsFolder:
		suffix = "post-init-application"
	case postInitTemplateQLRefsFolder:
		suffix = "post-init-template"
	case postInitSQLRefsFolder:
		suffix = "post-init"
	}

	length := len(refs.ConfigMapRefs) + len(refs.SecretRefs)
	digitsCount := len(fmt.Sprintf("%d", length))
	volumes := make([]corev1.Volume, 0, length)
	volumeMounts := make([]corev1.VolumeMount, 0, length)

	for i := range refs.SecretRefs {
		volumes = append(volumes, corev1.Volume{
			Name: fmt.Sprintf("%0*d-%s-sql", digitsCount, i, suffix),
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: refs.SecretRefs[i].Name,
					Items: []corev1.KeyToPath{
						{
							Key:  refs.SecretRefs[i].Key,
							Path: fmt.Sprintf("%0*d.sql", digitsCount, i),
						},
					},
				},
			},
		})

		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      fmt.Sprintf("%0*d-%s-sql", digitsCount, i, suffix),
			MountPath: fmt.Sprintf("%s/%0*d.sql", folder, digitsCount, i),
			SubPath:   fmt.Sprintf("%0*d.sql", digitsCount, i),
			ReadOnly:  true,
		})
	}

	for i := range refs.ConfigMapRefs {
		volumes = append(volumes, corev1.Volume{
			Name: fmt.Sprintf("%0*d-%s-sql", digitsCount, i+len(refs.SecretRefs), suffix),
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: refs.ConfigMapRefs[i].Name,
					},
					Items: []corev1.KeyToPath{
						{
							Key:  refs.ConfigMapRefs[i].Key,
							Path: fmt.Sprintf("%0*d.sql", digitsCount, i+len(refs.SecretRefs)),
						},
					},
				},
			},
		})

		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      fmt.Sprintf("%0*d-%s-sql", digitsCount, i+len(refs.SecretRefs), suffix),
			MountPath: fmt.Sprintf("%s/%0*d.sql", folder, digitsCount, i+len(refs.SecretRefs)),
			SubPath:   fmt.Sprintf("%0*d.sql", digitsCount, i+len(refs.SecretRefs)),
			ReadOnly:  true,
		})
	}

	return volumes, volumeMounts
}

// VolumeMountsConfig holds all parameters for CreatePostgresVolumeMounts.
type VolumeMountsConfig struct {
	// Cluster is the cluster whose spec drives which volumes are created.
	Cluster apiv1.Cluster
	// Extensions is the list of extension configurations whose binaries
	// require dedicated volume mounts.
	Extensions []apiv1.ExtensionConfiguration
	// NeedsKubeAPIAccess controls whether the kube-api-access projected volume
	// mount is included. Set to false for containers that do not need
	// Kubernetes API access (e.g. the bootstrap init container).
	NeedsKubeAPIAccess bool
}

// CreatePostgresVolumeMounts creates the volume mounts that are used
// by PostgreSQL Pods
func CreatePostgresVolumeMounts(cfg VolumeMountsConfig) []corev1.VolumeMount {
	cluster := cfg.Cluster
	extensions := cfg.Extensions

	volumeMounts := []corev1.VolumeMount{
		{
			Name:      pgdataVolumeName,
			MountPath: "/var/lib/postgresql/data",
		},
		{
			Name:      "scratch-data",
			MountPath: "/run",
		},
		{
			Name:      "scratch-data",
			MountPath: postgres.ScratchDataDirectory,
		},
		{
			Name:      "shm",
			MountPath: "/dev/shm",
		},
	}

	if cluster.ShouldCreateWalArchiveVolume() {
		volumeMounts = append(volumeMounts,
			corev1.VolumeMount{
				Name:      "pg-wal",
				MountPath: PgWalVolumePath,
			},
		)
	}

	if cluster.ShouldCreateProjectedVolume() {
		volumeMounts = append(volumeMounts,
			corev1.VolumeMount{
				Name:      "projected",
				MountPath: postgres.ProjectedVolumeDirectory,
			},
		)
	}

	if cfg.NeedsKubeAPIAccess {
		volumeMounts = append(volumeMounts,
			corev1.VolumeMount{
				Name:      kubeAPIAccessVolumeName,
				MountPath: kubeAPIAccessMountPath,
				ReadOnly:  true,
			},
		)
	}

	volumeMounts = append(volumeMounts,
		corev1.VolumeMount{
			Name:      secretsBundleVolumeName,
			MountPath: SecretsBundleDirectory,
			ReadOnly:  true,
		},
		corev1.VolumeMount{
			Name:      monitoringBundleVolumeName,
			MountPath: MonitoringBundleDirectory,
			ReadOnly:  true,
		},
	)

	// we should create volumeMounts in fixed sequence as podSpec will store it in annotation and
	// later it will be  retrieved to do deepEquals
	if cluster.ContainsTablespaces() {
		tbsNames := getSortedTablespaceList(&cluster)
		for i := range tbsNames {
			volumeMounts = append(volumeMounts,
				corev1.VolumeMount{
					Name:      VolumeMountNameForTablespace(tbsNames[i]),
					MountPath: MountForTablespace(tbsNames[i]),
				},
			)
		}
	}

	volumeMounts = append(volumeMounts, CreateExtensionVolumeMounts(extensions)...)

	return volumeMounts
}

func getSortedTablespaceList(cluster *apiv1.Cluster) []string {
	// Try to get a fix order of name
	tbsNames := make([]string, len(cluster.Spec.Tablespaces))
	i := 0
	for _, tbsConfig := range cluster.Spec.Tablespaces {
		tbsNames[i] = tbsConfig.Name
		i++
	}
	sort.Strings(tbsNames)
	return tbsNames
}

func createEphemeralVolume(cluster *apiv1.Cluster) corev1.Volume {
	scratchVolumeSource := corev1.VolumeSource{}
	if cluster.Spec.EphemeralVolumeSource != nil {
		scratchVolumeSource.Ephemeral = cluster.Spec.EphemeralVolumeSource
	} else {
		scratchVolumeSource.EmptyDir = &corev1.EmptyDirVolumeSource{
			SizeLimit: cluster.Spec.EphemeralVolumesSizeLimit.GetTemporaryDataLimit(),
		}
	}
	return corev1.Volume{
		Name:         "scratch-data",
		VolumeSource: scratchVolumeSource,
	}
}

func createProjectedVolume(cluster *apiv1.Cluster) corev1.Volume {
	return corev1.Volume{
		Name: "projected",
		VolumeSource: corev1.VolumeSource{
			Projected: cluster.Spec.ProjectedVolumeTemplate.DeepCopy(),
		},
	}
}

// createKubeAPIAccessVolume replicates the `kube-api-access-*` projected
// volume that the ServiceAccount admission controller would have injected
// if the token automount were not disabled (see TokenVolumeSource in
// kubernetes/plugin/pkg/admission/serviceaccount), keeping the instance
// manager able to reach the Kubernetes API.
func createKubeAPIAccessVolume() corev1.Volume {
	return corev1.Volume{
		Name: kubeAPIAccessVolumeName,
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				DefaultMode: ptr.To(corev1.ProjectedVolumeSourceDefaultMode),
				Sources: []corev1.VolumeProjection{
					{
						ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
							Path:              "token",
							ExpirationSeconds: ptr.To[int64](3607),
						},
					},
					{
						ConfigMap: &corev1.ConfigMapProjection{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "kube-root-ca.crt",
							},
							Items: []corev1.KeyToPath{
								{
									Key:  "ca.crt",
									Path: "ca.crt",
								},
							},
						},
					},
					{
						DownwardAPI: &corev1.DownwardAPIProjection{
							Items: []corev1.DownwardAPIVolumeFile{
								{
									Path: "namespace",
									FieldRef: &corev1.ObjectFieldSelector{
										APIVersion: "v1",
										FieldPath:  "metadata.namespace",
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

// SanitizeExtensionNameForVolume returns a prefixed, RFC 1123 compliant
// volume name for an extension.
//
// The 4-character "ext-" prefix is what bounds ExtensionConfiguration.Name
// to MaxLength=59 (RFC 1123 label limit of 63, minus the prefix). The
// upgrade-target counterpart uses an equally-sized "new-" prefix on purpose,
// so adjusting either one requires updating the API's MaxLength too.
func SanitizeExtensionNameForVolume(extensionName string) string {
	return "ext-" + strings.ReplaceAll(extensionName, "_", "-")
}

// SanitizeExtensionNameForUpgradeTargetVolume returns the RFC 1123 compliant
// volume name for a target-version extension during a major upgrade. The
// distinct prefix guarantees no collision with steady-state volumes (which
// start with "ext-") regardless of the extension name. See
// SanitizeExtensionNameForVolume for the prefix-vs-MaxLength accounting.
func SanitizeExtensionNameForUpgradeTargetVolume(extensionName string) string {
	return "new-" + strings.ReplaceAll(extensionName, "_", "-")
}

// getExtensions returns the extension configuration from the cluster status,
// or nil when PGDataImageInfo is not set.
func getExtensions(cluster *apiv1.Cluster) []apiv1.ExtensionConfiguration {
	if cluster.Status.PGDataImageInfo == nil {
		return nil
	}
	return cluster.Status.PGDataImageInfo.Extensions
}

// CreateExtensionVolumes creates the extensions' ImageVolumes that are used
// by PostgreSQL Pods
func CreateExtensionVolumes(extensions []apiv1.ExtensionConfiguration) []corev1.Volume {
	return createExtensionVolumes(extensions, SanitizeExtensionNameForVolume)
}

// CreateUpgradeTargetExtensionVolumes creates the ImageVolumes for target-version
// extensions to be mounted alongside source-version extensions during a major
// upgrade Job.
func CreateUpgradeTargetExtensionVolumes(extensions []apiv1.ExtensionConfiguration) []corev1.Volume {
	return createExtensionVolumes(extensions, SanitizeExtensionNameForUpgradeTargetVolume)
}

func createExtensionVolumes(
	extensions []apiv1.ExtensionConfiguration,
	volumeName func(string) string,
) []corev1.Volume {
	extensionVolumes := make([]corev1.Volume, 0, len(extensions))
	for _, extension := range extensions {
		extensionVolumes = append(extensionVolumes,
			corev1.Volume{
				Name: volumeName(extension.Name),
				VolumeSource: corev1.VolumeSource{
					Image: &extension.ImageVolumeSource,
				},
			},
		)
	}
	return extensionVolumes
}

// CreateExtensionVolumeMounts creates the extensions' ImageVolumeMounts that are used
// by PostgreSQL Pods
func CreateExtensionVolumeMounts(extensions []apiv1.ExtensionConfiguration) []corev1.VolumeMount {
	return createExtensionVolumeMounts(extensions,
		SanitizeExtensionNameForVolume,
		postgres.ExtensionsBaseDirectory)
}

// CreateUpgradeTargetExtensionVolumeMounts creates the VolumeMounts for
// target-version extensions during a major upgrade Job. They are mounted under
// UpgradeTargetExtensionsBaseDirectory so the target-version server finds them
// at a path distinct from the source-version mounts.
func CreateUpgradeTargetExtensionVolumeMounts(extensions []apiv1.ExtensionConfiguration) []corev1.VolumeMount {
	return createExtensionVolumeMounts(extensions,
		SanitizeExtensionNameForUpgradeTargetVolume,
		postgres.UpgradeTargetExtensionsBaseDirectory)
}

func createExtensionVolumeMounts(
	extensions []apiv1.ExtensionConfiguration,
	volumeName func(string) string,
	baseDir string,
) []corev1.VolumeMount {
	extensionVolumeMounts := make([]corev1.VolumeMount, 0, len(extensions))
	for _, extension := range extensions {
		extensionVolumeMounts = append(extensionVolumeMounts,
			corev1.VolumeMount{
				Name:      volumeName(extension.Name),
				MountPath: filepath.Join(baseDir, extension.Name),
			},
		)
	}
	return extensionVolumeMounts
}
