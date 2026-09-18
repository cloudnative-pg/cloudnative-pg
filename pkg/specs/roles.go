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

package specs

import (
	"slices"

	"github.com/cloudnative-pg/machinery/pkg/stringset"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	"github.com/cloudnative-pg/cloudnative-pg/pkg/utils"
)

// RoleOptions are the information needed to create the Role object
// with the permissions used by the CNPG instance manager
type RoleOptions struct {
	// Cluster is the cluster that should be used to generate
	// the permissions
	Cluster *apiv1.Cluster

	// BackupOrigin is the backup object that is being used to restore
	// this cluster, if any.
	BackupOrigin *apiv1.Backup

	// Roles is the list of PostgreSQL roles. It is used to grant
	// the instance manager permissions to read the secrets that
	// contain the roles' password.
	Roles []apiv1.DatabaseRole

	// ReadAccessToSecretsAndConfigMaps grants the instance manager read
	// access to the Secrets and ConfigMaps of the cluster through the API
	// server. The Pods created by previous versions of the operator read them
	// from there, instead of from the bundles, and need it until they are
	// replaced.
	ReadAccessToSecretsAndConfigMaps bool
}

// CreateRole create a role with the permissions needed by the instance manager
func CreateRole(opts RoleOptions) rbacv1.Role {
	rules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"clusters",
			},
			Verbs: []string{
				"get",
				"list",
				"watch",
			},
			ResourceNames: []string{
				opts.Cluster.Name,
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"clusters/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
				"watch",
			},
			ResourceNames: []string{
				opts.Cluster.Name,
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"backups",
			},
			Verbs: []string{
				"list",
				"get",
				"delete",
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"backups/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
			},
		},
		{
			APIGroups: []string{
				"",
			},
			Resources: []string{
				"events",
			},
			Verbs: []string{
				"create",
				"patch",
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"databases",
			},
			Verbs: []string{
				"get",
				"update",
				"list",
				"watch",
			},
			ResourceNames: []string{},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"databases/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"publications",
			},
			Verbs: []string{
				"get",
				"update",
				"list",
				"watch",
			},
			ResourceNames: []string{},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"publications/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"subscriptions",
			},
			Verbs: []string{
				"get",
				"update",
				"list",
				"watch",
			},
			ResourceNames: []string{},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"subscriptions/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
			},
		},
		{
			APIGroups: []string{
				"coordination.k8s.io",
			},
			Resources: []string{
				"leases",
			},
			Verbs: []string{
				"get",
				"update",
			},
			ResourceNames: []string{
				opts.Cluster.Name,
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"failoverquorums",
			},
			Verbs: []string{
				"get",
				"list",
				"watch",
			},
			ResourceNames: []string{
				opts.Cluster.Name,
			},
		},
		{
			APIGroups: []string{
				apiv1.SchemeGroupVersion.Group,
			},
			Resources: []string{
				"failoverquorums/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
				"watch",
			},
			ResourceNames: []string{
				opts.Cluster.Name,
			},
		},
		{
			APIGroups: []string{
				"postgresql.cnpg.io",
			},
			Resources: []string{
				"databaseroles",
			},
			Verbs: []string{
				"get",
				"update",
				"list",
				"watch",
			},
			ResourceNames: []string{},
		},
		{
			APIGroups: []string{
				"postgresql.cnpg.io",
			},
			Resources: []string{
				"databaseroles/status",
			},
			Verbs: []string{
				"get",
				"patch",
				"update",
			},
		},
	}

	if opts.ReadAccessToSecretsAndConfigMaps {
		rules = append(getSecretsAndConfigMapsReadRules(opts), rules...)
	}

	return rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: opts.Cluster.Namespace,
			Name:      opts.Cluster.Name,
			Labels: map[string]string{
				utils.KubernetesAppManagedByLabelName: utils.ManagerName,
			},
		},
		Rules: rules,
	}
}

// GetInvolvedSecretNames returns the deduplicated, sorted list of Secret
// names referenced by the Cluster (directly, or through the backup origin
// and CRD roles carried in opts) that the instance manager needs access to.
func GetInvolvedSecretNames(opts RoleOptions) []string {
	involvedSecretNames := []string{
		opts.Cluster.GetReplicationSecretName(),
		opts.Cluster.GetClientCASecretName(),
		opts.Cluster.GetServerCASecretName(),
		opts.Cluster.GetServerTLSSecretName(),
		opts.Cluster.GetApplicationSecretName(),
		opts.Cluster.GetSuperuserSecretName(),
		opts.Cluster.GetLDAPSecretName(),
	}

	if bootstrap := opts.Cluster.Spec.Bootstrap; bootstrap != nil && bootstrap.Recovery != nil &&
		bootstrap.Recovery.Backup != nil && bootstrap.Recovery.Backup.EndpointCA != nil {
		involvedSecretNames = append(involvedSecretNames, bootstrap.Recovery.Backup.EndpointCA.Name)
	}

	involvedSecretNames = append(involvedSecretNames, backupSecrets(opts.Cluster, opts.BackupOrigin)...)
	involvedSecretNames = append(involvedSecretNames, externalClusterSecrets(opts.Cluster)...)
	involvedSecretNames = append(involvedSecretNames, managedRolesSecrets(opts.Cluster)...)
	involvedSecretNames = append(involvedSecretNames, customResourceRolesSecrets(opts.Roles)...)

	return cleanupResourceList(involvedSecretNames)
}

