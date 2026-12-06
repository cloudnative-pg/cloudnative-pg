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
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/certs"
)

const (
	// tcpUserTimeout bounds how long written data may stay unacknowledged before
	// the kernel closes the connection. When the node of a primary disappears
	// without sending a TCP reset (power loss, network partition), a pooled
	// connection to it still looks open locally and a request written on it waits
	// for the whole TCP retransmission budget before failing. Such a request is
	// what delayed the failover in #12104. 5 s is the same bound CloudNativePG
	// uses by default for PostgreSQL standby connections
	// (CNPG_STANDBY_TCP_USER_TIMEOUT).
	tcpUserTimeout = 5 * time.Second

	// keepAlivePeriod is both the time an idle connection is kept before the first
	// keep-alive probe and the interval between probes. Together with
	// keepAliveProbes, it drops a connection to a peer that disappeared while the
	// connection was pooled, in about 20 s instead of the several minutes the OS
	// defaults allow.
	keepAlivePeriod = 5 * time.Second

	// keepAliveProbes is the number of unanswered keep-alive probes after which the
	// connection is considered dead.
	keepAliveProbes = 3

	// tlsHandshakeTimeout bounds the TLS handshake with an instance manager.
	tlsHandshakeTimeout = 5 * time.Second
)

// newDialer returns the dialer used by all the instance manager clients, with the
// settings that make a connection to a vanished peer fail in seconds rather than
// minutes.
func newDialer(connectionTimeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout: connectionTimeout,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     keepAlivePeriod,
			Interval: keepAlivePeriod,
			Count:    keepAliveProbes,
		},
		Control: controlTCPUserTimeout,
	}
}

// NewHTTPClient returns a client capable of executing HTTP methods both in HTTPS and HTTP depending on the passed
// context
func NewHTTPClient(connectionTimeout, requestTimeout time.Duration) *http.Client {
	dialer := newDialer(connectionTimeout)

	return &http.Client{
		Transport: &http.Transport{
			DialContext: dialer.DialContext,
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				tlsConfig, err := certs.GetTLSConfigFromContext(ctx)
				if err != nil {
					return nil, err
				}
				tlsDialer := tls.Dialer{
					NetDialer: dialer,
					Config:    tlsConfig,
				}
				return tlsDialer.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout: tlsHandshakeTimeout,
		},
		Timeout: requestTimeout,
	}
}
