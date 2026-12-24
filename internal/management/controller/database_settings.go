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
	"strings"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/jackc/pgx/v5"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
)

// databaseSetting is a setting of a database as PostgreSQL stores it
type databaseSetting struct {
	name  string
	value string
}

// applyDatabaseSetting makes the database match a setting, given the ones
// currently set on it, which are indexed by their lower case name. It tells
// whether the database had to be changed.
func applyDatabaseSetting(
	ctx context.Context,
	db *sql.DB,
	databaseName string,
	setting apiv1.SettingSpec,
	current map[string]databaseSetting,
) (bool, error) {
	currentSetting, isSet := current[strings.ToLower(setting.Name)]

	// PostgreSQL finds a parameter it doesn't know, such as the one of an
	// extension that is not loaded, only by the exact name it stored
	name := setting.Name
	if isSet {
		name = currentSetting.name
	}

	database := pgx.Identifier{databaseName}.Sanitize()
	parameter := pgx.Identifier(strings.Split(name, ".")).Sanitize()

	if setting.Ensure == apiv1.EnsureAbsent {
		if !isSet {
			return false, nil
		}

		_, err := db.ExecContext(ctx, fmt.Sprintf("ALTER DATABASE %s RESET %s", database, parameter))
		return err == nil, err
	}

	return setDatabaseSetting(ctx, db, name, setting.Value, database, parameter, currentSetting, isSet)
}

// setDatabaseSetting sets the default value of a parameter in the database,
// unless it is already the one stored. The value is parsed by PostgreSQL, as
// the setting of the parameter in a transaction, and then stored as it is
// there with `FROM CURRENT`. In this way PostgreSQL validates the value, splits
// the lists and tells the form in which the value is stored, which is the one
// to compare with the current setting. The statement `SET ... TO` can't be used
// as it stores a list given as a single string as a list of one element, and
// the empty list can't be written with it before PostgreSQL 19.
func setDatabaseSetting(
	ctx context.Context,
	db *sql.DB,
	name string,
	value string,
	database string,
	parameter string,
	currentSetting databaseSetting,
	isSet bool,
) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var stored string
	if err := tx.QueryRowContext(
		ctx,
		"SELECT pg_catalog.set_config($1, $2, true)",
		name,
		value,
	).Scan(&stored); err != nil {
		return false, err
	}

	if isSet && stored == currentSetting.value {
		return false, nil
	}

	if _, err := tx.ExecContext(
		ctx,
		fmt.Sprintf("ALTER DATABASE %s SET %s FROM CURRENT", database, parameter),
	); err != nil {
		return false, err
	}

	return true, tx.Commit()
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

	contextLogger := log.FromContext(ctx)

	current, err := getDatabaseSettings(ctx, db, databaseName)
	if err != nil {
		// Every entry fails for this reason, so it is logged only once
		err = fmt.Errorf("while reading the settings of database %q: %w", databaseName, err)
		contextLogger.Error(
			err,
			"while reading the settings of the database",
			"database", databaseName,
		)

		return failedSettingStatuses(obj.Spec.Settings, err)
	}

	statuses := make([]apiv1.DatabaseObjectStatus, 0, len(obj.Spec.Settings))
	for _, setting := range obj.Spec.Settings {
		changed, err := applyDatabaseSetting(ctx, db, databaseName, setting, current)

		status := apiv1.DatabaseObjectStatus{
			Name:    setting.Name,
			Applied: err == nil,
		}

		switch {
		case err != nil:
			status.Message = err.Error()
			contextLogger.Error(
				err,
				"while applying the database setting",
				"database", databaseName,
				"setting", setting.Name,
				"ensure", setting.Ensure,
			)

		case changed:
			contextLogger.Info(
				"applied database setting",
				"database", databaseName,
				"setting", setting.Name,
				"ensure", setting.Ensure,
			)
		}

		statuses = append(statuses, status)
	}

	return statuses
}

// failedSettingStatuses reports every setting as not applied because of the
// given error
func failedSettingStatuses(settings []apiv1.SettingSpec, err error) []apiv1.DatabaseObjectStatus {
	statuses := make([]apiv1.DatabaseObjectStatus, 0, len(settings))
	for _, setting := range settings {
		statuses = append(statuses, apiv1.DatabaseObjectStatus{
			Name:    setting.Name,
			Applied: false,
			Message: err.Error(),
		})
	}

	return statuses
}
