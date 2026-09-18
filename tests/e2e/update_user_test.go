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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	pgasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/postgres"
	secretsasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/secrets"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/secrets"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/services"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Update user and superuser password", Label(tests.LabelServiceConnectivity), func() {
	const (
		namespacePrefix = "cluster-update-user-password"
		sampleFile      = fixturesDir + "/secrets/cluster-secrets.yaml"
		level           = tests.Low
	)
	var namespace string

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	It("can update the user application password", func() {
		var err error
		// Create a cluster in a namespace we'll delete after the test
		namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())
		clusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
		Expect(err).ToNot(HaveOccurred())
		clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)

		rwService := services.GetReadWriteServiceName(clusterName)

		appSecretName := clusterName + apiv1.ApplicationUserSecretSuffix
		superUserSecretName := clusterName + apiv1.SuperUserSecretSuffix

		primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())

		By("update user application password", func() {
			const newPassword = "eeh2Zahohx"

			secretsasserts.AssertUpdateSecret(env, namespace, clusterName, appSecretName, "password", newPassword, 30)
			pgasserts.AssertConnectionWithin(env, namespace, rwService, postgres.AppDBName, postgres.AppUser, newPassword,
				SecretMountSyncTimeout)
		})

		By("fail updating user application password with wrong user in secret", func() {
			const newUser = "postgres"
			const newPassword = "newpassword"

			secretsasserts.AssertUpdateSecret(env, namespace, clusterName, appSecretName, "password", newPassword, 30)
			secretsasserts.AssertUpdateSecret(env, namespace, clusterName, appSecretName, "username", newUser, 30)

			timeout := time.Second * 10
			dsn := services.CreateDSN(rwService, newUser, postgres.AppDBName, newPassword, services.Require, 5432)

			_, _, err := exec.Command(env.Ctx, env.Interface, env.RestClientConfig, *primaryPod,
				specs.PostgresContainerName, &timeout,
				"psql", dsn, "-tAc", "SELECT 1")
			Expect(err).To(HaveOccurred())

			// Revert the username change
			secretsasserts.AssertUpdateSecret(env, namespace, clusterName, appSecretName, "username", postgres.AppUser, 30)
		})

		By("update superuser password", func() {
			// Setting EnableSuperuserAccess to true
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).NotTo(HaveOccurred())
				cluster.Spec.EnableSuperuserAccess = ptr.To(true)
				g.Expect(env.Client.Update(env.Ctx, cluster)).To(Succeed())
			}, 60, 5).Should(Succeed())

			// We should now have a secret
			var secret corev1.Secret
			namespacedName := types.NamespacedName{
				Namespace: namespace,
				Name:      superUserSecretName,
			}
			Eventually(func(g Gomega) {
				err = env.Client.Get(env.Ctx, namespacedName, &secret)
				g.Expect(err).ToNot(HaveOccurred())
			}, 60).Should(Succeed())

			const newPassword = "fi6uCae7"
			secretsasserts.AssertUpdateSecret(env, namespace, clusterName, superUserSecretName, "password", newPassword, 30)
			pgasserts.AssertConnectionWithin(env, namespace, rwService, postgres.PostgresDBName, postgres.PostgresUser,
				newPassword, SecretMountSyncTimeout)
		})
	})
})

