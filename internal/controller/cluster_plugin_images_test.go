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

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin"
	pluginClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	rolloutManager "github.com/cloudnative-pg/cloudnative-pg/internal/controller/rollout"
	schemeBuilder "github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/reconciler/persistentvolumeclaim"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const testSidecarName = "plugin-sidecar"

// sidecarPluginClient injects a sidecar in every instance pod it evaluates
type sidecarPluginClient struct {
	pluginClient.Client

	image   string
	native  bool
	env     []corev1.EnvVar
	evalled int
}

func (c *sidecarPluginClient) LifecycleHook(
	_ context.Context,
	_ plugin.OperationVerb,
	_ k8client.Object,
	object k8client.Object,
) (k8client.Object, error) {
	c.evalled++

	pod := object.(*corev1.Pod)
	sidecar := corev1.Container{Name: testSidecarName, Image: c.image, Env: c.env}
	if !c.native {
		pod.Spec.Containers = append(pod.Spec.Containers, sidecar)
		return pod, nil
	}

	sidecar.RestartPolicy = new(corev1.ContainerRestartPolicyAlways)
	pod.Spec.InitContainers = append(pod.Spec.InitContainers, sidecar)

	return pod, nil
}

var _ = Describe("In-place replacement of the plugin images", func() {
	var (
		cluster                     *apiv1.Cluster
		primary, replica2, replica3 *corev1.Pod
		statuses                    *postgres.PostgresqlStatusList
		recorder                    *record.FakeRecorder
		plugins                     *sidecarPluginClient
		r                           *ClusterReconciler

		podPatches int
		patchedPod string
		patchErr   error
	)

	// evaluate renders an instance pod as the plugin would do it
	evaluate := func(ctx context.Context, serial int) *corev1.Pod {
		pod, err := specs.NewInstance(pluginClient.SetPluginClientInContext(ctx, plugins), *cluster.DeepCopy(), serial)
		Expect(err).ToNot(HaveOccurred())
		return pod
	}

	BeforeEach(func(ctx SpecContext) {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-images", Namespace: "default"},
			Spec: apiv1.ClusterSpec{
				Instances:             3,
				ImageName:             "postgres:13.11",
				PluginsUpdateStrategy: apiv1.PluginsUpdateStrategyInPlace,
			},
			Status: apiv1.ClusterStatus{
				Instances:      3,
				ReadyInstances: 3,
				Image:          "postgres:13.11",
				CurrentPrimary: "cluster-images-1",
				TargetPrimary:  "cluster-images-1",
			},
		}

		plugins = &sidecarPluginClient{image: "plugin:1", native: true}
		primary = evaluate(ctx, 1)
		replica2 = evaluate(ctx, 2)
		replica3 = evaluate(ctx, 3)

		// the sidecars are running
		for i, pod := range []*corev1.Pod{primary, replica2, replica3} {
			pod.UID = types.UID(fmt.Sprintf("uid-%d", i+1))
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
				Name:        testSidecarName,
				ContainerID: fmt.Sprintf("containerd://old-%d", i+1),
				Ready:       true,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
					StartedAt: metav1.NewTime(time.Now().Add(-time.Hour)),
				}},
			}}
		}

		// the list is ordered by lag, primary first: instance 3 is the most lagged
		statuses = &postgres.PostgresqlStatusList{Items: []postgres.PostgresqlStatus{
			{Pod: primary, IsPodReady: true, ExecutableHash: "test_hash"},
			{Pod: replica2, IsPodReady: true, ExecutableHash: "test_hash"},
			{Pod: replica3, IsPodReady: true, ExecutableHash: "test_hash"},
		}}

		podPatches, patchedPod, patchErr = 0, "", nil
		recorder = record.NewFakeRecorder(120)
	})

	JustBeforeEach(func(ctx SpecContext) {
		fakeClient := fake.NewClientBuilder().
			WithScheme(schemeBuilder.BuildWithAllKnownScheme()).
			WithObjects(cluster, primary.DeepCopy(), replica2.DeepCopy(), replica3.DeepCopy()).
			WithStatusSubresource(&apiv1.Cluster{}).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(
					ctx context.Context, cl k8client.WithWatch,
					obj k8client.Object, patch k8client.Patch, opts ...k8client.PatchOption,
				) error {
					podPatches++
					patchedPod = obj.GetName()
					if err := patchErr; err != nil {
						return err
					}
					return cl.Patch(ctx, obj, patch, opts...)
				},
			}).
			Build()

		r = &ClusterReconciler{
			Client:         fakeClient,
			Recorder:       recorder,
			rolloutManager: rolloutManager.New(time.Hour, 0),
		}
		// the operator works on the pods as the API server returned them
		for i := range statuses.Items {
			Expect(r.Get(ctx, k8client.ObjectKeyFromObject(statuses.Items[i].Pod), statuses.Items[i].Pod)).To(Succeed())
		}
	})

	// reconcile runs the step with the plugin as it is now, and tells whether
	// it replaced the images of a pod
	reconcile := func(ctx context.Context) (bool, error) {
		patches := podPatches
		res, err := r.reconcilePluginImages(
			pluginClient.SetPluginClientInContext(ctx, plugins), cluster, statuses)
		if errors.Is(err, ErrNextLoop) && res.IsZero() && patchErr == nil && podPatches > patches {
			return true, nil
		}
		return false, err
	}

	// reconcileWithWait is reconcile, telling how long to wait before looking again
	reconcileWithWait := func(ctx context.Context) (bool, time.Duration) {
		patches := podPatches
		res, err := r.reconcilePluginImages(
			pluginClient.SetPluginClientInContext(ctx, plugins), cluster, statuses)
		if res.RequeueAfter > 0 {
			Expect(err).To(Equal(ErrNextLoop))
			return false, res.RequeueAfter
		}
		if podPatches > patches {
			Expect(err).To(Equal(ErrNextLoop))
			return true, 0
		}
		Expect(err).ToNot(HaveOccurred())
		return false, 0
	}

	// sidecarOf returns the sidecar of a pod, as the pod has it and as the
	// pod spec annotation records it
	sidecarOf := func(ctx context.Context, name string) (live, recorded corev1.Container) {
		var pod corev1.Pod
		Expect(r.Get(ctx, k8client.ObjectKey{Namespace: cluster.Namespace, Name: name}, &pod)).To(Succeed())

		var storedPodSpec corev1.PodSpec
		Expect(json.Unmarshal([]byte(pod.Annotations[utils.PodSpecAnnotationName]), &storedPodSpec)).To(Succeed())

		find := func(containers []corev1.Container) corev1.Container {
			for _, container := range containers {
				if container.Name == testSidecarName {
					return container
				}
			}
			Fail("sidecar not found in " + name)
			return corev1.Container{}
		}
		return find(pod.Spec.InitContainers), find(storedPodSpec.InitContainers)
	}

	// kubeletRestartsSidecar simulates the kubelet restarting the sidecar of
	// the given instance, which gets a new container ID
	kubeletRestartsSidecar := func(name string) {
		for i := range statuses.Items {
			pod := statuses.Items[i].Pod
			if pod.Name != name {
				continue
			}
			for j := range pod.Status.InitContainerStatuses {
				pod.Status.InitContainerStatuses[j].ContainerID = "containerd://new-" + name
				pod.Status.InitContainerStatuses[j].Ready = true
				pod.Status.InitContainerStatuses[j].State.Running = &corev1.ContainerStateRunning{
					StartedAt: metav1.NewTime(time.Now().Add(-time.Minute)),
				}
			}
			return
		}
		Fail("instance not found: " + name)
	}

	events := func() []string {
		var result []string
		for len(recorder.Events) > 0 {
			result = append(result, <-recorder.Events)
		}
		return result
	}

	When("the plugin image does not change", func() {
		It("does nothing", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})
	})

	When("the plugin image changes", func() {
		BeforeEach(func() {
			plugins.image = "plugin:2"
		})

		It("replaces the image of one instance at a time, the most lagged replica first, the primary last",
			func(ctx SpecContext) {
				for i, name := range []string{"cluster-images-3", "cluster-images-2", "cluster-images-1"} {
					Expect(reconcile(ctx)).To(BeTrue())
					Expect(patchedPod).To(Equal(name))
					Expect(podPatches).To(Equal(i + 1))

					live, recorded := sidecarOf(ctx, name)
					Expect(live.Image).To(Equal("plugin:2"))
					Expect(recorded.Image).To(Equal("plugin:2"))

					kubeletRestartsSidecar(name)
				}
				Expect(events()).To(HaveLen(3))

				// nothing is left
				Expect(reconcile(ctx)).To(BeFalse())
				Expect(podPatches).To(Equal(3))
			})

		It("waits for the kubelet to restart the sidecar, even if the pod still looks ready", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeTrue())
			Expect(patchedPod).To(Equal("cluster-images-3"))

			// the kubelet did not notice the change yet: the pod is still ready
			Expect(statuses.Items[2].IsPodReady).To(BeTrue())
			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(Equal(1))

			// the sidecar restarted, and the pod is not ready until the probes pass
			kubeletRestartsSidecar("cluster-images-3")
			statuses.Items[2].IsPodReady = false
			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(Equal(1))

			statuses.Items[2].IsPodReady = true
			Expect(reconcile(ctx)).To(BeTrue())
			Expect(patchedPod).To(Equal("cluster-images-2"))
		})

		It("replaces the image again at once when it changes while the kubelet has not restarted the sidecar",
			func(ctx SpecContext) {
				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-3"))

				// the pod is still ready and the old sidecar still runs
				Expect(statuses.Items[2].IsPodReady).To(BeTrue())
				plugins.image = "plugin:3"

				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-3"))
				Expect(podPatches).To(Equal(2))

				live, recorded := sidecarOf(ctx, "cluster-images-3")
				Expect(live.Image).To(Equal("plugin:3"))
				Expect(recorded.Image).To(Equal("plugin:3"))
			})

		// The first status the kubelet writes after the restart has the new
		// container ID and still says that the container is ready and started: the
		// state of the old container. The honest values come a moment later.
		It("waits for the sidecar to be running for a while, as it looks ready in the first status after a restart",
			func(ctx SpecContext) {
				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-3"))

				kubeletRestartsSidecar("cluster-images-3")
				statuses.Items[2].Pod.Status.InitContainerStatuses[0].State.Running.StartedAt = metav1.Now()

				replaced, wait := reconcileWithWait(ctx)
				Expect(replaced).To(BeFalse())
				Expect(podPatches).To(Equal(1))
				// the operator looks again when the time has passed
				Expect(wait).To(BeNumerically(">", 0))
				Expect(wait).To(BeNumerically("<=", pluginImagesSettleTime))

				sidecar := &statuses.Items[2].Pod.Status.InitContainerStatuses[0]
				sidecar.State.Running.StartedAt = metav1.NewTime(time.Now().Add(-pluginImagesSettleTime - time.Second))
				replaced, wait = reconcileWithWait(ctx)
				Expect(replaced).To(BeTrue())
				Expect(wait).To(BeZero())
				Expect(patchedPod).To(Equal("cluster-images-2"))
			})

		It("waits while the restarted sidecar is not ready, even if the pod still looks ready", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeTrue())
			kubeletRestartsSidecar("cluster-images-3")
			statuses.Items[2].Pod.Status.InitContainerStatuses[0].Ready = false

			replaced, wait := reconcileWithWait(ctx)
			Expect(replaced).To(BeFalse())
			// a change of the pod wakes the operator up, there is nothing to count
			Expect(wait).To(BeZero())
			Expect(podPatches).To(Equal(1))
		})

		It("does not ask to wait when nothing is waiting to be replaced", func(ctx SpecContext) {
			plugins.image = "plugin:1"

			replaced, wait := reconcileWithWait(ctx)
			Expect(replaced).To(BeFalse())
			Expect(wait).To(BeZero())
		})

		It("records the container the kubelet has to restart", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeTrue())

			var pod corev1.Pod
			Expect(r.Get(ctx, k8client.ObjectKeyFromObject(replica3), &pod)).To(Succeed())
			Expect(pod.Annotations).To(HaveKeyWithValue(
				utils.PluginImagesRestartAnnotationName,
				`{"plugin-sidecar":"containerd://old-3"}`))
		})

		When("the sidecar of an instance had not started", func() {
			BeforeEach(func() {
				replica3.Status.InitContainerStatuses = nil
			})

			It("has nothing to wait for on that instance", func(ctx SpecContext) {
				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-3"))
				Expect(statuses.Items[2].Pod.Annotations).ToNot(HaveKey(utils.PluginImagesRestartAnnotationName))

				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-2"))
			})
		})

		It("does not touch the other containers of the pod", func(ctx SpecContext) {
			var before corev1.Pod
			Expect(r.Get(ctx, k8client.ObjectKeyFromObject(replica3), &before)).To(Succeed())

			Expect(reconcile(ctx)).To(BeTrue())

			var after corev1.Pod
			Expect(r.Get(ctx, k8client.ObjectKeyFromObject(replica3), &after)).To(Succeed())
			Expect(after.UID).To(Equal(before.UID))
			Expect(after.Spec.Containers).To(BeComparableTo(before.Spec.Containers))
			Expect(after.Spec.InitContainers[0]).To(BeComparableTo(before.Spec.InitContainers[0]))
		})

		// The ordinary rollout runs after reconcilePluginImages in the same
		// reconciliation, and it must not recreate what is handled in place
		DescribeTable("does not recreate a pod that is handled in place",
			func(ctx SpecContext, name string, prepare func(ctx context.Context)) {
				prepare(ctx)

				pluginCtx := pluginClient.SetPluginClientInContext(ctx, plugins)
				done, err := r.rolloutRequiredInstances(pluginCtx, cluster, statuses)
				Expect(err).ToNot(HaveOccurred())
				Expect(done).To(BeFalse())

				Expect(podPatches).To(BeZero())
				var pod corev1.Pod
				Expect(r.Get(ctx, k8client.ObjectKey{Namespace: cluster.Namespace, Name: name}, &pod)).To(Succeed())
				Expect(pod.DeletionTimestamp).To(BeNil())
				Expect(events()).ToNot(ContainElement(ContainSubstring("UpgradingInstance")))
			},
			Entry("a replica, while the one before is restarting its sidecar", "cluster-images-2",
				func(ctx context.Context) {
					// the most lagged replica is replaced and still looks ready: the
					// gate keeps the others waiting, and the rollout runs right after
					Expect(reconcile(ctx)).To(BeTrue())
					Expect(patchedPod).To(Equal("cluster-images-3"))
					podPatches = 0
				}),
			Entry("the primary", "cluster-images-1",
				func(context.Context) {
					statuses.Items = statuses.Items[:1]
				}),
		)

		It("does nothing with the recreate strategy", func(ctx SpecContext) {
			cluster.Spec.PluginsUpdateStrategy = apiv1.PluginsUpdateStrategyRecreate

			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})

		It("does nothing when the strategy is not set", func(ctx SpecContext) {
			cluster.Spec.PluginsUpdateStrategy = ""

			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})

		It("replaces first an instance that is not settled, so that it can be fixed", func(ctx SpecContext) {
			statuses.Items[1].IsPodReady = false

			Expect(reconcile(ctx)).To(BeTrue())
			Expect(patchedPod).To(Equal("cluster-images-2"))
			live, _ := sidecarOf(ctx, "cluster-images-2")
			Expect(live.Image).To(Equal("plugin:2"))
			live, _ = sidecarOf(ctx, "cluster-images-3")
			Expect(live.Image).To(Equal("plugin:1"))
		})

		When("an instance that does not need the new image is not ready", func() {
			BeforeEach(func(ctx SpecContext) {
				replica2 = evaluate(ctx, 2)
				statuses.Items[1].Pod = replica2
				statuses.Items[1].IsPodReady = false
			})

			It("does not start on a healthy instance", func(ctx SpecContext) {
				Expect(reconcile(ctx)).To(BeFalse())
				Expect(podPatches).To(BeZero())
			})
		})

		It("waits when an instance is missing", func(ctx SpecContext) {
			statuses.Items = statuses.Items[:2]

			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})

		It("does not touch a pod that is being deleted", func(ctx SpecContext) {
			now := metav1.Now()
			statuses.Items[2].Pod.DeletionTimestamp = &now
			statuses.Items[2].IsPodReady = false
			statuses.Items = statuses.Items[:3]

			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})

		It("replaces the images of the primary last, wherever it is in the list", func(ctx SpecContext) {
			// the primary is not the first of the list, as after a failover
			statuses.Items[0], statuses.Items[1] = statuses.Items[1], statuses.Items[0]

			for _, name := range []string{"cluster-images-3", "cluster-images-2", "cluster-images-1"} {
				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal(name))
				kubeletRestartsSidecar(name)
			}
			Expect(podPatches).To(Equal(3))

			live, recorded := sidecarOf(ctx, "cluster-images-1")
			Expect(live.Image).To(Equal("plugin:2"))
			Expect(recorded.Image).To(Equal("plugin:2"))

			// nothing is left
			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(Equal(3))
		})

		It("replaces the images of a primary that is the only instance", func(ctx SpecContext) {
			statuses.Items = statuses.Items[:1]
			cluster.Status.Instances = 1

			Expect(reconcile(ctx)).To(BeTrue())
			Expect(patchedPod).To(Equal("cluster-images-1"))
		})

		DescribeTable("falls back to the rollout when the API server rejects the patch",
			func(ctx SpecContext, rejection error) {
				patchErr = rejection

				Expect(reconcile(ctx)).To(BeFalse())
				Expect(podPatches).To(Equal(1))
				Expect(events()).To(ConsistOf(ContainSubstring("Warning InPlacePluginImagesFailed")))
				live, _ := sidecarOf(ctx, "cluster-images-3")
				Expect(live.Image).To(Equal("plugin:1"))
			},
			Entry("forbidden",
				apierrs.NewForbidden(schema.GroupResource{Resource: "pods"}, "cluster-images-3", errors.New("denied"))),
			Entry("invalid",
				apierrs.NewInvalid(schema.GroupKind{Kind: "Pod"}, "cluster-images-3", nil)),
			Entry("malformed", apierrs.NewBadRequest("malformed patch")),
		)

		It("recreates the pod with the ordinary rollout, and only that one, when the API server rejects the patch",
			func(ctx SpecContext) {
				patchErr = apierrs.NewInvalid(schema.GroupKind{Kind: "Pod"}, "cluster-images-3", nil)
				Expect(reconcile(ctx)).To(BeFalse())
				patchErr = nil
				Expect(events()).To(ConsistOf(ContainSubstring("Warning InPlacePluginImagesFailed")))

				// the rejected pod is left to the rollout
				pluginCtx := pluginClient.SetPluginClientInContext(ctx, plugins)
				done, err := r.rolloutRequiredInstances(pluginCtx, cluster, statuses)
				Expect(err).ToNot(HaveOccurred())
				Expect(done).To(BeTrue())
				Expect(events()).To(ContainElement(ContainSubstring("Upgrading instance cluster-images-3")))
				Expect(apierrs.IsNotFound(r.Get(ctx, k8client.ObjectKeyFromObject(replica3), &corev1.Pod{}))).To(BeTrue())

				// and the others are still handled in place
				var pod corev1.Pod
				Expect(r.Get(ctx, k8client.ObjectKeyFromObject(replica2), &pod)).To(Succeed())
				statuses.Items = statuses.Items[:2]
				cluster.Status.Instances = 2
				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-2"))
			})

		It("fails on other errors", func(ctx SpecContext) {
			patchErr = errors.New("connection refused")

			replaced, err := reconcile(ctx)
			Expect(err).To(MatchError(ContainSubstring("connection refused")))
			Expect(replaced).To(BeFalse())
		})

		It("goes to the next loop on a conflict on the pod", func(ctx SpecContext) {
			patchErr = &apierrs.StatusError{ErrStatus: metav1.Status{
				Status:  metav1.StatusFailure,
				Code:    409,
				Reason:  metav1.StatusReasonConflict,
				Details: &metav1.StatusDetails{Kind: "pods"},
			}}

			_, err := reconcile(ctx)
			Expect(err).To(Equal(ErrNextLoop))
		})

		// The kubelet kills the sidecar before it pulls the new image: when the
		// image cannot start, the pod is not ready while PostgreSQL keeps running
		// and reporting its status.
		It("replaces a broken image on a primary that is not ready, through the reconciliation steps",
			func(ctx SpecContext) {
				pluginCtx := pluginClient.SetPluginClientInContext(ctx, plugins)
				statuses.Items = statuses.Items[:1]
				statuses.Items[0].IsPrimary = true
				cluster.Spec.Instances = 1
				cluster.Status.Instances = 1
				cluster.Status.ReadyInstances = 1

				Expect(reconcile(ctx)).To(BeTrue())
				Expect(patchedPod).To(Equal("cluster-images-1"))

				// the sidecar did not come back: its status keeps the killed container
				pod := statuses.Items[0].Pod
				sidecar := &pod.Status.InitContainerStatuses[0]
				sidecar.Ready = false
				sidecar.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}
				pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
				statuses.Items[0].IsPodReady = false

				// the image is fixed
				plugins.image = "plugin:3"

				cluster.Spec.StorageConfiguration = apiv1.StorageConfiguration{Size: "1G"}
				resources := &managedResources{
					instances: corev1.PodList{Items: []corev1.Pod{*pod}},
					pvcs: corev1.PersistentVolumeClaimList{
						Items: newFakePVC(r.Client, cluster, 1, persistentvolumeclaim.StatusReady),
					},
				}

				// the steps of the reconciliation, in their order
				Expect(r.evaluatePodReadinessGuards(pluginCtx, cluster, *statuses)).To(BeZero())
				switchover, err := r.handleSwitchover(pluginCtx, cluster, resources, *statuses)
				Expect(err).ToNot(HaveOccurred())
				Expect(switchover).To(BeNil())
				_, err = r.reconcileResources(pluginCtx, cluster, resources, *statuses)
				Expect(err).To(Equal(ErrNextLoop))

				live, recorded := sidecarOf(ctx, "cluster-images-1")
				Expect(live.Image).To(Equal("plugin:3"))
				Expect(recorded.Image).To(Equal("plugin:3"))
				Expect(cluster.Status.TargetPrimary).To(Equal("cluster-images-1"))
			})

		// Electing an instance whose pod is not ready gives a primary that the
		// read-write Service does not route to
		It("keeps the readiness guard on a replica whose sidecar did not come back", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeTrue())
			Expect(patchedPod).To(Equal("cluster-images-3"))

			replica := statuses.Items[2]
			sidecar := &replica.Pod.Status.InitContainerStatuses[0]
			sidecar.Ready = false
			sidecar.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}
			replica.IsPodReady = false

			// the primary is down: it does not report its status, and sorts last
			primaryStatus := statuses.Items[0]
			primaryStatus.Error = errors.New("unreachable")
			primaryStatus.IsPodReady = false
			statuses.Items = []postgres.PostgresqlStatus{replica, primaryStatus}

			pluginCtx := pluginClient.SetPluginClientInContext(ctx, plugins)
			Expect(r.evaluatePodReadinessGuards(pluginCtx, cluster, *statuses).RequeueAfter).To(Equal(10 * time.Second))
		})

		It("does not replace the image when something else changed", func(ctx SpecContext) {
			plugins.env = []corev1.EnvVar{{Name: "NEW", Value: "true"}}

			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})
	})

	When("the sidecar is a regular container", func() {
		BeforeEach(func(ctx SpecContext) {
			plugins.native = false
			primary = evaluate(ctx, 1)
			replica2 = evaluate(ctx, 2)
			replica3 = evaluate(ctx, 3)
			statuses.Items[0].Pod = primary
			statuses.Items[1].Pod = replica2
			statuses.Items[2].Pod = replica3
			plugins.image = "plugin:2"
		})

		It("does not replace the image", func(ctx SpecContext) {
			Expect(reconcile(ctx)).To(BeFalse())
			Expect(podPatches).To(BeZero())
		})
	})
})
