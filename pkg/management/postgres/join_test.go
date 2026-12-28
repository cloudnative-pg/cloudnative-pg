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

package postgres

import (
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("the connection string of the clone made by join", func() {
	connInfo := buildJoinConnInfo("pg-rw", "pg-2")

	It("does not use the name of the instance, which synchronous_standby_names can list", func() {
		Expect(connInfo).To(ContainSubstring("application_name=pg-2-join "))
		Expect(connInfo).NotTo(ContainSubstring("application_name=pg-2 "))
	})

	It("uses the name fillBasebackupStats looks for", func() {
		applicationName := regexp.MustCompile(`application_name=(\S+)`).FindStringSubmatch(connInfo)
		Expect(applicationName).To(HaveLen(2))
		Expect(applicationName[1]).To(MatchRegexp(`-join$`))
	})

	It("keeps the other settings of the clone", func() {
		Expect(connInfo).To(ContainSubstring("host=pg-rw "))
		Expect(connInfo).To(ContainSubstring("dbname=postgres connect_timeout=5"))
		Expect(connInfo).To(ContainSubstring("options='-c wal_sender_timeout=0s'"))
	})
})
