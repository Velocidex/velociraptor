/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/
package hunts

import (
	"context"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/services/hunt_manager"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type HuntEstimateFunctionArg struct {
	IncludeLabels []string          `vfilter:"optional,field=include_labels,doc=If specified only include these labels"`
	ExcludeLabels []string          `vfilter:"optional,field=exclude_labels,doc=If specified exclude these labels"`
	OS            string            `vfilter:"optional,field=os,doc=If specified target this OS"`
	HostnameRegex string            `vfilter:"optional,field=hostname_regex,doc=If specified only include clients with a hostname or FQDN that matches this regex"`
	Metadata      *ordereddict.Dict `vfilter:"optional,field=metadata,doc=If specified only include clients whose metadata matches each key's regex (or every regex in a list)"`
	LastActive    uint64            `vfilter:"optional,field=last_active,doc=If specified only count clients seen within this many seconds"`
}

// HuntEstimateFunction counts the clients a hunt with these targeting
// arguments (the same ones hunt() takes) would schedule on now, as
// the GUI's estimate does.
type HuntEstimateFunction struct{}

func (self *HuntEstimateFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	err := vql_subsystem.CheckAccess(scope, acls.READ_RESULTS)
	if err != nil {
		scope.Log("hunt_estimate: %v", err)
		return vfilter.Null{}
	}

	arg := &HuntEstimateFunctionArg{}
	err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("hunt_estimate: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("hunt_estimate: Command can only run on the server")
		return vfilter.Null{}
	}

	condition, err := huntCondition(arg.IncludeLabels, arg.ExcludeLabels,
		arg.OS, arg.HostnameRegex, arg.Metadata)
	if err != nil {
		scope.Log("hunt_estimate: %v", err)
		return vfilter.Null{}
	}

	total, err := hunt_manager.EstimateHuntClients(
		ctx, config_obj, condition, arg.LastActive)
	if err != nil {
		scope.Log("hunt_estimate: %v", err)
		return vfilter.Null{}
	}
	return total
}

func (self HuntEstimateFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:    "hunt_estimate",
		Doc:     "Count the clients a hunt with these conditions would schedule on.",
		ArgType: type_map.AddType(scope, &HuntEstimateFunctionArg{}),
		Metadata: vql_subsystem.VQLMetadata().
			ExecutionContext(vql_subsystem.MasterExecutionContext).
			Permissions(acls.READ_RESULTS).Build(),
	}
}

func init() {
	vql_subsystem.RegisterFunction(&HuntEstimateFunction{})
}
