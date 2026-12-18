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
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/hibernation"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
	"github.com/cloudnative-pg/cloudnative-pg/tests"
	clusterasserts "github.com/cloudnative-pg/cloudnative-pg/tests/internal/asserts/cluster"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/backups"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/clusterutils"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/exec"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/fencing"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/objects"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/storage"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/timeouts"
	"github.com/cloudnative-pg/cloudnative-pg/tests/utils/yaml"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Tablespaces tests", Label(tests.LabelTablespaces,
	tests.LabelSmoke,
	tests.LabelStorage,
	tests.LabelBasic), func() {
	const (
		level           = tests.Medium
		namespacePrefix = "tablespaces"
	)
	var (
		clusterName string
		cluster     *apiv1.Cluster
	)

	BeforeEach(func() {
		if testLevelEnv.Depth < int(level) {
			Skip("Test depth is lower than the amount requested for this test")
		}
	})

	clusterSetup := func(namespace, clusterManifest string) {
		var err error

		clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
		Expect(err).ToNot(HaveOccurred())

		By("creating a cluster and having it be ready", func() {
			clusterasserts.AssertCreateCluster(env, testTimeouts, namespace, clusterName, clusterManifest)
		})
		cluster, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
	}

	// Verify that the tablespace exists on the primary pod of a cluster
	hasTablespaceAndOwner := func(cluster *apiv1.Cluster, tablespace, owner string) (bool, error) {
		namespace := cluster.Namespace
		clusterName := cluster.Name
		primaryPod, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
		if err != nil {
			return false, err
		}
		result, stdErr, err := exec.QueryInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{
				Namespace: namespace,
				PodName:   primaryPod.Name,
			}, postgres.AppDBName,
			fmt.Sprintf("SELECT 1 FROM pg_catalog.pg_tablespace WHERE spcname = '%s' "+
				"AND pg_catalog.pg_get_userbyid(spcowner) = '%s'",
				tablespace,
				owner),
		)
		if err != nil {
			return false, err
		}
		if stdErr != "" {
			return false, fmt.Errorf("error while checking tablespaces: %s", stdErr)
		}
		return result == "1\n", nil
	}

	Context("on a new cluster with tablespaces", Ordered, func() {
		var namespace string
		var err error
		const clusterManifest = fixturesDir +
			"/tablespaces/cluster-with-tablespaces.yaml.template"
		BeforeAll(func() {
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())

			clusterSetup(namespace, clusterManifest)
		})

		It("can verify tablespaces and PVC were created", func() {
			AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.Short])
			AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.Short])
			AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.Short])
			AssertRoleReconciled(namespace, clusterName, "dante", testTimeouts[timeouts.Short])
			AssertRoleReconciled(namespace, clusterName, "alpha", testTimeouts[timeouts.Short])
			Expect(hasTablespaceAndOwner(cluster, "atablespace", "app")).To(BeTrue())
			Expect(hasTablespaceAndOwner(cluster, "anothertablespace", "dante")).To(BeTrue())
		})

		It("can update the cluster by change the owner of tablespace", func() {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			updateTablespaceOwner(cluster, "anothertablespace", "alpha")

			cluster, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
			Eventually(func() (bool, error) {
				return hasTablespaceAndOwner(cluster, "anothertablespace", "alpha")
			}).WithTimeout(30 * time.Second).Should(BeTrue())
		})

		It("can update the cluster to set a tablespace as temporary", func() {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())

			By("setting the first tablespace as temporary", func() {
				Expect(cluster.Spec.Tablespaces[0].Temporary).To(BeFalse())
				updatedCluster := cluster.DeepCopy()
				updatedCluster.Spec.Tablespaces[0].Temporary = true
				err = objects.Patch(env.Ctx, env.Client, updatedCluster, client.MergeFrom(cluster))
				Expect(err).ToNot(HaveOccurred())

				cluster = updatedCluster
			})

			By("checking the temp_tablespaces setting reflects the specification", func() {
				AssertTempTablespaceContent(cluster, 60, cluster.Spec.Tablespaces[0].Name)
			})

			By("creating a temporary table and verifying that it is stored in the temporary tablespace", func() {
				AssertTempTablespaceBehavior(cluster, cluster.Spec.Tablespaces[0].Name)
			})
		})
	})

	Context("on a plain cluster with primaryUpdateMethod=restart", Ordered, func() {
		var namespace string
		var initialPrimary *corev1.Pod
		clusterManifest := fixturesDir + "/tablespaces/cluster-without-tablespaces.yaml.template"
		BeforeAll(func() {
			var err error
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterSetup(namespace, clusterManifest)
			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
			Expect(err).ToNot(HaveOccurred())
			initialPrimary, err = clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
		})

		It("can update cluster by adding tablespaces", func() {
			By("adding tablespaces to the spec and patching", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeFalse())

				addTablespaces(cluster, []apiv1.TablespaceConfiguration{
					{
						Name: "atablespace",
						Storage: apiv1.StorageConfiguration{
							Size: "1Gi",
						},
					},
					{
						Name: "anothertablespace",
						Storage: apiv1.StorageConfiguration{
							Size: "1Gi",
						},
					},
				})

				cluster, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeTrue())
			})
			By("verify tablespaces and PVC were created", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeTrue())

				AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.PodRollout])
				AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.PodRollout])
			})
			By("waiting for the cluster to be ready again", func() {
				clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
			})

			By("checking the primary didn't switch", func() {
				clusterasserts.AssertPrimaryUpdateMethod(
					env, namespace, clusterName, initialPrimary, apiv1.PrimaryUpdateMethodRestart,
				)
			})
		})

		It("can hibernate via annotation a cluster with tablespaces", func() {
			assertCanHibernateClusterWithTablespaces(namespace, clusterName, hibernateDeclaratively, 6)
		})

		It("can fence a cluster with tablespaces using the plugin", func() {
			By("verifying expected PVCs for tablespaces before hibernate", func() {
				eventuallyHasExpectedNumberOfPVCs(6, namespace)
			})

			By("fencing the cluster", func() {
				err := fencing.On(env.Ctx, env.Client, "*", namespace, clusterName, fencing.UsingPlugin)
				Expect(err).ToNot(HaveOccurred())
			})

			By("check all instances become not ready", func() {
				Eventually(func() (bool, error) {
					podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
					if err != nil {
						return false, err
					}
					var hasReadyPod bool
					for _, pod := range podList.Items {
						for _, podInfo := range pod.Status.ContainerStatuses {
							if podInfo.Name == specs.PostgresContainerName {
								if podInfo.Ready {
									hasReadyPod = true
								}
							}
						}
					}
					return hasReadyPod, nil
				}, 120, 5).Should(BeFalse())
			})

			By("un-fencing the cluster", func() {
				err := fencing.Off(env.Ctx, env.Client, "*", namespace, clusterName, fencing.UsingPlugin)
				Expect(err).ToNot(HaveOccurred())
			})

			By("all instances become ready", func() {
				Eventually(func() (bool, error) {
					podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
					if err != nil {
						return false, err
					}
					var hasReadyPod bool
					for _, pod := range podList.Items {
						for _, podInfo := range pod.Status.ContainerStatuses {
							if podInfo.Name == specs.PostgresContainerName {
								if podInfo.Ready {
									hasReadyPod = true
								}
							}
						}
					}
					return hasReadyPod, nil
				}, 120, 5).Should(BeTrue())
			})

			By("verify tablespaces and PVC are there", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeTrue())

				AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.PodRollout])
				AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
			})

			By("verifying all PVCs for tablespaces are recreated", func() {
				eventuallyHasExpectedNumberOfPVCs(6, namespace)
			})
		})
	})

	Context("on a plain cluster with primaryUpdateMethod=switchover", Ordered, func() {
		var namespace string
		var initialPrimary *corev1.Pod
		clusterManifest := fixturesDir + "/tablespaces/cluster-without-tablespaces.yaml.template"
		BeforeAll(func() {
			var err error
			// Create a cluster in a namespace we'll delete after the test
			namespace, err = env.CreateUniqueTestNamespace(env.Ctx, env.Client, namespacePrefix)
			Expect(err).ToNot(HaveOccurred())
			clusterSetup(namespace, clusterManifest)
			clusterName, err = yaml.GetResourceNameFromYAML(env.Scheme, clusterManifest)
			Expect(err).ToNot(HaveOccurred())
			initialPrimary, err = clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			Expect(err).ToNot(HaveOccurred())
		})

		It("can update cluster adding tablespaces", func() {
			By("patch cluster with primaryUpdateMethod=switchover", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeFalse())

				updated := cluster.DeepCopy()
				updated.Spec.PrimaryUpdateMethod = apiv1.PrimaryUpdateMethodSwitchover
				err = objects.Patch(env.Ctx, env.Client, updated, client.MergeFrom(cluster))
				Expect(err).ToNot(HaveOccurred())
			})
			By("waiting for the cluster to be ready", func() {
				clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
			})
			By("adding tablespaces to the spec and patching", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeFalse())

				updated := cluster.DeepCopy()
				updated.Spec.Tablespaces = []apiv1.TablespaceConfiguration{
					{
						Name: "atablespace",
						Storage: apiv1.StorageConfiguration{
							Size: "1Gi",
						},
					},
					{
						Name: "anothertablespace",
						Storage: apiv1.StorageConfiguration{
							Size: "1Gi",
						},
					},
				}
				err = objects.Patch(env.Ctx, env.Client, updated, client.MergeFrom(cluster))
				Expect(err).ToNot(HaveOccurred())

				cluster, err = clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeTrue())
			})

			By("verifying tablespaces and PVC were created", func() {
				cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
				Expect(err).ToNot(HaveOccurred())
				Expect(cluster.ContainsTablespaces()).To(BeTrue())

				AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.PodRollout])
				AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.PodRollout])
				AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.PodRollout])
			})
			By("waiting for the cluster to be ready again", func() {
				clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
			})

			By("checking the primary did switch", func() {
				clusterasserts.AssertPrimaryUpdateMethod(
					env,
					namespace,
					clusterName,
					initialPrimary,
					apiv1.PrimaryUpdateMethodSwitchover,
				)
			})
		})
	})
})