var _ = Describe("Enable superuser password", Label(tests.LabelServiceConnectivity), func() {
	const (
		namespacePrefix = "cluster-superuser-enable"
		sampleFile      = fixturesDir + "/secrets/cluster-secrets.yaml"
		level           = tests.Low
	)
	var namespace string

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	It("enable and disable superuser access", func() {
		var err error
		// Create a cluster in a namespace we'll delete after the test
		namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())
		clusterName, err := yaml.GetResourceNameFromYAML(env.Scheme, sampleFile)
		Expect(err).ToNot(HaveOccurred())
		clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, sampleFile)

		rwService := services.GetReadWriteServiceName(clusterName)

		secretName := clusterName + apiv1.SuperUserSecretSuffix
		var secret corev1.Secret
		namespacedName := types.NamespacedName{
			Namespace: namespace,
			Name:      secretName,
		}

		primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())

		By("ensure superuser access is disabled by default", func() {
			Eventually(func(g Gomega) {
				err = env.Client.Get(env.Ctx, namespacedName, &secret)
				g.Expect(err).To(HaveOccurred())
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}, 200).Should(Succeed())

			query := "SELECT rolpassword IS NULL FROM pg_catalog.pg_authid WHERE rolname='postgres'"
			// We should have the `postgres` user with a null password
			Eventually(func() string {
				stdout, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{
						Namespace: primaryPod.Namespace,
						PodName:   primaryPod.Name,
					},
					postgres.PostgresDBName,
					query)
				if err != nil {
					return ""
				}
				return stdout
			}, 60).Should(Equal("t\n"))
		})

		By("enable superuser access", func() {
			// Setting EnableSuperuserAccess to true
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).NotTo(HaveOccurred())
				cluster.Spec.EnableSuperuserAccess = ptr.To(true)
				g.Expect(env.Client.Update(env.Ctx, cluster)).To(Succeed())
			}, 60, 5).Should(Succeed())

			// We should now have a secret
			Eventually(func(g Gomega) {
				err = env.Client.Get(env.Ctx, namespacedName, &secret)
				g.Expect(err).ToNot(HaveOccurred())
			}, 90).Should(Succeed())

			superUser, superUserPass, err := secrets.GetCredentials(
				env.Ctx, env.Client,
				clusterName, namespace, apiv1.SuperUserSecretSuffix,
			)
			Expect(err).ToNot(HaveOccurred())
			pgasserts.AssertConnectionWithin(env, namespace, rwService, postgres.PostgresDBName, superUser, superUserPass,
				SecretMountSyncTimeout)
		})

		By("disable superuser access", func() {
			// Setting EnableSuperuserAccess to false
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				g.Expect(err).NotTo(HaveOccurred())
				cluster.Spec.EnableSuperuserAccess = ptr.To(false)
				g.Expect(env.Client.Update(env.Ctx, cluster)).To(Succeed())
			}, 60, 5).Should(Succeed())

			// We expect the secret to eventually be deleted
			Eventually(func(g Gomega) {
				err = env.Client.Get(env.Ctx, namespacedName, &secret)
				g.Expect(err).To(HaveOccurred())
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}, 60).Should(Succeed())
		})
	})

	It("restores the superuser password after a disable/re-enable cycle with a user-supplied secret", func() {
		const (
			cycleSampleFile  = fixturesDir + "/secrets/cluster-user-supplied-superuser-cycle.yaml.template"
			cycleClusterName = "cluster-superuser-cycle"
			superuserName    = "postgres"
			superuserPass    = "super"
		)

		var err error
		namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
		Expect(err).ToNot(HaveOccurred())
		clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, cycleClusterName, cycleSampleFile)

		rwService := services.GetReadWriteServiceName(cycleClusterName)

		primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, cycleClusterName)
		Expect(err).ToNot(HaveOccurred())

		passwdNullQuery := "SELECT passwd IS NULL FROM pg_catalog.pg_shadow WHERE usename='postgres'"

		By("connecting as superuser with the user-supplied password", func() {
			pgasserts.AssertConnection(env, namespace, rwService, postgres.PostgresDBName, superuserName, superuserPass)
		})

		By("disabling superuser access and waiting for pg_shadow.passwd to become NULL", func() {
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, cycleClusterName)
				g.Expect(err).NotTo(HaveOccurred())
				cluster.Spec.EnableSuperuserAccess = ptr.To(false)
				g.Expect(env.Client.Update(env.Ctx, cluster)).To(Succeed())
			}, 60, 5).Should(Succeed())

			Eventually(func() string {
				stdout, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{
						Namespace: primaryPod.Namespace,
						PodName:   primaryPod.Name,
					},
					postgres.PostgresDBName,
					passwdNullQuery)
				if err != nil {
					return ""
				}
				return stdout
			}, 60).Should(Equal("t\n"))
		})

		By("failing to connect as superuser while access is disabled", func() {
			timeout := time.Second * 10
			dsn := services.CreateDSN(rwService, superuserName, postgres.PostgresDBName, superuserPass, services.Require, 5432)
			Eventually(func(g Gomega) {
				_, _, execErr := exec.Command(env.Ctx, env.Interface, env.RestClientConfig, *primaryPod,
					specs.PostgresContainerName, &timeout,
					"psql", dsn, "-tAc", "SELECT 1")
				g.Expect(execErr).To(HaveOccurred())
			}, 30).Should(Succeed())
		})

		By("re-enabling superuser access and waiting for pg_shadow.passwd to be restored", func() {
			Eventually(func(g Gomega) {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, cycleClusterName)
				g.Expect(err).NotTo(HaveOccurred())
				cluster.Spec.EnableSuperuserAccess = ptr.To(true)
				g.Expect(env.Client.Update(env.Ctx, cluster)).To(Succeed())
			}, 60, 5).Should(Succeed())

			Eventually(func() string {
				stdout, _, err := exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{
						Namespace: primaryPod.Namespace,
						PodName:   primaryPod.Name,
					},
					postgres.PostgresDBName,
					passwdNullQuery)
				if err != nil {
					return ""
				}
				return stdout
			}, 60).Should(Equal("f\n"))
		})

		By("connecting as superuser again with the user-supplied password", func() {
			pgasserts.AssertConnection(env, namespace, rwService, postgres.PostgresDBName, superuserName, superuserPass)
		})
	})
})
