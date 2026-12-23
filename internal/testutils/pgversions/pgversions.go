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

// Package pgversions contains the PostgreSQL versions that the unit tests use
// as fixtures, so that moving them to new releases only takes a change here.
// Tests about specific versions, such as behaviour that changes from a given
// major, keep their own literals.
package pgversions

import "fmt"

const (
	// CurrentMajor is the PostgreSQL major version that the unit tests use
	// when any supported version works
	CurrentMajor = 19

	// CurrentMinor is the minor version of CurrentImage
	CurrentMinor = 0

	// PreviousMajor is the major version before CurrentMajor, for the tests
	// about major upgrades and downgrades
	PreviousMajor = CurrentMajor - 1

	// PreviousMinor is the minor version of PreviousImage. It must be greater
	// than 0, so that PreviousOlderImage exists
	PreviousMinor = 7

	// PreviousOlderMinor is the minor version of PreviousOlderImage
	PreviousOlderMinor = PreviousMinor - 1
)

// Fail the build when PreviousMinor is 0, as a negative constant does not
// convert to uint
const _ = uint(PreviousOlderMinor)

var (
	// CurrentImage is a PostgreSQL image of CurrentMajor
	CurrentImage = ImageName(CurrentMajor, CurrentMinor)

	// PreviousImage is a PostgreSQL image of PreviousMajor
	PreviousImage = ImageName(PreviousMajor, PreviousMinor)

	// PreviousOlderImage is an older minor release of PreviousMajor than
	// PreviousImage, for the tests about minor updates
	PreviousOlderImage = ImageName(PreviousMajor, PreviousOlderMinor)

	// CurrentMajorImage is a PostgreSQL image of CurrentMajor tagged with the
	// major version only
	CurrentMajorImage = MajorImageName(CurrentMajor)

	// PreviousMajorImage is a PostgreSQL image of PreviousMajor tagged with
	// the major version only
	PreviousMajorImage = MajorImageName(PreviousMajor)
)

// ImageName returns the name of a PostgreSQL image with the given version
func ImageName(major, minor int) string {
	return fmt.Sprintf("postgres:%d.%d", major, minor)
}

// MajorImageName returns the name of a PostgreSQL image tagged with the given
// major version only
func MajorImageName(major int) string {
	return fmt.Sprintf("postgres:%d", major)
}