func addTablespaces(cluster *apiv1.Cluster, tbsSlice []apiv1.TablespaceConfiguration) {
	updated := cluster.DeepCopy()
	updated.Spec.Tablespaces = append(updated.Spec.Tablespaces, tbsSlice...)

	err := objects.Patch(env.Ctx, env.Client, updated, client.MergeFrom(cluster))
	Expect(err).ToNot(HaveOccurred())
}

func updateTablespaceOwner(cluster *apiv1.Cluster, tablespaceName, newOwner string) {
	updated := cluster.DeepCopy()
	for idx, value := range updated.Spec.Tablespaces {
		if value.Name == tablespaceName {
			updated.Spec.Tablespaces[idx].Owner.Name = newOwner
		}
	}
	err := objects.Patch(env.Ctx, env.Client, updated, client.MergeFrom(cluster))
	Expect(err).ToNot(HaveOccurred())
}

func AssertRoleReconciled(
	namespace, clusterName,
	roleName string,
	timeout int,
) {
	By(fmt.Sprintf("checking if role %v is in reconciled status", roleName), func() {
		Eventually(func(g Gomega) bool {
			cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ToNot(HaveOccurred())
			for state, names := range cluster.Status.ManagedRolesStatus.ByStatus {
				if state == apiv1.RoleStatusReconciled {
					return len(names) > 0 && slices.Contains(names, roleName)
				}
			}
			return false
		}, timeout).Should(BeTrue())
	})
}

