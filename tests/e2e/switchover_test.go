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

package e2e

import (
	"strings"

	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	replicationasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/replication"
	storageasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Switchover", Serial, Label(tests.LabelSelfHealing), func() {
	const (
		sampleFileWithoutReplicationSlots = fixturesDir + "/switchover/cluster-switchover.yaml.template"
		sampleFileWithReplicationSlots    = fixturesDir + "/switchover/cluster-switchover-with-rep-slots.yaml.template"
		sampleFileWithAlterSystem         = fixturesDir + "/switchover/cluster-switchover-alter-system.yaml.template"
		level                             = tests.Medium
	)
	var namespace string
	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	Context("with HA Replication slots", func() {
		It("reacts to switchover requests", func() {
			// Create a cluster in a namespace we'll delete after the test
			const namespacePrefix = "switchover-e2e-with-slots"
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, sampleFileWithReplicationSlots)
			Expect(err).ToNot(HaveOccurred())

			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFileWithReplicationSlots)
			clusterasserts.AssertSwitchover(env, testTimeouts, namespace, clusterName)
			storageasserts.AssertPvcHasLabels(env, namespace, clusterName)
			replicationasserts.AssertClusterHAReplicationSlots(env, namespace, clusterName)
		})
	})
	Context("without HA Replication slots", func() {
		It("reacts to switchover requests", func() {
			// Create a cluster in a namespace we'll delete after the test
			const namespacePrefix = "switchover-e2e"
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, sampleFileWithoutReplicationSlots)
			Expect(err).ToNot(HaveOccurred())

			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFileWithoutReplicationSlots)
			clusterasserts.AssertSwitchover(env, testTimeouts, namespace, clusterName)
			storageasserts.AssertPvcHasLabels(env, namespace, clusterName)
		})
	})

	Context("when the primary has WAL files that were not archived", func() {
		// The former primary can only be demoted in place if all its WAL files
		// were archived when it stopped, otherwise the ones in the queue would
		// be lost: it must restart, and complete the demotion on startup.
		It("demotes it by restarting its container", func() {
			const namespacePrefix = "switchover-e2e-unarchived"
			var err error
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, sampleFileWithAlterSystem)
			Expect(err).ToNot(HaveOccurred())

			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFileWithAlterSystem)

			primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			primaryLocator := exec.PodLocator{Namespace: namespace, PodName: primary.Name}

			// One statement for each command: ALTER SYSTEM cannot run in a
			// transaction block
			query := func(dbname exec.DatabaseName, query string) {
				GinkgoHelper()
				_, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					primaryLocator, dbname, query)
				Expect(err).ToNot(HaveOccurred())
			}

			By("making the archiving of the WAL files fail", func() {
				query(postgres.PostgresDBName, "ALTER SYSTEM SET archive_command TO 'false'")
				query(postgres.PostgresDBName, "SELECT pg_catalog.pg_reload_conf()")
			})

			By("writing WAL files that cannot be archived", func() {
				query(postgres.AppDBName, "CREATE TABLE unarchived AS SELECT generate_series(1, 1000) AS i")
				for range 3 {
					query(postgres.AppDBName, "INSERT INTO unarchived SELECT generate_series(1, 1000)")
					query(postgres.PostgresDBName, "SELECT pg_catalog.pg_switch_wal()")
				}

				Eventually(func(g Gomega) {
					out, _, err := exec.CommandInInstancePod(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						primaryLocator, nil,
						"sh", "-c", "ls $PGDATA/pg_wal/archive_status/ | grep '\\.ready$' || true")
					g.Expect(err).ToNot(HaveOccurred())
					g.Expect(strings.TrimSpace(out)).ToNot(BeEmpty())
				}).Should(Succeed())
			})

			clusterasserts.AssertSwitchoverRestartingOldPrimary(env, testTimeouts, namespace, clusterName)
		})
	})
})
