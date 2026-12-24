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

import (
	"context"
	"strings"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"github.com/cloudnative-pg/machinery/pkg/stringset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/internal/webhook/guard"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/postgres"
)

// databaseLog is for logging in this package.
var databaseLog = log.WithName("database-resource").WithValues("version", "v1")

// SetupDatabaseWebhookWithManager registers the webhook for Database in the manager.
func SetupDatabaseWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &apiv1.Database{}).
		WithValidator(newBypassableValidator[*apiv1.Database](&DatabaseCustomValidator{})).
		WithDefaulter(&DatabaseCustomDefaulter{}).
		Complete()
}

// NewDatabaseAdmissionGuard creates a guard to protect a reconciliation loop.
func NewDatabaseAdmissionGuard() *guard.Admission[*apiv1.Database] {
	return &guard.Admission[*apiv1.Database]{
		Defaulter: &DatabaseCustomDefaulter{},
		Validator: newBypassableValidator[*apiv1.Database](&DatabaseCustomValidator{}),
	}
}

// NOTE: The 'path' attribute must follow a specific pattern and should not be modified directly here.
// Modifying the path for an invalid path can cause API server errors; failing to locate the webhook.
//
// +kubebuilder:webhook:webhookVersions={v1},admissionReviewVersions={v1},path=/mutate-postgresql-cnpg-io-v1-database,mutating=true,failurePolicy=fail,groups=postgresql.cnpg.io,resources=databases,verbs=create;update,versions=v1,name=mdatabase.cnpg.io,sideEffects=None
// +kubebuilder:webhook:webhookVersions={v1},admissionReviewVersions={v1},verbs=create;update,path=/validate-postgresql-cnpg-io-v1-database,mutating=false,failurePolicy=fail,groups=postgresql.cnpg.io,resources=databases,versions=v1,name=vdatabase.cnpg.io,sideEffects=None

// DatabaseCustomDefaulter struct is responsible for setting default values on the custom resource of the
// Kind Database when those are created or updated.
type DatabaseCustomDefaulter struct{}

// Default implements webhook.CustomDefaulter so a webhook will be registered for the Kind Database.
func (d *DatabaseCustomDefaulter) Default(_ context.Context, database *apiv1.Database) error {
	databaseLog.Debug("Defaulting for database", "name", database.GetName(), "namespace", database.GetNamespace())

	// The Database kind currently has no defaults to apply.
	return nil
}

