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
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	pluginClient "github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/client"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cnpi/plugin/connection"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/resources/status"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakePluginClient struct {
	pluginClient.Client
	setClusterStatus         map[string]string
	setClusterStatusErr      error
	setStatusInClusterCalled bool
	postReconcileResult      pluginClient.ReconcilerHookResult
	metadataList             []connection.Metadata
}

func (f *fakePluginClient) SetStatusInCluster(
	_ context.Context,
	_ k8client.Object,
) (map[string]string, error) {
	f.setStatusInClusterCalled = true
	return f.setClusterStatus, f.setClusterStatusErr
}

func (f *fakePluginClient) PostReconcile(
	_ context.Context,
	_ k8client.Object,
	_ k8client.Object,
) pluginClient.ReconcilerHookResult {
	return f.postReconcileResult
}

func (f *fakePluginClient) MetadataList() []connection.Metadata {
	return f.metadataList
}

var _ = Describe("setStatusPluginHook", func() {
	const pluginName = "test1_plugin"
	var (
		cluster       *apiv1.Cluster
		cli           k8client.Client
		pluginCli     *fakePluginClient
		statusPatches int
	)

	newCluster := func(reportedStatus string) *apiv1.Cluster {
		return &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test",
				Namespace: "test-suite",
			},
			Status: apiv1.ClusterStatus{
				PluginStatus: []apiv1.PluginStatus{
					{
						Name:   pluginName,
						Status: reportedStatus,
					},
				},
			},
		}
	}

	// newClient counts the status patches reaching the API server, so a spec
	// can tell "converged" from "written again with the same content".
	newClient := func(cluster *apiv1.Cluster) k8client.Client {
		return fake.NewClientBuilder().
			WithObjects(cluster).
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithStatusSubresource(&apiv1.Cluster{}).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(
					ctx context.Context,
					c k8client.Client,
					subResourceName string,
					obj k8client.Object,
					patch k8client.Patch,
					opts ...k8client.SubResourcePatchOption,
				) error {
					if subResourceName == "status" {
						statusPatches++
					}
					return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
				},
			}).
			Build()
	}

	BeforeEach(func() {
		statusPatches = 0
		cluster = newCluster("")
		cli = newClient(cluster)
		pluginCli = &fakePluginClient{}
	})

	It("should properly populated the plugin status", func(ctx SpecContext) {
		content, err := json.Marshal(map[string]string{"key": "value"})
		Expect(err).ToNot(HaveOccurred())
		pluginCli.setClusterStatus = map[string]string{pluginName: string(content)}
		res, err := setStatusPluginHook(ctx, cli, pluginCli, cluster)
		Expect(err).ToNot(HaveOccurred())
		Expect(res).ToNot(BeNil())
		Expect(cluster.Status.PluginStatus[0].Status).To(BeEquivalentTo(string(content)))
		Expect(statusPatches).To(Equal(1))
	})

	It("does not patch when the plugin reports the status already stored", func(ctx SpecContext) {
		// The other half of the flapping loop: re-writing an unchanged status
		// wakes the reconciler through its own Cluster watch, which has no
		// predicate, so the loop sustains itself.
		const content = `{"key":"value"}`
		cluster = newCluster(content)
		cli = newClient(cluster)
		pluginCli.setClusterStatus = map[string]string{pluginName: content}

		res, err := setStatusPluginHook(ctx, cli, pluginCli, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(statusPatches).To(BeZero())
		// Converging must not stop the polling of the reporting plugin.
		Expect(res.RequeueAfter).To(Equal(5 * time.Second))
	})
})