func AssertClusterHasMountPointsAndVolumesForTablespaces(
	cluster *apiv1.Cluster,
	numTablespaces int,
	timeout int,
) {
	namespace := cluster.Namespace
	clusterName := cluster.Name
	podMountPaths := func(pod corev1.Pod) (bool, []string) {
		var hasPostgresContainer bool
		var mountPaths []string
		for _, ctr := range pod.Spec.Containers {
			if ctr.Name == "postgres" {
				hasPostgresContainer = true
				for _, mt := range ctr.VolumeMounts {
					mountPaths = append(mountPaths, mt.MountPath)
				}
			}
		}
		return hasPostgresContainer, mountPaths
	}

	By("checking the mount points and volumes in the pods", func() {
		Eventually(func(g Gomega) {
			g.Expect(cluster.ContainsTablespaces()).To(BeTrue())
			g.Expect(cluster.Spec.Tablespaces).To(HaveLen(numTablespaces))
			podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ToNot(HaveOccurred())
			for _, pod := range podList.Items {
				g.Expect(pod.Spec.Containers).ToNot(BeEmpty())
				hasPostgresContainer, mountPaths := podMountPaths(pod)
				g.Expect(hasPostgresContainer).To(BeTrue())
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					g.Expect(mountPaths).To(ContainElements(
						path.Join("/var/lib/postgresql/tablespaces/", tbsConfig.Name),
					))
				}

				volumeNames := make([]string, 0, len(pod.Spec.Volumes))
				var claimNames []string
				for _, vol := range pod.Spec.Volumes {
					volumeNames = append(volumeNames, vol.Name)
					if vol.PersistentVolumeClaim != nil {
						claimNames = append(claimNames, vol.PersistentVolumeClaim.ClaimName)
					}
				}
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					g.Expect(volumeNames).To(ContainElement(
						specs.VolumeMountNameForTablespace(tbsConfig.Name),
					))
					g.Expect(claimNames).To(ContainElement(
						pod.Name + "-tbs-" + tbsConfig.Name,
					))
				}
			}
		}, timeout).Should(Succeed())
	})
}

