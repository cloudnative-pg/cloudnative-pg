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

package restart

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/cloudnative-pg/cloudnative-pg/internal/cmd/plugin"
)

// NewCmd creates the new "reset" command
func NewCmd() *cobra.Command {
	var force bool

	restartCmd := &cobra.Command{
		Use:   "restart CLUSTER [INSTANCE]",
		Short: `Restart a cluster or a single instance in a cluster`,
		Long: `If only the cluster name is specified, the whole cluster will be restarted, 
rolling out new configurations if present.
If a specific instance is specified, only that instance will be restarted, 
in-place if it is a primary, deleting the pod if it is a replica.
If the cluster requires approval of the rollouts and a restart is pending,
the whole-cluster command authorizes the pending restart instead of restarting
the cluster, unless --force is used.`,
		Args:    cobra.RangeArgs(1, 2),
		GroupID: plugin.GroupIDCluster,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			clusterName := args[0]
			if len(args) == 1 {
				return restart(ctx, clusterName, force)
			}
			if force {
				return errors.New("the --force option is only available when restarting a whole cluster")
			}
			node := args[1]
			if _, err := strconv.Atoi(args[1]); err == nil {
				node = fmt.Sprintf("%s-%s", clusterName, node)
			}
			return instanceRestart(ctx, clusterName, node)
		},
	}

	restartCmd.Flags().BoolVar(
		&force,
		"force",
		false,
		`restart the whole cluster even if the cluster requires approval of the rollouts and a restart is pending,
instead of authorizing the pending restart`,
	)

	return restartCmd
}
