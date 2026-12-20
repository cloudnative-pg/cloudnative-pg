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

package ledger

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ledger", func() {
	const log = `starting writers
ACK pg-1 1 1000000000
ACK pg-1 2 2000000000
psql: error: connection timed out
ACK pg-2 1 5000000000
ACK pg-2 2 6000000000
`

	It("parses the acknowledged writes and ignores other lines", func() {
		acks, err := ParseAcks(log)
		Expect(err).ToNot(HaveOccurred())
		Expect(acks).To(HaveLen(4))
		Expect(acks[0].Key).To(Equal(Key{Writer: "pg-1", Seq: 1}))
		Expect(acks[0].At).To(Equal(time.Unix(1, 0)))
		Expect(acks[3].Key).To(Equal(Key{Writer: "pg-2", Seq: 2}))
	})

	It("rejects malformed acknowledgements", func() {
		_, err := ParseAcks("ACK pg-1 1\n")
		Expect(err).To(HaveOccurred())
		_, err = ParseAcks("ACK pg-1 one 1000\n")
		Expect(err).To(HaveOccurred())
		_, err = ParseAcks("ACK pg-1 1 later\n")
		Expect(err).To(HaveOccurred())
	})

	It("parses the rows printed by psql", func() {
		rows, err := ParseRows("pg-1|1\npg-2|7\n\n")
		Expect(err).ToNot(HaveOccurred())
		Expect(rows).To(HaveLen(2))
		Expect(rows).To(HaveKey(Key{Writer: "pg-2", Seq: 7}))

		_, err = ParseRows("pg-1 1\n")
		Expect(err).To(HaveOccurred())
		_, err = ParseRows("pg-1|x\n")
		Expect(err).To(HaveOccurred())
	})

	It("finds a clean hand-over", func() {
		acks, err := ParseAcks(log)
		Expect(err).ToNot(HaveOccurred())

		h, err := FindHandover(acks, "pg-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(h.LastOld.Key).To(Equal(Key{Writer: "pg-1", Seq: 2}))
		Expect(h.Failover()).To(BeTrue())
		Expect(h.FirstNew.Key).To(Equal(Key{Writer: "pg-2", Seq: 1}))
		Expect(h.Margin()).To(Equal(3 * time.Second))
	})

	It("reports two primaries as a margin that is not positive", func() {
		acks, err := ParseAcks(log + "ACK pg-1 3 5500000000\n")
		Expect(err).ToNot(HaveOccurred())

		h, err := FindHandover(acks, "pg-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(h.LastOld.Key).To(Equal(Key{Writer: "pg-1", Seq: 3}))
		Expect(h.Margin()).To(BeNumerically("<=", 0))
	})

	It("reports no failover when only the old primary acknowledged writes", func() {
		acks, err := ParseAcks(log)
		Expect(err).ToNot(HaveOccurred())

		h, err := FindHandover(acks[:2], "pg-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(h.Failover()).To(BeFalse())
		Expect(h.FirstNew).To(BeNil())
		Expect(h.LastOld.Key).To(Equal(Key{Writer: "pg-1", Seq: 2}))
		Expect(h.Margin()).To(BeZero())
	})

	It("needs a write acknowledged by the old primary", func() {
		acks, err := ParseAcks(log)
		Expect(err).ToNot(HaveOccurred())

		_, err = FindHandover(acks, "pg-3")
		Expect(err).To(MatchError(ContainSubstring("old primary")))
	})

	It("lists the acknowledged writes missing from the rows", func() {
		acks, err := ParseAcks(log)
		Expect(err).ToNot(HaveOccurred())

		rows := map[Key]struct{}{
			{Writer: "pg-1", Seq: 1}: {},
			{Writer: "pg-2", Seq: 1}: {},
			{Writer: "pg-2", Seq: 2}: {},
			{Writer: "pg-3", Seq: 9}: {},
		}
		Expect(Missing(acks, rows)).To(ConsistOf(Key{Writer: "pg-1", Seq: 2}))
	})
})