// DatabaseCustomValidator is responsible for validating the Database
// resource when it is created, updated, or deleted.
type DatabaseCustomValidator struct{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type Database .
func (v *DatabaseCustomValidator) ValidateCreate(
	_ context.Context, database *apiv1.Database,
) (admission.Warnings, error) {
	databaseLog.Info(
		"Validation for Database upon creation",
		"name", database.GetName(), "namespace", database.GetNamespace())

	allErrs := v.validate(database)
	allWarnings := v.getAdmissionWarnings(database)

	if len(allErrs) == 0 {
		return allWarnings, nil
	}

	return allWarnings, apierrors.NewInvalid(
		schema.GroupKind{Group: apiv1.SchemeGroupVersion.Group, Kind: "Database "},
		database.Name, allErrs)
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type Database .
func (v *DatabaseCustomValidator) ValidateUpdate(
	_ context.Context,
	oldDatabase *apiv1.Database, database *apiv1.Database,
) (admission.Warnings, error) {
	databaseLog.Info(
		"Validation for Database upon update",
		"name", database.GetName(), "namespace", database.GetNamespace())

	allErrs := append(
		v.validate(database),
		v.validateDatabaseChanges(database, oldDatabase)...,
	)
	allWarnings := v.getAdmissionWarnings(database)

	if len(allErrs) == 0 {
		return allWarnings, nil
	}

	return allWarnings, apierrors.NewInvalid(
		schema.GroupKind{Group: "database.cnpg.io", Kind: "Database "},
		database.Name, allErrs)
}

func (v *DatabaseCustomValidator) validateDatabaseChanges(_ *apiv1.Database, _ *apiv1.Database) field.ErrorList {
	return nil
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type Database .
func (v *DatabaseCustomValidator) ValidateDelete(
	_ context.Context, database *apiv1.Database,
) (admission.Warnings, error) {
	databaseLog.Info(
		"Validation for Database upon deletion",
		"name", database.GetName(), "namespace", database.GetNamespace())

	// TODO(user): fill in your validation logic upon object deletion.

	return nil, nil
}

// validateDatabse groups the validation logic for databases returning a list of all encountered errors
func (v *DatabaseCustomValidator) validate(d *apiv1.Database) (allErrs field.ErrorList) {
	type validationFunc func(*apiv1.Database) field.ErrorList
	validations := []validationFunc{
		v.validateExtensions,
		v.validateSchemas,
		v.validateFDWs,
		v.validateForeignServers,
		v.validatePermissions,
		v.validateDatabaseSettings,
	}

	for _, validate := range validations {
		allErrs = append(allErrs, validate(d)...)
	}

	return allErrs
}

func (v *DatabaseCustomValidator) getAdmissionWarnings(_ *apiv1.Database) admission.Warnings {
	return nil
}

// validateExtensions validates the database extensions
func (v *DatabaseCustomValidator) validateExtensions(d *apiv1.Database) field.ErrorList {
	var result field.ErrorList

	extensionNames := stringset.New()
	for i, ext := range d.Spec.Extensions {
		name := ext.Name
		if extensionNames.Has(name) {
			result = append(
				result,
				field.Duplicate(
					field.NewPath("spec", "extensions").Index(i).Child("name"),
					name,
				),
			)
		}

		extensionNames.Put(name)
	}

	return result
}

// validateSchemas validates the database schemas
func (v *DatabaseCustomValidator) validateSchemas(d *apiv1.Database) field.ErrorList {
	var result field.ErrorList

	schemaNames := stringset.New()
	for i, schemaSpec := range d.Spec.Schemas {
		itemPath := field.NewPath("spec", "schemas").Index(i)

		name := schemaSpec.Name
		if schemaNames.Has(name) {
			result = append(result, field.Duplicate(itemPath.Child("name"), name))
		}

		schemaNames.Put(name)

		if schemaSpec.Permissions != nil {
			permissionsPath := itemPath.Child("permissions")
			result = append(result, validateUsageNames(permissionsPath.Child("usage"), schemaSpec.Permissions.Usage)...)
			result = append(result, validateUsageNames(permissionsPath.Child("create"), schemaSpec.Permissions.Create)...)
		}
	}

	return result
}

// validatePermissions validates the database-level permissions.
//
// The `all` list is a shortcut for the three individual privileges, so it is
// expanded before checking: for each privilege, a role can appear only once,
// either granted or revoked. Repeating the same entry is most likely a mistake
// in the specification, so it is rejected too.
func (v *DatabaseCustomValidator) validatePermissions(d *apiv1.Database) field.ErrorList {
	if d.Spec.Permissions == nil {
		return nil
	}

	permissions := d.Spec.Permissions
	basePath := field.NewPath("spec", "permissions")

	privileges := []struct {
		field   string
		entries []apiv1.UsageSpec
	}{
		{"connect", permissions.Connect},
		{"create", permissions.Create},
		{"temporary", permissions.Temporary},
	}

	var result field.ErrorList
	for _, privilege := range privileges {
		// the type requested for each role, once `all` has been expanded
		requested := make(map[string]apiv1.UsageSpecType)
		check := func(entryPath *field.Path, entry apiv1.UsageSpec) {
			entryType := entry.Type
			if entryType == "" {
				entryType = apiv1.GrantUsageSpecType
			}

			key := granteeKey(entry.Name)
			previous, found := requested[key]
			switch {
			case !found:
				requested[key] = entryType
			case previous != entryType:
				result = append(result, field.Invalid(
					entryPath.Child("name"),
					entry.Name,
					"the role is both granted and revoked the "+strings.ToUpper(privilege.field)+" privilege",
				))
			default:
				result = append(result, field.Duplicate(entryPath.Child("name"), entry.Name))
			}
		}

		for i, entry := range privilege.entries {
			check(basePath.Child(privilege.field).Index(i), entry)
		}
		for i, entry := range permissions.All {
			check(basePath.Child("all").Index(i), entry)
		}
	}

	return result
}

// validateDatabaseSettings validates the settings of the database
func (v *DatabaseCustomValidator) validateDatabaseSettings(d *apiv1.Database) field.ErrorList {
	return validateSettings(field.NewPath("spec", "settings"), d.Spec.Settings)
}

// validateSettings validates a list of default values of configuration
// parameters: every name must be a valid parameter name, must not be one of
// the parameters managed by the operator, and can appear only once.
//
// PostgreSQL compares the parameter names ignoring their case, and so does
// this validation. Whether a parameter exists and can be set this way depends
// on the PostgreSQL version and on the installed extensions, so that is
// checked by PostgreSQL when the setting is applied.
func validateSettings(settingsPath *field.Path, settings []apiv1.SettingSpec) field.ErrorList {
	var result field.ErrorList

	names := stringset.New()
	for i, setting := range settings {
		namePath := settingsPath.Index(i).Child("name")

		if !postgresParameterNameRegex.MatchString(setting.Name) {
			result = append(result, field.Invalid(
				namePath,
				setting.Name,
				"must be a valid PostgreSQL configuration parameter name "+
					"(a GUC name, optionally namespaced with a single dot)"))
			continue
		}

		name := strings.ToLower(setting.Name)
		if _, isFixed := postgres.FixedConfigurationParameters[name]; isFixed {
			result = append(result, field.Invalid(
				namePath,
				setting.Name,
				"Can't set fixed configuration parameter"))
			continue
		}

		if names.Has(name) {
			result = append(result, field.Duplicate(namePath, setting.Name))
		}
		names.Put(name)
	}

	return result
}

// validateFDWs validates the database Foreign Data Wrappers
// FDWs must be unique in .spec.fdws
func (v *DatabaseCustomValidator) validateFDWs(d *apiv1.Database) field.ErrorList {
	var result field.ErrorList
	nameSet := stringset.New()
	basePath := field.NewPath("spec", "fdws")
	for i, fdw := range d.Spec.FDWs {
		itemPath := basePath.Index(i)
		errs := validateNameOptionsUsages(itemPath, fdw.Name, fdw.Options, fdw.Usages, nameSet)
		result = append(result, errs...)
	}
	return result
}

// validateForeignServers validates foreign servers: uniqueness, options/usages duplicates,
// and that each referenced FDW exists.
func (v *DatabaseCustomValidator) validateForeignServers(d *apiv1.Database) field.ErrorList {
	basePath := field.NewPath("spec", "servers")

	fdwNames := stringset.New()
	for _, fdw := range d.Spec.FDWs {
		fdwNames.Put(fdw.Name)
	}

	nameSet := stringset.New()
	allErrs := make(field.ErrorList, 0, len(d.Spec.Servers))
	for i, server := range d.Spec.Servers {
		itemPath := basePath.Index(i)

		allErrs = append(allErrs, v.validateServerFDWReference(fdwNames, server, itemPath)...)

		allErrs = append(allErrs,
			validateNameOptionsUsages(itemPath, server.Name, server.Options, server.Usages, nameSet)...)
	}

	return allErrs
}

// validateServerFDWReference ensures the server references an existing FDW (and is non-empty).
func (v *DatabaseCustomValidator) validateServerFDWReference(
	fdwNames *stringset.Data,
	server apiv1.ServerSpec,
	itemPath *field.Path,
) field.ErrorList {
	if server.GetEnsure() == apiv1.EnsureAbsent || fdwNames.Has(server.FdwName) {
		return nil
	}

	return field.ErrorList{field.Invalid(
		itemPath.Child("fdw"),
		server.FdwName,
		"referenced fdw not defined in spec.fdws",
	)}
}

// validateNameOptionsUsages validates a single named object with options and usages, tracking duplicates.
func validateNameOptionsUsages(
	itemPath *field.Path,
	name string,
	options []apiv1.OptionSpec,
	usages []apiv1.UsageSpec,
	existingNames *stringset.Data,
) field.ErrorList {
	var errs field.ErrorList

	if existingNames.Has(name) {
		errs = append(errs, field.Duplicate(itemPath.Child("name"), name))
	}
	existingNames.Put(name)

	optionNames := stringset.New()
	for i, option := range options {
		if optionNames.Has(option.Name) {
			errs = append(errs, field.Duplicate(itemPath.Child("options").Index(i).Child("name"), option.Name))
		}
		optionNames.Put(option.Name)
	}

	errs = append(errs, validateUsageNames(itemPath.Child("usages"), usages)...)

	return errs
}

// validateUsageNames validates that no role name appears more than once within a usage list.
//
// Role names are emitted as quoted identifiers and are therefore
// case-sensitive, with one exception: every spelling of `public` resolves to
// the same PostgreSQL PUBLIC pseudo-role. Those are folded together, so a list
// naming both `public` and `PUBLIC` is reported as a duplicate instead of
// silently emitting two statements against the same grantee.
func validateUsageNames(usagesPath *field.Path, usages []apiv1.UsageSpec) field.ErrorList {
	var errs field.ErrorList

	usageNames := stringset.New()
	for i, usage := range usages {
		name := granteeKey(usage.Name)

		if usageNames.Has(name) {
			errs = append(errs, field.Duplicate(usagesPath.Index(i).Child("name"), usage.Name))
		}
		usageNames.Put(name)
	}

	return errs
}

// granteeKey returns the key that identifies a grantee: every spelling of
// `public` resolves to the same PostgreSQL PUBLIC pseudo-role
func granteeKey(name string) string {
	if strings.EqualFold(name, publicRole) {
		return publicRole
	}
	return name
}

// publicRole is the PostgreSQL PUBLIC pseudo-role, which the instance manager
// emits verbatim rather than as a quoted identifier when applying grants.
const publicRole = "PUBLIC"
