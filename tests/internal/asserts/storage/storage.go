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

// Package storage provides Ginkgo/Gomega assertions over PVC state.
// Callers that also import tests/utils/storage should alias one of the
// two to avoid the package name collision.
package storage

import (
	"fmt"

	volumesnapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/environment"
	storageutils "github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"

	. "github.com/onsi/ginkgo/v2" //nolint
	. "github.com/onsi/gomega"    //nolint
)

// AssertPvcHasLabels verifies if the PVCs of a cluster in a given
// namespace contain the expected labels, and that their values reflect
// the current status of the related pods.
func AssertPvcHasLabels(
	env *environment.TestingEnvironment,
	namespace, clusterName string,
) {
	GinkgoHelper()
	By("checking PVC have the correct role labels", func() {
		Eventually(func(g Gomega) {
			pvcList, err := storageutils.GetPVCList(env.Ctx, env.Client, namespace)
			g.Expect(err).ToNot(HaveOccurred())

			for _, pvc := range pvcList.Items {
				podName := fmt.Sprintf("%v-%v", clusterName, pvc.Annotations[utils.ClusterSerialAnnotationName])
				pod := &corev1.Pod{}
				podNamespacedName := types.NamespacedName{
					Namespace: namespace,
					Name:      podName,
				}
				err = env.Client.Get(env.Ctx, podNamespacedName, pod)
				g.Expect(err).ToNot(HaveOccurred())

				ExpectedRole := "replica"
				if specs.IsPodPrimary(*pod) {
					ExpectedRole = "primary"
				}
				ExpectedPvcRole := "PG_DATA"
				if pvc.Name == podName+"-wal" {
					ExpectedPvcRole = "PG_WAL"
				}
				expectedLabels := map[string]string{
					utils.ClusterLabelName:             clusterName,
					utils.PvcRoleLabelName:             ExpectedPvcRole,
					utils.ClusterInstanceRoleLabelName: ExpectedRole,
				}
				g.Expect(storageutils.PvcHasLabels(pvc, expectedLabels)).To(BeTrue(),
					fmt.Sprintf("expectedLabels: %v and found actualLabels on pvc: %v",
						expectedLabels, pod.GetLabels()))
			}
		}, 300, 5).Should(Succeed())
	})
}

// AssertBackupSnapshots verifies that the VolumeSnapshots found for the given
// backup match the elements of its status, and returns them.
func AssertBackupSnapshots(
	env *environment.TestingEnvironment,
	namespace, clusterName string,
	backup *apiv1.Backup,
) volumesnapshotv1.VolumeSnapshotList {
	GinkgoHelper()
	snapshotList, err := storageutils.GetBackupSnapshots(env.Ctx, env.Client, namespace, clusterName, backup.Name)
	Expect(err).ToNot(HaveOccurred())
	Expect(snapshotList.Items).To(HaveLen(len(backup.Status.BackupSnapshotStatus.Elements)))
	return snapshotList
}

// AssertSnapshotTemplateVariables verifies the VolumeSnapshots of the given
// backup and registers their names as template variables, so that the recovery
// manifests can reference them.
func AssertSnapshotTemplateVariables(
	env *environment.TestingEnvironment,
	namespace, clusterName string,
	backup *apiv1.Backup,
	vars storageutils.SnapshotTemplateVariables,
) {
	GinkgoHelper()
	snapshotList := AssertBackupSnapshots(env, namespace, clusterName, backup)
	Expect(storageutils.SetSnapshotTemplateVariables(&snapshotList, backup, vars)).To(Succeed())
}

// AssertVolumeSnapshotsAreLabeled verifies that every volume snapshot produced
// by the given backup is named after the cluster and carries the cluster and
// backup labels.
func AssertVolumeSnapshotsAreLabeled(
	env *environment.TestingEnvironment,
	namespace, clusterName string,
	backup *apiv1.Backup,
) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		for _, snapshot := range backup.Status.BackupSnapshotStatus.Elements {
			volumeSnapshot, err := backups.GetVolumeSnapshot(env.Ctx, env.Client, namespace, snapshot.Name)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(volumeSnapshot.Name).Should(ContainSubstring(clusterName))
			g.Expect(volumeSnapshot.Labels[utils.BackupNameLabelName]).To(BeEquivalentTo(backup.Name))
			g.Expect(volumeSnapshot.Labels[utils.ClusterLabelName]).To(BeEquivalentTo(clusterName))
		}
	}).Should(Succeed())
}
