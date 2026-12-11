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

package promote

import (
	"context"
	"io"
	"os"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("promote with fenced instances", func() {
	const namespace = "theNamespace"
	key := types.NamespacedName{Namespace: namespace, Name: "cluster1"}

	BeforeEach(func() {
		old := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		DeferCleanup(func() {
			_ = w.Close()
			os.Stdout = old
			_, _ = io.Copy(GinkgoWriter, r)
		})
	})

	newCluster := func(fenced string) *apiv1.Cluster {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster1", Namespace: namespace},
			Status: apiv1.ClusterStatus{
				CurrentPrimary: "cluster1-1",
				TargetPrimary:  "cluster1-1",
				Phase:          apiv1.PhaseHealthy,
				Conditions: []metav1.Condition{{
					Type:    string(apiv1.ConditionClusterReady),
					Status:  metav1.ConditionTrue,
					Reason:  string(apiv1.ClusterReady),
					Message: "Cluster is Ready",
				}},
			},
		}
		if fenced != "" {
			cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["` + fenced + `"]`}
		}
		return cluster
	}

	newClient := func(cluster *apiv1.Cluster, funcs *interceptor.Funcs) k8client.Client {
		builder := fake.NewClientBuilder().WithScheme(scheme.BuildWithAllKnownScheme()).
			WithObjects(cluster,
				&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "cluster1-2", Namespace: namespace}}).
			WithStatusSubresource(cluster)
		if funcs != nil {
			builder = builder.WithInterceptorFuncs(*funcs)
		}
		return builder.Build()
	}

	getStatus := func(ctx context.Context, cli k8client.Client) apiv1.ClusterStatus {
		var cl apiv1.Cluster
		Expect(cli.Get(ctx, key, &cl)).To(Succeed())
		return cl.Status
	}

	It("refuses to switch over when the current primary is fenced", func(ctx SpecContext) {
		cli := newClient(newCluster("cluster1-1"), nil)
		before := getStatus(ctx, cli)

		err := Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)
		Expect(err).To(MatchError(ContainSubstring("cluster1-1")))
		Expect(err).To(MatchError(ContainSubstring("fenced")))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("refuses to switch over when all instances are fenced", func(ctx SpecContext) {
		cli := newClient(newCluster(utils.FenceAllInstances), nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).
			To(MatchError(ContainSubstring("cluster1-2 is fenced and cannot be promoted")))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("promotes with force when the fenced primary is lost", func(ctx SpecContext) {
		cli := newClient(newCluster("cluster1-1"), nil)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", true)).To(Succeed())
		Expect(getStatus(ctx, cli).TargetPrimary).To(Equal("cluster1-2"))
	})

	It("refuses to promote a fenced instance even with force", func(ctx SpecContext) {
		cli := newClient(newCluster(utils.FenceAllInstances), nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", true)).
			To(MatchError(ContainSubstring("cluster1-2 is fenced and cannot be promoted")))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("still promotes when only an unrelated replica is fenced", func(ctx SpecContext) {
		cli := newClient(newCluster("cluster1-3"), nil)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).To(Succeed())
		Expect(getStatus(ctx, cli).TargetPrimary).To(Equal("cluster1-2"))
	})

	It("keeps reporting success for the current, unfenced primary", func(ctx SpecContext) {
		cli := newClient(newCluster(""), nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-1", false)).To(Succeed())
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("keeps the no-op for the current primary even when it is fenced", func(ctx SpecContext) {
		cli := newClient(newCluster("cluster1-1"), nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-1", false)).To(Succeed())
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("does not rewrite the status when the switchover is already pending", func(ctx SpecContext) {
		cluster := newCluster("")
		cluster.Status.TargetPrimary = "cluster1-2"
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).To(Succeed())
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("keeps the pending switchover as is when the primary is fenced", func(ctx SpecContext) {
		cluster := newCluster("cluster1-1")
		cluster.Status.TargetPrimary = "cluster1-2"
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).To(Succeed())
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("refuses to switch over from a fenced primary after a completed failover", func(ctx SpecContext) {
		cluster := newCluster("cluster1-1")
		cluster.Status.Phase = apiv1.PhaseFailOver
		cli := newClient(cluster, nil)
		before := getStatus(ctx, cli)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).
			To(MatchError(ContainSubstring("the primary cluster1-1 is fenced")))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("still switches over the designated primary of a replica cluster", func(ctx SpecContext) {
		cluster := newCluster("cluster1-1")
		cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "origin"}
		cli := newClient(cluster, nil)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).To(Succeed())
		Expect(getStatus(ctx, cli).TargetPrimary).To(Equal("cluster1-2"))
	})

	DescribeTable("still lets a failover proceed when the failed primary is fenced",
		func(ctx SpecContext, targetPrimary string) {
			cluster := newCluster("cluster1-1")
			cluster.Status.TargetPrimary = targetPrimary
			cluster.Status.Phase = apiv1.PhaseFailOver
			cli := newClient(cluster, nil)

			Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)).To(Succeed())
			Expect(getStatus(ctx, cli).TargetPrimary).To(Equal("cluster1-2"))
		},
		Entry("with a pending target", apiv1.PendingFailoverMarker),
		Entry("with a chosen target", "cluster1-3"),
	)

	// The status of a canceled switchover does not tell which instance holds
	// the Lease, so fencing is checked only on the instance being promoted
	It("keeps redirecting a canceled switchover with force", func(ctx SpecContext) {
		cluster := newCluster("cluster1-3")
		cluster.Status.CurrentPrimary = apiv1.CanceledSwitchoverMarker
		cluster.Status.TargetPrimary = "cluster1-3"
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)

		Expect(Promote(ctx, cli, namespace, "cluster1", "cluster1-2", true)).To(Succeed())
		Expect(getStatus(ctx, cli).TargetPrimary).To(Equal("cluster1-2"))
	})

	It("does not name the cancel marker when all instances are fenced", func(ctx SpecContext) {
		cluster := newCluster(utils.FenceAllInstances)
		cluster.Status.CurrentPrimary = apiv1.CanceledSwitchoverMarker
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)
		before := getStatus(ctx, cli)

		err := Promote(ctx, cli, namespace, "cluster1", "cluster1-2", true)
		Expect(err).To(MatchError(ContainSubstring("cluster1-2 is fenced and cannot be promoted")))
		Expect(err.Error()).ToNot(ContainSubstring(apiv1.CanceledSwitchoverMarker))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	It("re-checks fencing after a conflict caused by a concurrent fence", func(ctx SpecContext) {
		fencedConcurrently := false
		patches := 0
		funcs := &interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c k8client.Client, subResource string,
				obj k8client.Object, patch k8client.Patch, opts ...k8client.SubResourcePatchOption,
			) error {
				patches++
				if !fencedConcurrently {
					fencedConcurrently = true
					var live apiv1.Cluster
					Expect(c.Get(ctx, key, &live)).To(Succeed())
					live.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster1-1"]`}
					Expect(c.Update(ctx, &live)).To(Succeed())
				}
				return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
			},
		}
		cli := newClient(newCluster(""), funcs)
		before := getStatus(ctx, cli)

		err := Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)
		Expect(fencedConcurrently).To(BeTrue())
		Expect(patches).To(Equal(1), "the retry must not patch again")
		Expect(err).To(MatchError(ContainSubstring("cluster1-1")))
		Expect(getStatus(ctx, cli)).To(Equal(before))
	})

	// printed returns what Promote prints, and its error
	printed := func(ctx context.Context, cli k8client.Client, serverName string) (string, error) {
		old := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		err := Promote(ctx, cli, namespace, "cluster1", serverName, false)
		_ = w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		return string(out), err
	}

	It("names the fenced target of a pending switchover", func(ctx SpecContext) {
		cluster := newCluster("")
		cluster.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster1-1","cluster1-2"]`}
		cluster.Status.TargetPrimary = "cluster1-2"
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)

		out, err := printed(ctx, cli, "cluster1-2")
		Expect(err).ToNot(HaveOccurred())
		Expect(out).To(ContainSubstring("cluster1-2 is fenced"))
		Expect(out).ToNot(ContainSubstring("completes when"))
	})

	It("does not promise that lifting the fence completes a pending switchover", func(ctx SpecContext) {
		cluster := newCluster("cluster1-1")
		cluster.Status.TargetPrimary = "cluster1-2"
		cluster.Status.Phase = apiv1.PhaseSwitchover
		cli := newClient(cluster, nil)

		out, err := printed(ctx, cli, "cluster1-2")
		Expect(err).ToNot(HaveOccurred())
		Expect(out).To(ContainSubstring("cluster1-1 is fenced"))
		Expect(out).ToNot(ContainSubstring("completes when"))
	})

	It("reports a changed primary before a fence set at the same time", func(ctx SpecContext) {
		changed := false
		funcs := &interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c k8client.Client, subResource string,
				obj k8client.Object, patch k8client.Patch, opts ...k8client.SubResourcePatchOption,
			) error {
				if !changed {
					changed = true
					var live apiv1.Cluster
					Expect(c.Get(ctx, key, &live)).To(Succeed())
					live.Status.TargetPrimary = "cluster1-3"
					live.Status.Phase = apiv1.PhaseSwitchover
					Expect(c.Status().Update(ctx, &live)).To(Succeed())
					Expect(c.Get(ctx, key, &live)).To(Succeed())
					live.Annotations = map[string]string{utils.FencedInstanceAnnotation: `["cluster1-1"]`}
					Expect(c.Update(ctx, &live)).To(Succeed())
				}
				return c.SubResource(subResource).Patch(ctx, obj, patch, opts...)
			},
		}
		cli := newClient(newCluster(""), funcs)

		err := Promote(ctx, cli, namespace, "cluster1", "cluster1-2", false)
		Expect(changed).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("changed while promoting")))
	})
})