func getPostgresContainer(pod corev1.Pod) *corev1.Container {
	for _, cr := range pod.Spec.Containers {
		if cr.Name == specs.PostgresContainerName {
			return &cr
		}
	}
	return nil
}

// if there's a security context with a specific UID to use for the DB, use it,
// otherwise use the default postgres UID
func getDatabasUserUID(cluster *apiv1.Cluster, dbContainer *corev1.Container) int64 {
	if dbContainer.SecurityContext.RunAsUser != nil {
		return *dbContainer.SecurityContext.RunAsUser
	}
	return cluster.GetPostgresUID()
}

func AssertClusterHasPvcsAndDataDirsForTablespaces(cluster *apiv1.Cluster, timeout int) {
	namespace := cluster.Namespace
	clusterName := cluster.Name
	By("checking all the required PVCs were created", func() {
		Eventually(func(g Gomega) {
			pvcList, err := storage.GetPVCList(env.Ctx, env.Client, namespace)
			g.Expect(err).ShouldNot(HaveOccurred())
			var tablespacePvcNames []string
			for _, pvc := range pvcList.Items {
				roleLabel := pvc.Labels[utils.PvcRoleLabelName]
				if roleLabel != string(utils.PVCRolePgTablespace) {
					continue
				}
				tablespacePvcNames = append(tablespacePvcNames, pvc.Name)
				tbsName := pvc.Labels[utils.TablespaceNameLabelName]
				g.Expect(tbsName).ToNot(BeEmpty())
				labelTbsInCluster := cluster.GetTablespaceConfiguration(tbsName)
				g.Expect(labelTbsInCluster).ToNot(BeNil())
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					if tbsName == tbsConfig.Name {
						g.Expect(pvc.Spec.Resources.Requests.Storage()).
							To(BeEquivalentTo(tbsConfig.Storage.GetSizeOrNil()))
					}
				}
			}
			podList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ToNot(HaveOccurred())
			for _, pod := range podList.Items {
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					g.Expect(tablespacePvcNames).To(ContainElement(pod.Name + "-tbs-" + tbsConfig.Name))
				}
			}
		}, timeout).Should(Succeed())
	})
	By("checking the data directory for the tablespaces is owned by postgres", func() {
		Eventually(func(g Gomega) {
			// the object store may be in the same namespace as the cluster pod
			pvcList, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ShouldNot(HaveOccurred())
			for _, pod := range pvcList.Items {
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					dataDir := fmt.Sprintf("/var/lib/postgresql/tablespaces/%s/data", tbsConfig.Name)
					owner, stdErr, err := exec.CommandInInstancePod(
						env.Ctx, env.Client, env.Interface, env.RestClientConfig,
						exec.PodLocator{
							Namespace: namespace,
							PodName:   pod.Name,
						}, nil,
						"stat", "-c", `'%u'`, dataDir,
					)

					targetContainer := getPostgresContainer(pod)
					g.Expect(targetContainer).NotTo(BeNil())
					dbUser := getDatabasUserUID(cluster, targetContainer)

					g.Expect(stdErr).To(BeEmpty())
					g.Expect(err).ShouldNot(HaveOccurred())
					g.Expect(owner).To(ContainSubstring(strconv.FormatInt(dbUser, 10)))
				}
			}
		}, timeout).Should(Succeed())
	})
}

