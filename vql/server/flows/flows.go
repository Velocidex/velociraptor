package flows

import (
	"context"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type FlowsPluginArgs struct {
	ClientId string `vfilter:"required,field=client_id"`
	FlowId   string `vfilter:"optional,field=flow_id"`
	Summary  bool   `vfilter:"optional,field=summary,doc=If specified we fetch just the basic summary of the flow. This is a bit faster."`
}

// FlowsListArgs are flows()'s arguments: FlowsPluginArgs, and paging
// through a client's flows.
type FlowsListArgs struct {
	ClientId string `vfilter:"required,field=client_id"`
	FlowId   string `vfilter:"optional,field=flow_id"`
	Summary  bool   `vfilter:"optional,field=summary,doc=If specified we fetch just the basic summary of the flow. This is a bit faster."`

	StartRow    int64 `vfilter:"optional,field=start_row,doc=Skip this many flows"`
	Count       int64 `vfilter:"optional,field=count,doc=Return at most this many flows"`
	NewestFirst bool  `vfilter:"optional,field=newest_first,doc=List the newest flows first, as the GUI does"`
}

type FlowsPlugin struct{}

func (self FlowsPlugin) Call(
	ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) <-chan vfilter.Row {
	output_chan := make(chan vfilter.Row)

	go func() {
		defer close(output_chan)
		defer vql_subsystem.RegisterMonitor(ctx, "flows", args)()

		err := vql_subsystem.CheckAccess(scope, acls.READ_RESULTS)
		if err != nil {
			scope.Log("flows: %s", err)
			return
		}

		arg := &FlowsListArgs{}
		err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
		if err != nil {
			scope.Log("flows: %v", err)
			return
		}

		err = services.RequireFrontend()
		if err != nil {
			scope.Log("flows: %v", err)
			return
		}

		config_obj, ok := vql_subsystem.GetServerConfig(scope)
		if !ok {
			scope.Log("flows: Command can only run on the server")
			return
		}

		// Check the client exists at all.
		_, err = services.GetClientInfoItem(
			ctx, config_obj, arg.ClientId, services.CheckForPresence)
		if err != nil {
			scope.Log("flows: unable to get client %v: %v",
				arg.ClientId, err)
			return
		}

		launcher, err := services.GetLauncher(config_obj)
		if err != nil {
			scope.Log("flows: %v", err)
			return
		}

		// The user only cares about one flow
		if arg.FlowId != "" {
			flow_details, err := launcher.GetFlowDetails(
				ctx, config_obj, services.GetFlowOptions{
					Downloads: !arg.Summary,
					Request:   !arg.Summary,
				},
				arg.ClientId, arg.FlowId)
			if err == nil {
				item := json.ConvertProtoToOrderedDict(
					flow_details.Context)
				item.Set("AvailableDownloads", flow_details.AvailableDownloads)

				select {
				case <-ctx.Done():
					return
				case output_chan <- item:
				}
			}
			return
		}

		// Read the flow index a page at a time, starting at
		// start_row, until count flows have been sent.
		length := int64(1000)
		offset := arg.StartRow
		remaining := arg.Count

		options := result_sets.ResultSetOptions{}
		if arg.NewestFirst {
			// Flow IDs encode the time, so they sort by age. The GUI's
			// flow list sorts the same way (api.GetClientFlows).
			options.SortColumn = "FlowId"
			options.SortAsc = true
		}

		for {
			if arg.Count > 0 {
				if remaining <= 0 {
					return
				}
				length = min(length, remaining)
			}
			result, err := launcher.GetFlows(ctx, config_obj,
				arg.ClientId, options,
				services.GetFlowOptions{
					Downloads: !arg.Summary,
					Request:   !arg.Summary,
				},
				offset, length)
			if err != nil {
				scope.Log("flows: %v", err)
				return
			}

			if len(result.Items) == 0 && int64(result.Total) <= offset {
				return
			}

			for _, item := range result.Items {
				select {
				case <-ctx.Done():
					return
				case output_chan <- json.ConvertProtoToOrderedDict(item):
				}
			}

			// GetFlows leaves out collections it can't load, so move
			// on by the index rows read, not the flows sent.
			offset += length
			remaining -= int64(len(result.Items))
		}
	}()

	return output_chan
}

func (self FlowsPlugin) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name:    "flows",
		Doc:     "Retrieve the flows launched on each client.",
		ArgType: type_map.AddType(scope, &FlowsListArgs{}),
		Metadata: vql_subsystem.VQLMetadata().
			ExecutionContext(vql_subsystem.MasterExecutionContext).
			Permissions(acls.READ_RESULTS).Build(),
		Version: 4,
	}
}

type CancelFlowFunctionArgs struct {
	ClientId string `vfilter:"required,field=client_id"`
	FlowId   string `vfilter:"optional,field=flow_id"`
}

type CancelFlowFunction struct{}

