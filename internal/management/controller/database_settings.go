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

package controller

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/jackc/pgx/v5"
	"github.com/lib/pq"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
)

// listSettings are the parameters that can be set on a database and whose
// value is a list that PostgreSQL stores quoting each element. Given as a
// single string, such a value would be stored as a list of one element, so
// it is split here and every element is passed on its own.
//
// The value tells whether the elements are identifiers, which PostgreSQL
// folds to lower case unless they are quoted.
//
// Extensions can't define parameters of this kind, so the list only changes
// with a new PostgreSQL version.
var listSettings = map[string]bool{
	"search_path":               true,
	"local_preload_libraries":   false,
	"session_preload_libraries": false,
	"output_plugin_libraries":   false,
	// rejected by the webhook, whose validation can be disabled
	"temp_tablespaces": true,
}

// splitSettingList splits the value of a list parameter into its elements.
// The elements are separated by commas, and the white space around them is
// not significant. An element enclosed in double quotes is taken as it is,
// with `""` standing for a double quote. Empty elements are dropped.
func splitSettingList(value string, identifiers bool) []string {
	var result []string

	rest := value
	for {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return result
		}

		var element string
		if rest[0] == '"' {
			var quoted strings.Builder
			rest = rest[1:]
			for {
				before, after, found := strings.Cut(rest, `"`)
				quoted.WriteString(before)
				rest = after
				if !found || !strings.HasPrefix(rest, `"`) {
					break
				}
				quoted.WriteByte('"')
				rest = rest[1:]
			}
			element = quoted.String()
			_, rest, _ = strings.Cut(rest, ",")
		} else {
			element, rest, _ = strings.Cut(rest, ",")
			element = strings.TrimSpace(element)
			if identifiers {
				element = strings.Map(asciiToLower, element)
			}
		}

		if element != "" {
			result = append(result, element)
		}
	}
}

// asciiToLower folds an ASCII letter to lower case and leaves every other
// character untouched, as PostgreSQL does with the identifiers of a database
// using a multi-byte encoding
func asciiToLower(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}

// databaseSetting is a setting of a database as PostgreSQL stores it
type databaseSetting struct {
	name  string
	value string
}

// sameSettingValue tells whether the requested value of a parameter is the
// one that is currently set on the database. Lists are compared element by
// element, as PostgreSQL stores them in its own format.
func sameSettingValue(name, requested, current string) bool {
	identifiers, isList := listSettings[strings.ToLower(name)]
	if !isList {
		return requested == current
	}

	elements := splitSettingList(requested, identifiers)
	if len(elements) == 0 {
		// A list of one empty element is not the empty list
		return current == ""
	}

	return slices.Equal(elements, splitSettingList(current, identifiers))
}

// settingValueSQL returns the value of a setting as it has to be written in
// an `ALTER DATABASE ... SET` statement. It is empty for an empty list, which
// can't be written as a value.
func settingValueSQL(setting apiv1.SettingSpec) string {
	identifiers, isList := listSettings[strings.ToLower(setting.Name)]
	if !isList {
		return pq.QuoteLiteral(setting.Value)
	}

	elements := splitSettingList(setting.Value, identifiers)
	for i := range elements {
		elements[i] = pq.QuoteLiteral(elements[i])
	}
	return strings.Join(elements, ", ")
}