func AssertDatabaseContainsTablespaces(cluster *apiv1.Cluster, timeout int) {
	namespace := cluster.Namespace
	clusterName := cluster.Name
	// The instance manager creates a tablespace only after its PVCs are
	// healthy in every instance, so it can lag behind the cluster being ready.
	// Callers often pass a short timeout, so this wait uses its own.
	By("waiting for the tablespaces to be reconciled", func() {
		Eventually(func(g Gomega) {
			current, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(current.Status.TablespacesStatus).To(HaveLen(len(cluster.Spec.Tablespaces)))
			for _, tbs := range current.Status.TablespacesStatus {
				g.Expect(tbs.State).To(Equal(apiv1.TablespaceStatusReconciled),
					"tablespace %s: %s", tbs.Name, tbs.Error)
			}
		}, testTimeouts[timeouts.PodRollout]).Should(Succeed())
	})
	By("checking the expected tablespaces are in the database", func() {
		Eventually(func(g Gomega) {
			instances, err := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(err).ShouldNot(HaveOccurred())
			var tbsListing string
			for _, instance := range instances.Items {
				var stdErr string
				var err error
				tbsListing, stdErr, err = exec.QueryInInstancePod(
					env.Ctx, env.Client, env.Interface, env.RestClientConfig,
					exec.PodLocator{
						Namespace: namespace,
						PodName:   instance.Name,
					}, postgres.AppDBName,
					"SELECT oid, spcname, pg_catalog.pg_get_userbyid(spcowner) FROM pg_catalog.pg_tablespace",
				)
				g.Expect(stdErr).To(BeEmpty())
				g.Expect(err).ShouldNot(HaveOccurred())
				for _, tbsConfig := range cluster.Spec.Tablespaces {
					g.Expect(tbsListing).To(ContainSubstring(tbsConfig.Name))
				}
			}
			GinkgoWriter.Printf("Tablespaces in DB:\n%s\n", tbsListing)
		}, timeout).Should(Succeed())
	})
}

