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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("forgetPrimaryState", func() {
	It("resets what only makes sense while this instance manager runs a primary", func() {
		r := &InstanceReconciler{
			promotionRequested:       true,
			pendingFailoverQuorum:    &pendingFailoverQuorum{},
			syncStandbysEffective:    true,
			checkpointRequestedAtLSN: "0/1000000",
			extensionStatus:          map[string]bool{"pg_stat_statements": true},
			// Not about the primary role: must be kept
			secretVersions: map[string]string{"secret": "1"},
		}

		r.forgetPrimaryState()

		Expect(r.promotionRequested).To(BeFalse())
		Expect(r.pendingFailoverQuorum).To(BeNil())
		Expect(r.syncStandbysEffective).To(BeFalse())
		Expect(r.checkpointRequestedAtLSN).To(BeEmpty())
		Expect(r.extensionStatus).To(BeEmpty())
		Expect(r.secretVersions).To(HaveKeyWithValue("secret", "1"))
	})
})
