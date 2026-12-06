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

package common

import (
	"net"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("NewHTTPClient", func() {
	It("builds a dialer that detects a peer which disappeared", func() {
		dialer := newDialer(time.Second)

		Expect(dialer.KeepAliveConfig.Enable).To(BeTrue())
		Expect(dialer.KeepAliveConfig.Idle).To(BeNumerically(">", 0))
		Expect(dialer.KeepAliveConfig.Interval).To(BeNumerically(">", 0))
		Expect(dialer.KeepAliveConfig.Count).To(BeNumerically(">", 0))
		// On Linux this sets TCP_USER_TIMEOUT on every connection; the other
		// platforms use a no-op.
		Expect(dialer.Control).ToNot(BeNil())
	})

	It("builds a transport with non-zero timeouts", func() {
		client := NewHTTPClient(time.Second, time.Minute)

		transport, ok := client.Transport.(*http.Transport)
		Expect(ok).To(BeTrue())
		Expect(transport.TLSHandshakeTimeout).To(BeNumerically(">", 0))
	})

	It("returns an error instead of hanging when the peer never answers", func() {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			Expect(listener.Close()).ToNot(HaveOccurred())
		})

		// Accept the connection and never answer, like a Pod whose node vanished
		// without sending a reset.
		releasePeer := make(chan struct{})
		DeferCleanup(func() {
			close(releasePeer)
		})
		go func() {
			defer GinkgoRecover()
			connection, err := listener.Accept()
			Expect(err).ToNot(HaveOccurred())
			defer func() {
				_ = connection.Close()
			}()
			<-releasePeer
		}()

		client := NewHTTPClient(time.Second, 200*time.Millisecond)

		start := time.Now()
		response, err := client.Get("http://" + listener.Addr().String()) //nolint:gosec // local test listener
		if response != nil {
			Expect(response.Body.Close()).To(Succeed())
		}

		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", time.Second))
	})
})