func AssertTempTablespaceContent(cluster *apiv1.Cluster, timeout int, content string) {
	namespace := cluster.Namespace
	clusterName := cluster.Name
	By("checking the expected setting in a new PG session", func() {
		Eventually(func(g Gomega) {
			primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
			if err != nil {
				g.Expect(err).ShouldNot(HaveOccurred())
			}

			settingValue, stdErr, err := exec.QueryInInstancePod(
				env.Ctx, env.Client, env.Interface, env.RestClientConfig,
				exec.PodLocator{
					Namespace: namespace,
					PodName:   primary.Name,
				}, postgres.AppDBName,
				"SHOW temp_tablespaces",
			)
			g.Expect(stdErr).To(BeEmpty())
			g.Expect(err).ShouldNot(HaveOccurred())
			g.Expect(strings.Trim(settingValue, " \n")).To(Equal(content))
			GinkgoWriter.Printf("temp_tablespaces is currently set to:\n%s\n", settingValue)
		}, timeout).Should(Succeed())
	})
}

func AssertTempTablespaceBehavior(cluster *apiv1.Cluster, expectedTempTablespaceName string) {
	namespace := cluster.Namespace
	clusterName := cluster.Name

	primary, err := clusterutils.GetPrimary(env.Ctx, env.Client, namespace, clusterName)
	if err != nil {
		Expect(err).ShouldNot(HaveOccurred())
	}

	By("checking the temporary table is created into the temporary tablespace", func() {
		commandOutput, stdErr, err := exec.QueryInInstancePod(
			env.Ctx, env.Client, env.Interface, env.RestClientConfig,
			exec.PodLocator{
				Namespace: namespace,
				PodName:   primary.Name,
			}, postgres.AppDBName,
			"CREATE TEMPORARY TABLE cnp_e2e_test_table (i INTEGER); "+
				"SELECT spcname FROM pg_catalog.pg_tablespace WHERE OID="+
				"(SELECT reltablespace FROM pg_catalog.pg_class WHERE oid = 'cnp_e2e_test_table'::regclass)",
		)
		Expect(stdErr).To(BeEmpty())
		Expect(err).ShouldNot(HaveOccurred())
		commandOutputLines := strings.Split(strings.Trim(commandOutput, " \n"), "\n")
		Expect(commandOutputLines[len(commandOutputLines)-1]).To(Equal(expectedTempTablespaceName))
		GinkgoWriter.Printf("CREATE TEMPORARY ... command output was:\n%s\n", commandOutput)
	})
}

func assertCanHibernateClusterWithTablespaces(
	namespace string,
	clusterName string,
	method hibernationMethod,
	keptPVCs int,
) {
	By("verifying expected PVCs for tablespaces before hibernate", func() {
		eventuallyHasExpectedNumberOfPVCs(6, namespace)
	})

	By("hibernate the cluster", func() {
		err := hibernateOn(env.Ctx, env.Client, namespace, clusterName, method)
		Expect(err).ToNot(HaveOccurred())
	})

	By(fmt.Sprintf("verifying cluster %v pods are removed", clusterName), func() {
		Eventually(func(g Gomega) {
			podList, _ := clusterutils.ListPods(env.Ctx, env.Client, namespace, clusterName)
			g.Expect(podList.Items).Should(BeEmpty())
		}, 300).Should(Succeed())
	})

	By("verifying expected number of PVCs for tablespaces are kept in hibernation", func() {
		eventuallyHasExpectedNumberOfPVCs(keptPVCs, namespace)
	})

	By("hibernate off the cluster", func() {
		err := hibernateOff(env.Ctx, env.Client, namespace, clusterName, method)
		Expect(err).ToNot(HaveOccurred())
	})

	By("waiting for the cluster to be ready", func() {
		clusterasserts.AssertClusterIsReady(env, namespace, clusterName, testTimeouts[timeouts.ClusterIsReady])
	})

	By("verify tablespaces and PVC are there", func() {
		cluster, err := clusterutils.Get(env.Ctx, env.Client, namespace, clusterName)
		Expect(err).ToNot(HaveOccurred())
		Expect(cluster.ContainsTablespaces()).To(BeTrue())

		AssertClusterHasMountPointsAndVolumesForTablespaces(cluster, 2, testTimeouts[timeouts.PodRollout])
		AssertClusterHasPvcsAndDataDirsForTablespaces(cluster, testTimeouts[timeouts.PodRollout])
		AssertDatabaseContainsTablespaces(cluster, testTimeouts[timeouts.PodRollout])
	})

	By("verifying all PVCs for tablespaces are recreated", func() {
		eventuallyHasExpectedNumberOfPVCs(6, namespace)
	})
}

