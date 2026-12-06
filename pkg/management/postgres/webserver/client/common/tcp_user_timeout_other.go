//go:build !linux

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

import "syscall"

// controlTCPUserTimeout is a no-op where TCP_USER_TIMEOUT is not available: the
// keep-alive settings of the dialer still detect a peer that disappeared.
func controlTCPUserTimeout(_, _ string, _ syscall.RawConn) error {
	return nil
}