// getSecretsAndConfigMapsReadRules returns the rules granting the read access
// to the Secrets and ConfigMaps of the cluster that the Pods of the previous
// versions of the operator need
func getSecretsAndConfigMapsReadRules(opts RoleOptions) []rbacv1.PolicyRule {
	configMapNames := []string{opts.Cluster.Name}
	secretNames := GetInvolvedSecretNames(opts)

	if monitoring := opts.Cluster.Spec.Monitoring; monitoring != nil {
		for _, configMap := range monitoring.CustomQueriesConfigMap {
			configMapNames = append(configMapNames, configMap.Name)
		}
		for _, secret := range monitoring.CustomQueriesSecret {
			secretNames = append(secretNames, secret.Name)
		}
	}

	return []rbacv1.PolicyRule{
		{
			APIGroups:     []string{""},
			Resources:     []string{"configmaps"},
			Verbs:         []string{"get", "watch"},
			ResourceNames: cleanupResourceList(configMapNames),
		},
		{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			Verbs:         []string{"get", "watch"},
			ResourceNames: cleanupResourceList(secretNames),
		},
	}
}

// cleanupResourceList returns a new list with the same elements as resourceList, where
// the empty and duplicate entries have been removed
func cleanupResourceList(resourceList []string) []string {
	result := stringset.From(resourceList).ToSortedList()
	return slices.DeleteFunc(result, func(s string) bool {
		return len(s) == 0
	})
}

func externalClusterSecrets(cluster *apiv1.Cluster) []string {
	var result []string

	for _, server := range cluster.Spec.ExternalClusters {
		if server.SSLCert != nil {
			result = append(result,
				server.SSLCert.Name)
		}
		if server.SSLRootCert != nil {
			result = append(result,
				server.SSLRootCert.Name)
		}
		if server.SSLKey != nil {
			result = append(result,
				server.SSLKey.Name)
		}
		if server.Password != nil {
			result = append(result,
				server.Password.Name)
		}
		if barmanObjStore := server.BarmanObjectStore; barmanObjStore != nil {
			result = append(result, barmanObjStore.SecretNames()...)
			if barmanObjStore.EndpointCA != nil {
				result = append(result, barmanObjStore.EndpointCA.Name)
			}
		}
	}

	return result
}

func backupSecrets(cluster *apiv1.Cluster, backupOrigin *apiv1.Backup) []string {
	var result []string

	// Secrets needed to access S3 and Azure
	if cluster.Spec.Backup != nil && cluster.Spec.Backup.BarmanObjectStore != nil {
		result = append(result, cluster.Spec.Backup.BarmanObjectStore.SecretNames()...)
	}

	// Secrets needed by Barman, if set
	if cluster.Spec.Backup.IsBarmanEndpointCASet() {
		result = append(
			result,
			cluster.Spec.Backup.BarmanObjectStore.EndpointCA.Name)
	}

	if backupOrigin != nil {
		result = append(result, backupOrigin.Status.SecretNames()...)
		if backupOrigin.Status.EndpointCA != nil {
			result = append(result, backupOrigin.Status.EndpointCA.Name)
		}
	}

	return result
}

func managedRolesSecrets(cluster *apiv1.Cluster) []string {
	if cluster.Spec.Managed == nil {
		return nil
	}
	managedRoles := cluster.Spec.Managed.Roles
	if len(managedRoles) == 0 {
		return nil
	}
	secretNames := make([]string, 0, len(managedRoles))
	for _, role := range managedRoles {
		if role.DisablePassword || role.PasswordSecret == nil {
			continue
		}
		secretName := role.PasswordSecret.Name
		if secretName != "" {
			secretNames = append(secretNames, secretName)
		}
	}

	return secretNames
}

func customResourceRolesSecrets(roles []apiv1.DatabaseRole) []string {
	result := make([]string, 0, len(roles))

	for i := range roles {
		if secretName := crdRoleSecretName(&roles[i]); secretName != "" {
			result = append(result, secretName)
		}
	}

	return result
}

// crdRoleSecretName returns the Secret the instance manager must read to apply
// the password of a DatabaseRole, be it supplied through `passwordSecret` or
// generated by the operator. Without it in the RBAC rule the instance manager
// cannot even create the role, since it cannot read the password to give it.
func crdRoleSecretName(role *apiv1.DatabaseRole) string {
	if role.Spec.DisablePassword {
		return ""
	}
	return role.GetPasswordSecretName()
}
