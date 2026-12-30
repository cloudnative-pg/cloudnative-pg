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

	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("WAL archive mode", func() {
	withPlugin := func(c *Cluster) {
		c.Spec.Plugins = []PluginConfiguration{{
			Name: "archiver.plugin", Enabled: ptr.To(true), IsWALArchiver: ptr.To(true),
		}}
	}
	withNonArchiverPlugin := func(c *Cluster) {
		c.Spec.Plugins = []PluginConfiguration{{Name: "other.plugin", Enabled: ptr.To(true)}}
	}
	withDisabledPlugin := func(c *Cluster) {
		c.Spec.Plugins = []PluginConfiguration{{
			Name: "archiver.plugin", Enabled: ptr.To(false), IsWALArchiver: ptr.To(true),
		}}
	}
	withAnnotation := func(c *Cluster) {
		c.Annotations = map[string]string{utils.SkipWalArchiving: string(utils.AnnotationStatusEnabled)}
	}
	withMode := func(mode WALArchiveMode) func(*Cluster) {
		return func(c *Cluster) { c.Spec.PostgresConfiguration.WALArchive = mode }
	}

	DescribeTable("resolves the PostgreSQL archive_mode",
		func(expected string, options ...func(*Cluster)) {
			cluster := &Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}
			for _, option := range options {
				option(cluster)
			}
			Expect(cluster.GetPostgresArchiveMode()).To(Equal(expected))
		},
		Entry("off with auto and no archiver", "off", withMode(WALArchiveModeAuto)),
		Entry("off with unset mode and no archiver", "off"),
		Entry("off with auto and a disabled WAL archiver plugin", "off", withDisabledPlugin),
		Entry("off with auto and a plugin that is not the WAL archiver",
			"off", withMode(WALArchiveModeAuto), withNonArchiverPlugin),
		Entry("always with auto and a WAL archiver plugin", "always", withMode(WALArchiveModeAuto), withPlugin),
		Entry("always with unset mode and a WAL archiver plugin", "always", withPlugin),
		Entry("off with auto and the deprecated annotation", "off", withPlugin, withAnnotation),
		Entry("on with primary", "on", withMode(WALArchiveModePrimary)),
		Entry("on with primary and no archiver", "on", withMode(WALArchiveModePrimary), withPlugin),
		Entry("on with primary, ignoring the annotation", "on", withMode(WALArchiveModePrimary), withAnnotation),
		Entry("off with off", "off", withMode(WALArchiveModeOff), withPlugin),
	)

	It("defaults walArchive to auto without overriding explicit values", func() {
		cluster := &Cluster{}
		cluster.Default()
		Expect(cluster.Spec.PostgresConfiguration.WALArchive).To(Equal(WALArchiveModeAuto))

		cluster = &Cluster{}
		cluster.Spec.PostgresConfiguration.WALArchive = WALArchiveModePrimary
		cluster.Default()
		Expect(cluster.Spec.PostgresConfiguration.WALArchive).To(Equal(WALArchiveModePrimary))
	})

	// The instance managers of previous releases default the Cluster with
	// their own rules and refuse to reconcile it when the result differs from
	// what is stored, so the stored value must not depend on walArchive.
	DescribeTable("stores in the defaulted parameters the archive_mode that previous releases compute",
		func(expected string, mutators ...func(*Cluster)) {
			cluster := &Cluster{}
			for _, mutate := range mutators {
				mutate(cluster)
			}
			cluster.Default()
			Expect(cluster.Spec.PostgresConfiguration.Parameters).To(HaveKeyWithValue("archive_mode", expected))
		},
		Entry("with a plugin", "on", withPlugin),
		Entry("with a plugin and walArchive off", "on", withPlugin, withMode(WALArchiveModeOff)),
		Entry("with no archiver", "on"),
		Entry("with the skip annotation", "off", withPlugin, withAnnotation),
		Entry("in a replica cluster", "always", withPlugin, func(c *Cluster) {
			c.Spec.ReplicaCluster = &ReplicaClusterConfiguration{Enabled: ptr.To(true)}
		}),
	)
})