var _ = Describe("finalizeReconciliation", func() {
	const pluginName = "test1_plugin"
	const initialPhase = "InitialPhase"

	var (
		cluster    *apiv1.Cluster
		cli        k8client.Client
		pluginCli  *fakePluginClient
		reconciler *ClusterReconciler
	)

	BeforeEach(func() {
		cluster = &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test",
				Namespace: "test-suite",
			},
			Status: apiv1.ClusterStatus{
				Phase: initialPhase,
				PluginStatus: []apiv1.PluginStatus{
					{Name: pluginName},
				},
			},
		}
		cli = fake.NewClientBuilder().
			WithObjects(cluster).
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithStatusSubresource(&apiv1.Cluster{}).
			Build()

		pluginCli = &fakePluginClient{}
		reconciler = &ClusterReconciler{
			Client: cli,
		}
	})

	It("registers PhaseHealthy when no plugin sets a status", func(ctx SpecContext) {
		res, err := reconciler.finalizeReconciliation(ctx, pluginCli, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(res.IsZero()).To(BeTrue())

		var fresh apiv1.Cluster
		Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(apiv1.PhaseHealthy))
	})

	It("registers PhaseHealthy and propagates the requeue when plugins patch their statuses", func(ctx SpecContext) {
		// setStatusPluginHook returns RequeueAfter=5s whenever a plugin
		// reports a status. That requeue must NOT short-circuit the PhaseHealthy
		// registration: clusters with status-reporting plugins (e.g.
		// barman-cloud) requeue every 5s in steady state and would otherwise
		// never reach Healthy.
		content, err := json.Marshal(map[string]string{"key": "value"})
		Expect(err).ToNot(HaveOccurred())
		pluginCli.setClusterStatus = map[string]string{pluginName: string(content)}

		res, err := reconciler.finalizeReconciliation(ctx, pluginCli, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(5 * time.Second))

		var fresh apiv1.Cluster
		Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(apiv1.PhaseHealthy))
		Expect(fresh.Status.PluginStatus[0].Status).To(BeEquivalentTo(string(content)))
	})

	It("does not mark the cluster ready when a plugin status patch refreshes it with a newer generation",
		func(ctx SpecContext) {
			// The API server already stores a newer generation of the cluster.
			// The plugin status patch decodes it into the cluster this loop is
			// working on, so the loop did not evaluate a single generation.
			stored := cluster.DeepCopy()
			stored.Generation = 2
			cluster.Generation = 1
			cli = fake.NewClientBuilder().
				WithObjects(stored).
				WithScheme(scheme.BuildWithAllKnownScheme()).
				WithStatusSubresource(&apiv1.Cluster{}).
				Build()
			reconciler.Client = cli
			pluginCli.setClusterStatus = map[string]string{pluginName: `{"key":"value"}`}

			_, err := reconciler.finalizeReconciliation(status.WithReconciledGeneration(ctx, 1), pluginCli, cluster)

			Expect(err).ToNot(HaveOccurred())
			Expect(cluster.Generation).To(Equal(int64(2)))

			var fresh apiv1.Cluster
			Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
			Expect(fresh.Status.Phase).To(Equal(apiv1.PhaseHealthy))
			Expect(meta.FindStatusCondition(fresh.Status.Conditions, string(apiv1.ConditionClusterReady))).To(BeNil())
			Expect(fresh.Status.ObservedGeneration).To(BeZero())
		})

	It("does not register PhaseHealthy when post-reconcile returns an error", func(ctx SpecContext) {
		// Regression test for #8582: when a post-reconcile plugin hook
		// returns an error, the loop must not also mark the cluster
		// Healthy. Otherwise the next reconciliation overwrites the
		// PhaseFailurePlugin set by Reconcile()'s error path and the
		// cluster oscillates between Healthy and FailurePlugin.
		expectedErr := errors.New("plugin post-reconcile failure")
		pluginCli.postReconcileResult = pluginClient.ReconcilerHookResult{Err: expectedErr}

		_, err := reconciler.finalizeReconciliation(ctx, pluginCli, cluster)

		Expect(err).To(MatchError(expectedErr))
		// A post-reconcile error must short-circuit before the status sync.
		Expect(pluginCli.setStatusInClusterCalled).To(BeFalse())

		var fresh apiv1.Cluster
		Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(initialPhase))
	})

	It("registers PhaseHealthy when post-reconcile requests a requeue without error", func(ctx SpecContext) {
		// A plugin requesting a requeue (no error) from PostReconcile must
		// still transition the cluster to Healthy, and the status sync is
		// skipped because the requeue already short-circuits the loop.
		pluginCli.postReconcileResult = pluginClient.ReconcilerHookResult{
			Result: ctrl.Result{RequeueAfter: 30 * time.Second},
		}

		res, err := reconciler.finalizeReconciliation(ctx, pluginCli, cluster)

		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(30 * time.Second))
		Expect(pluginCli.setStatusInClusterCalled).To(BeFalse())

		var fresh apiv1.Cluster
		Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(apiv1.PhaseHealthy))
	})

	It("does not register PhaseHealthy when SetStatusInCluster returns an error", func(ctx SpecContext) {
		expectedErr := errors.New("set status failure")
		pluginCli.setClusterStatusErr = expectedErr

		_, err := reconciler.finalizeReconciliation(ctx, pluginCli, cluster)

		// errors.Is to ensure the wrap chain is preserved (%w, not %v):
		// downstream callers depend on Unwrap to classify plugin errors via
		// cnpgiClient.ContainsPluginError.
		Expect(errors.Is(err, expectedErr)).To(BeTrue())

		var fresh apiv1.Cluster
		Expect(cli.Get(ctx, k8client.ObjectKeyFromObject(cluster), &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(initialPhase))
	})
})
