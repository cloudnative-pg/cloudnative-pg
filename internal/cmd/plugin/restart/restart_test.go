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

package restart

import (
	"io"
	"os"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8client "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/cmd/plugin"
	"github.com/cloudnative-pg/cloudnative-pg/internal/scheme"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("restart subcommand", func() {
	const namespace = "theNamespace"

	pendingSince := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	newCluster := func(approval apiv1.RolloutApproval, status metav1.ConditionStatus) *apiv1.Cluster {
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster1", Namespace: namespace},
			Spec:       apiv1.ClusterSpec{RolloutStrategy: &apiv1.RolloutStrategy{Approval: approval}},
		}
		if status != "" {
			cluster.Status.Conditions = []metav1.Condition{{
				Type:               string(apiv1.ConditionPendingRestart),
				Status:             status,
				Reason:             string(apiv1.ConditionReasonPodRolloutRequired),
				Message:            "the instance is using a different image",
				LastTransitionTime: metav1.NewTime(pendingSince),
			}}
		}
		return cluster
	}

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

	setup := func(cluster *apiv1.Cluster) {
		plugin.Client = fake.NewClientBuilder().
			WithScheme(scheme.BuildWithAllKnownScheme()).
			WithObjects(cluster).
			Build()
		plugin.Namespace = namespace
	}

	get := func(ctx SpecContext) apiv1.Cluster {
		var cluster apiv1.Cluster
		Expect(plugin.Client.Get(ctx, k8client.ObjectKey{Namespace: namespace, Name: "cluster1"}, &cluster)).To(Succeed())
		return cluster
	}

	It("authorizes the pending restart of a cluster requiring approval", func(ctx SpecContext) {
		cluster := newCluster(apiv1.RolloutApprovalBeforeRollout, metav1.ConditionTrue)
		setup(cluster)

		Expect(restart(ctx, "cluster1", false)).To(Succeed())

		updated := get(ctx)
		Expect(updated.Annotations).To(HaveKeyWithValue(utils.RestartAuthorizedAtAnnotationName, "2026-12-16T10:00:00Z"))
		Expect(updated.Annotations).ToNot(HaveKey(utils.ClusterRestartAnnotationName))

		// What we wrote has to authorize the restart the operator reported
		updated.Status.Conditions = cluster.Status.Conditions
		Expect(updated.IsRestartAuthorized()).To(BeTrue())
	})

	It("restarts the cluster instead of authorizing when forced", func(ctx SpecContext) {
		setup(newCluster(apiv1.RolloutApprovalBeforeRollout, metav1.ConditionTrue))

		Expect(restart(ctx, "cluster1", true)).To(Succeed())

		updated := get(ctx)
		Expect(updated.Annotations).To(HaveKey(utils.ClusterRestartAnnotationName))
		Expect(updated.Annotations).ToNot(HaveKey(utils.RestartAuthorizedAtAnnotationName))
	})

	It("refuses to force the restart of a single instance", func() {
		cmd := NewCmd()
		cmd.SetArgs([]string{"cluster1", "cluster1-1", "--force"})
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("only available when restarting a whole cluster")))
	})

	DescribeTable("restarts the cluster when there is nothing to authorize",
		func(ctx SpecContext, approval apiv1.RolloutApproval, status metav1.ConditionStatus) {
			setup(newCluster(approval, status))

			Expect(restart(ctx, "cluster1", false)).To(Succeed())

			updated := get(ctx)
			Expect(updated.Annotations).To(HaveKey(utils.ClusterRestartAnnotationName))
			Expect(updated.Annotations).ToNot(HaveKey(utils.RestartAuthorizedAtAnnotationName))
		},
		Entry("without approval", apiv1.RolloutApprovalNotRequired, metav1.ConditionStatus("")),
		Entry("without approval and a stale condition", apiv1.RolloutApprovalNotRequired, metav1.ConditionTrue),
		Entry("requiring approval and no condition", apiv1.RolloutApprovalBeforeRollout, metav1.ConditionStatus("")),
		Entry("requiring approval and nothing pending", apiv1.RolloutApprovalBeforeRollout, metav1.ConditionFalse),
	)
})