func (self *CancelFlowFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &CancelFlowFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("cancel_flow: %s", err.Error())
		return vfilter.Null{}
	}

	permissions := acls.COLLECT_CLIENT
	if arg.ClientId == constants.VELOCIRAPTOR_SERVER_CLIENT_ID {
		permissions = acls.COLLECT_SERVER
	}

	err = vql_subsystem.CheckAccess(scope, permissions)
	if err != nil {
		scope.Log("cancel_flow: %v", err)
		return vfilter.Null{}
	}

	err = services.RequireFrontend()
	if err != nil {
		scope.Log("cancel_flow: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("cancel_flow: Command can only run on the server")
		return vfilter.Null{}
	}

	launcher, err := services.GetLauncher(config_obj)
	if err != nil {
		scope.Log("cancel_flow: %v", err)
		return vfilter.Null{}
	}
	principal := vql_subsystem.GetPrincipal(scope)
	res, err := launcher.CancelFlow(ctx, config_obj,
		arg.ClientId, arg.FlowId, principal)
	if err != nil {
		scope.Log("cancel_flow: %v", err.Error())
		return vfilter.Null{}
	}

	// The same audit record as the API's CancelFlow.
	err = services.LogAudit(ctx,
		config_obj, principal, "CancelFlow",
		ordereddict.NewDict().
			Set("client", arg.ClientId).
			Set("flow_id", arg.FlowId).
			Set("details", vfilter.RowToDict(ctx, scope, arg)))
	if err != nil {
		scope.Log("cancel_flow: audit: %v", err)
	}

	return json.ConvertProtoToOrderedDict(res)
}

func (self CancelFlowFunction) Info(
	scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:    "cancel_flow",
		Doc:     "Cancels the flow.",
		ArgType: type_map.AddType(scope, &CancelFlowFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().
			ExecutionContext(vql_subsystem.MasterExecutionContext).
			Permissions(
				acls.COLLECT_SERVER, acls.COLLECT_CLIENT).Build(),
		Version: 3,
	}
}

type EnumerateFlowPlugin struct{}

func (self EnumerateFlowPlugin) Call(
	ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) <-chan vfilter.Row {
	output_chan := make(chan vfilter.Row)

	go func() {
		defer close(output_chan)
		defer vql_subsystem.RegisterMonitor(ctx, "enumerate_flow", args)()

		err := vql_subsystem.CheckAccess(scope, acls.READ_RESULTS)
		if err != nil {
			scope.Log("enumerate_flow: %s", err)
			return
		}

		arg := &FlowsPluginArgs{}
		err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
		if err != nil {
			scope.Log("enumerate_flow: %v", err)
			return
		}

		err = services.RequireFrontend()
		if err != nil {
			scope.Log("enumerate_flow: %v", err)
			return
		}

		config_obj, ok := vql_subsystem.GetServerConfig(scope)
		if !ok {
			scope.Log("enumerate_flow: Command can only run on the server")
			return
		}

		launcher, err := services.GetLauncher(config_obj)
		if err != nil {
			scope.Log("delete_flow: %v", err)
			return
		}

		responses, err := launcher.Storage().DeleteFlow(ctx, config_obj,
			arg.ClientId, arg.FlowId,
			services.NoAuditLogging, services.DryRunOnly)
		if err != nil {
			scope.Log("delete_flow: %v", err)
			return
		}

		for _, resp := range responses {
			select {
			case <-ctx.Done():
				return
			case output_chan <- resp:
			}
		}
	}()

	return output_chan
}

func (self EnumerateFlowPlugin) Info(
	scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name:    "enumerate_flow",
		Doc:     "Enumerate all the files that make up a flow.",
		ArgType: type_map.AddType(scope, &CancelFlowFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().
			ExecutionContext(vql_subsystem.MasterExecutionContext).
			Permissions(acls.READ_RESULTS).Build(),
		Version: 3,
	}
}

type GetFlowFunction struct{}

func (self *GetFlowFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &FlowsPluginArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("get_flow: %s", err.Error())
		return vfilter.Null{}
	}

	permissions := acls.COLLECT_CLIENT
	if arg.ClientId == constants.VELOCIRAPTOR_SERVER_CLIENT_ID {
		permissions = acls.COLLECT_SERVER
	}

	err = vql_subsystem.CheckAccess(scope, permissions)
	if err != nil {
		scope.Log("get_flow: %v", err)
		return vfilter.Null{}
	}

	err = services.RequireFrontend()
	if err != nil {
		scope.Log("get_flow: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("get_flow: Command can only run on the server")
		return vfilter.Null{}
	}

	launcher, err := services.GetLauncher(config_obj)
	if err != nil {
		scope.Log("get_flow: %v", err)
		return vfilter.Null{}
	}
	res, err := launcher.GetFlowDetails(
		ctx, config_obj, services.GetFlowOptions{
			Downloads: !arg.Summary,
			Request:   !arg.Summary,
		},
		arg.ClientId, arg.FlowId)
	if err != nil {
		scope.Log("get_flow: %v", err)
		return vfilter.Null{}
	}

	return json.ConvertProtoToOrderedDict(res.Context).
		Set("AvailableDownloads", res.AvailableDownloads)
}

func (self GetFlowFunction) Info(
	scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:    "get_flow",
		Doc:     "Gets flow details.",
		ArgType: type_map.AddType(scope, &FlowsPluginArgs{}),
		Metadata: vql_subsystem.VQLMetadata().
			ExecutionContext(vql_subsystem.MasterExecutionContext).
			Permissions(acls.COLLECT_CLIENT,
				acls.COLLECT_SERVER).Build(),
		Version: 3,
	}
}

func init() {
	vql_subsystem.RegisterPlugin(&EnumerateFlowPlugin{})
	vql_subsystem.RegisterFunction(&CancelFlowFunction{})
	vql_subsystem.RegisterFunction(&GetFlowFunction{})
	vql_subsystem.RegisterPlugin(&FlowsPlugin{})
}
