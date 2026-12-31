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
	"fmt"

	"github.com/cloudnative-pg/machinery/pkg/fileutils"

	"github.com/cloudnative-pg/cloudnative-pg/pkg/specs"
)

type (
	executable = string
)

const (
	pgDump           executable = "pg_dump"
	pgRestore        executable = "pg_restore"
	postgresDatabase            = "postgres"
)

// dumpDirectory is a variable so that tests can point it at a temporary
// location.
var dumpDirectory = specs.PgDataPath + "/dumps"

func createDumpsDirectory() error {
	return fileutils.EnsureDirectoryExists(dumpDirectory)
}

func generateFileNameForDatabase(database string) string {
	return fmt.Sprintf("%s/%s.dump", dumpDirectory, database)
}

func cleanDumpDirectory() error {
	return fileutils.RemoveDirectoryContent(dumpDirectory)
}