// planDatabaseSetting compares a setting with the ones currently set on the
// database, which are indexed by their lower case name, and returns the
// statement that is needed to apply it. The statement is empty when the
// database already matches.
func planDatabaseSetting(
	databaseName string,
	setting apiv1.SettingSpec,
	current map[string]databaseSetting,
) string {
	currentSetting, isSet := current[strings.ToLower(setting.Name)]

	// PostgreSQL finds a parameter it doesn't know, such as the one of an
	// extension that is not loaded, only by the exact name it stored
	name := setting.Name
	if isSet {
		name = currentSetting.name
	}

	database := pgx.Identifier{databaseName}.Sanitize()
	parameter := pgx.Identifier(strings.Split(name, ".")).Sanitize()

	switch {
	case setting.Ensure == apiv1.EnsureAbsent:
		if !isSet {
			return ""
		}
		return fmt.Sprintf("ALTER DATABASE %s RESET %s", database, parameter)

	case isSet && sameSettingValue(setting.Name, setting.Value, currentSetting.value):
		return ""

	default:
		value := settingValueSQL(setting)
		if value == "" {
			// PostgreSQL would store '' as a list of one empty element: for
			// the preload libraries that is a file it can't load, and every
			// connection to the database would be refused. Only PostgreSQL 19
			// has a syntax for the empty list, so the empty value is set in
			// the transaction and the database takes it from there.
			block := fmt.Sprintf(
				"BEGIN PERFORM pg_catalog.set_config(%s, '', true); ALTER DATABASE %s SET %s FROM CURRENT; END",
				pq.QuoteLiteral(name),
				database,
				parameter,
			)
			return "DO " + pq.QuoteLiteral(block)
		}
		return fmt.Sprintf("ALTER DATABASE %s SET %s TO %s", database, parameter, value)
	}
}

// getDatabaseSettings reads the settings of the database that apply to every
// role, indexed by their lower case name
func getDatabaseSettings(
	ctx context.Context,
	db *sql.DB,
	databaseName string,
) (map[string]databaseSetting, error) {
	rows, err := db.QueryContext(
		ctx,
		`SELECT pg_catalog.unnest(s.setconfig)
		FROM pg_catalog.pg_db_role_setting s
		JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
		WHERE d.datname = $1 AND s.setrole = 0`,
		databaseName,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = rows.Close()
	}()

	settings := make(map[string]databaseSetting)
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			return nil, err
		}

		// Each entry is `name=value`, and a name can't contain `=`
		name, value, _ := strings.Cut(entry, "=")
		settings[strings.ToLower(name)] = databaseSetting{name: name, value: value}
	}

	return settings, rows.Err()
}

// reconcileDatabaseSettings makes the settings of the database match the
// requested ones and returns the outcome of each entry. The entries are
// independent: one failing doesn't prevent the others from being applied.
func reconcileDatabaseSettings(
	ctx context.Context,
	db *sql.DB,
	obj *apiv1.Database,
) []apiv1.DatabaseObjectStatus {
	if len(obj.Spec.Settings) == 0 {
		return nil
	}

	databaseName := obj.Spec.Name

	current, readErr := getDatabaseSettings(ctx, db, databaseName)
	if readErr != nil {
		readErr = fmt.Errorf("while reading the settings of database %q: %w", databaseName, readErr)
	}

	contextLogger := log.FromContext(ctx)
	if readErr != nil {
		// Every entry fails for this reason, so it is logged only once
		contextLogger.Error(
			readErr,
			"while reading the settings of the database",
			"database", databaseName,
		)
	}

	statuses := make([]apiv1.DatabaseObjectStatus, 0, len(obj.Spec.Settings))
	for _, setting := range obj.Spec.Settings {
		err := readErr
		if err == nil {
			if statement := planDatabaseSetting(databaseName, setting, current); statement != "" {
				if _, err = db.ExecContext(ctx, statement); err == nil {
					contextLogger.Info(
						"applied database setting",
						"database", databaseName,
						"setting", setting.Name,
						"ensure", setting.Ensure,
					)
				} else {
					contextLogger.Error(
						err,
						"while applying the database setting",
						"database", databaseName,
						"setting", setting.Name,
						"ensure", setting.Ensure,
					)
				}
			}
		}

		status := apiv1.DatabaseObjectStatus{
			Name:    setting.Name,
			Applied: err == nil,
		}
		if err != nil {
			status.Message = err.Error()
		}
		statuses = append(statuses, status)
	}

	return statuses
}
