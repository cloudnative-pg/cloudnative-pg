//go:build linux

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
	"syscall"

	"golang.org/x/sys/unix"
)

// controlTCPUserTimeout asks the kernel to close a TCP connection whose data
// stays unacknowledged for tcpUserTimeout, instead of retrying for the whole
// retransmission budget. It is best effort: the option only exists for TCP
// sockets, and a kernel that does not support it must not make the dial fail.
func controlTCPUserTimeout(network, _ string, rawConn syscall.RawConn) error {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil
	}

	return rawConn.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP,
			unix.TCP_USER_TIMEOUT, int(tcpUserTimeout.Milliseconds()))
	})
}
