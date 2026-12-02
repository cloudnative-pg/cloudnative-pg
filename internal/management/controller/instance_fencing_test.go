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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/management/postgres"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("lifting the fence of an instance", func() {
	// After lifting the fence nothing else may trigger the instance reconciler:
	// the former primary of a switchover must still be reconciled again, so
	// that it is demoted instead of staying primary.
	It("asks to be reconciled again", func(ctx SpecContext) {
		pgInstance := postgres.NewInstance().WithPodName("cluster-example-1")
		pgInstance.PgData = GinkgoT().TempDir()
		pgInstance.SetFencing(true)
		defer pgInstance.ShutdownConnections()
		r := &InstanceReconciler{instance: pgInstance}
		cluster := &apiv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-example"},
			Spec:       apiv1.ClusterSpec{MaxStartDelay: 1},
		}

		// Nothing restarts PostgreSQL here: cancel the wait once the command is sent
		ctx2, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			defer GinkgoRecover()
			Eventually(r.instance.GetInstanceCommandChan()).WithTimeout(5 * time.Second).Should(Receive())
			cancel()
		}()

		result := r.reconcileFencing(ctx2, cluster)

		Expect(result).ToNot(BeNil())
		Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	})
})