func eventuallyHasExpectedNumberOfPVCs(pvcCount int, namespace string) {
	By(fmt.Sprintf("checking cluster eventually has %d PVCs for tablespaces", pvcCount))
	Eventually(func(g Gomega) {
		pvcList, err := storage.GetPVCList(env.Ctx, env.Client, namespace)
		g.Expect(err).ShouldNot(HaveOccurred())
		tbsPvc := 0
		for _, pvc := range pvcList.Items {
			roleLabel := pvc.Labels[utils.PvcRoleLabelName]
			if roleLabel != string(utils.PVCRolePgTablespace) {
				continue
			}
			tbsPvc++
		}
		g.Expect(tbsPvc).Should(Equal(pvcCount))
	}, testTimeouts[timeouts.ClusterIsReady]).Should(Succeed())
}

type hibernationMethod string

const (
	// hibernateDeclaratively it is a keyword to use while fencing on/off the instances using annotation method
	hibernateDeclaratively hibernationMethod = "annotation"
)

func hibernateOn(
	ctx context.Context,
	crudClient client.Client,
	namespace,
	clusterName string,
	method hibernationMethod,
) error {
	switch method {
	case hibernateDeclaratively:
		cluster, err := clusterutils.Get(ctx, crudClient, namespace, clusterName)
		if err != nil {
			return err
		}
		if cluster.Annotations == nil {
			cluster.Annotations = make(map[string]string)
		}
		originCluster := cluster.DeepCopy()
		cluster.Annotations[utils.HibernationAnnotationName] = hibernation.HibernationOn

		err = objects.Patch(context.Background(), crudClient, cluster, client.MergeFrom(originCluster))
		return err
	default:
		return fmt.Errorf("unknown method: %v", method)
	}
}

func hibernateOff(
	ctx context.Context,
	crudClient client.Client,
	namespace,
	clusterName string,
	method hibernationMethod,
) error {
	switch method {
	case hibernateDeclaratively:
		cluster, err := clusterutils.Get(ctx, crudClient, namespace, clusterName)
		if err != nil {
			return err
		}
		if cluster.Annotations == nil {
			cluster.Annotations = make(map[string]string)
		}
		originCluster := cluster.DeepCopy()
		cluster.Annotations[utils.HibernationAnnotationName] = hibernation.HibernationOff

		err = objects.Patch(context.Background(), crudClient, cluster, client.MergeFrom(originCluster))
		return err
	default:
		return fmt.Errorf("unknown method: %v", method)
	}
}

func AssertBackupConditionTimestampChangedInClusterStatus(
	namespace,
	clusterName string,
	clusterConditionType apiv1.ClusterConditionType,
	lastTransactionTimeStamp *metav1.Time,
) {
	By(fmt.Sprintf("waiting for backup condition status in cluster '%v'", clusterName), func() {
		Eventually(func() (bool, error) {
			getBackupCondition, err := backups.GetConditionsInClusterStatus(
				env.Ctx, env.Client,
				namespace, clusterName, clusterConditionType,
			)
			if err != nil {
				return false, err
			}
			return getBackupCondition.LastTransitionTime.After(lastTransactionTimeStamp.Time), nil
		}, 300, 5).Should(BeTrue())
	})
}
