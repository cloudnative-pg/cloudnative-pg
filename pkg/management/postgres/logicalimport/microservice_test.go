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

package logicalimport

import (
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
)

var _ = Describe("dumps directory creation", func() {
	var cluster *apiv1.Cluster

	BeforeEach(func() {
		dumpsPath := filepath.Join(GinkgoT().TempDir(), "dumps")
		Expect(os.WriteFile(dumpsPath, []byte("not a directory"), 0o600)).To(Succeed())

		originalDumpDirectory := dumpDirectory
		dumpDirectory = dumpsPath
		DeferCleanup(func() {
			dumpDirectory = originalDumpDirectory
		})

		cluster = &apiv1.Cluster{
			Spec: apiv1.ClusterSpec{
				Bootstrap: &apiv1.BootstrapConfiguration{
					InitDB: &apiv1.BootstrapInitDB{
						Import: &apiv1.Import{
							Databases: []string{"app"},
						},
					},
				},
			},
		}
	})

	It("returns the error from the microservice import", func(ctx SpecContext) {
		Expect(Microservice(ctx, cluster, nil, nil)).To(MatchError(fs.ErrInvalid))
	})

	It("returns the error from the monolith import", func(ctx SpecContext) {
		Expect(Monolith(ctx, cluster, nil, nil)).To(MatchError(fs.ErrInvalid))
	})
})
