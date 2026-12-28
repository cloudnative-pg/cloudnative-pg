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

package v1

import "testing"

func TestPoolerGetAuthQueryNilPgBouncer(t *testing.T) {
	pooler := &Pooler{}
	if got := pooler.GetAuthQuery(); got != DefaultPgBouncerPoolerAuthQuery {
		t.Fatalf("expected default auth query %q, got %q", DefaultPgBouncerPoolerAuthQuery, got)
	}

	custom := "SELECT usename, passwd FROM pg_shadow WHERE usename=$1"
	pooler.Spec.PgBouncer = &PgBouncerSpec{AuthQuery: custom}
	if got := pooler.GetAuthQuery(); got != custom {
		t.Fatalf("expected custom auth query %q, got %q", custom, got)
	}
}
