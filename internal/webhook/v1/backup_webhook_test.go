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

package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Backup webhook validate", func() {
	var v *BackupCustomValidator
	BeforeEach(func() {
		v = &BackupCustomValidator{}
	})

	It("doesn't complain if VolumeSnapshot CRD is present", func() {
		backup := &apiv1.Backup{
			Spec: apiv1.BackupSpec{
				Method: apiv1.BackupMethodVolumeSnapshot,
			},
		}
		utils.SetVolumeSnapshot(true)
		result := v.validate(backup)
		Expect(result).To(BeEmpty())
	})

	It("complains if VolumeSnapshot CRD is not present", func() {
		backup := &apiv1.Backup{
			Spec: apiv1.BackupSpec{
				Method: apiv1.BackupMethodVolumeSnapshot,
			},
		}
		utils.SetVolumeSnapshot(false)
		result := v.validate(backup)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.method"))
	})

	It("complains if online is set on a barman backup", func() {
		backup := &apiv1.Backup{
			Spec: apiv1.BackupSpec{
				Method: apiv1.BackupMethodBarmanObjectStore,
				Online: ptr.To(true),
			},
		}
		result := v.validate(backup)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.online"))
	})

	It("complains if onlineConfiguration is set on a barman backup", func() {
		backup := &apiv1.Backup{
			Spec: apiv1.BackupSpec{
				Method:              apiv1.BackupMethodBarmanObjectStore,
				OnlineConfiguration: &apiv1.OnlineConfiguration{},
			},
		}
		result := v.validate(backup)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("spec.onlineConfiguration"))
	})

	It("returns error if BackupVolumeSnapshotDeadlineAnnotationName is not an integer", func() {
		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.BackupVolumeSnapshotDeadlineAnnotationName: "not-an-integer",
				},
			},
		}
		result := v.validate(backup)
		Expect(result).To(HaveLen(1))
		Expect(result[0].Field).To(Equal("metadata.annotations." + utils.BackupVolumeSnapshotDeadlineAnnotationName))
		Expect(result[0].Error()).To(ContainSubstring("must be an integer"))
	})

	It("does not return error if BackupVolumeSnapshotDeadlineAnnotationName is an integer", func() {
		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					utils.BackupVolumeSnapshotDeadlineAnnotationName: "123",
				},
			},
		}
		result := v.validate(backup)
		Expect(result).To(BeEmpty())
	})

	It("does not return error if BackupVolumeSnapshotDeadlineAnnotationName is not set", func() {
		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{},
			},
		}
		result := v.validate(backup)
		Expect(result).To(BeEmpty())
	})
})

var _ = Describe("native Barman Cloud support removal on backups", func() {
	v := &BackupCustomValidator{}

	newBackup := func(method apiv1.BackupMethod) *apiv1.Backup {
		backup := &apiv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "backup-example", Namespace: "default"},
			Spec: apiv1.BackupSpec{
				Cluster: apiv1.LocalObjectReference{Name: "cluster-example"},
				Method:  method,
			},
		}
		if method == apiv1.BackupMethodPlugin {
			backup.Spec.PluginConfiguration = &apiv1.BackupPluginConfiguration{
				Name: "barman-cloud.cloudnative-pg.io",
			}
		}
		return backup
	}

	BeforeEach(func() {
		utils.SetVolumeSnapshot(true)
	})

	DescribeTable("on creation",
		func(ctx SpecContext, method apiv1.BackupMethod, rejected bool) {
			_, err := v.ValidateCreate(ctx, newBackup(method))
			if rejected {
				Expect(forbiddenFields(err)).To(ConsistOf("spec.method"))
			} else {
				Expect(err).ToNot(HaveOccurred())
			}
		},
		Entry("rejects the barmanObjectStore method", apiv1.BackupMethodBarmanObjectStore, true),
		Entry("admits the volumeSnapshot method", apiv1.BackupMethodVolumeSnapshot, false),
		Entry("admits the plugin method", apiv1.BackupMethodPlugin, false),
	)

	It("admits an update of a backup taken with it", func(ctx SpecContext) {
		backup := newBackup(apiv1.BackupMethodBarmanObjectStore)
		_, err := v.ValidateUpdate(ctx, backup, backup)
		Expect(err).ToNot(HaveOccurred())
	})

	It("flags as invalid a stored backup that was waiting to run", func(ctx SpecContext) {
		backup := newBackup(apiv1.BackupMethodBarmanObjectStore)
		cli := fake.NewClientBuilder().
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithObjects(backup).
			WithStatusSubresource(&apiv1.Backup{}).
			Build()

		_, err := NewBackupAdmissionGuard().EnsureResourceIsAdmitted(
			ctx,
			guard.AdmissionParams[*apiv1.Backup]{Object: backup, Client: cli, ApplyChanges: true},
		)
		Expect(err).To(MatchError(reconcile.TerminalError(nil)))

		var stored apiv1.Backup
		Expect(cli.Get(ctx, client.ObjectKeyFromObject(backup), &stored)).To(Succeed())
		Expect(stored.Status.Phase).To(BeEquivalentTo(apiv1.BackupPhaseDefinitionInvalid))
	})
})
