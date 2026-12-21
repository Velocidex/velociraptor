package hunts

import (
	"context"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/acls"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/functions"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type UpdateHuntFunctionArg struct {
	HuntId      string      `vfilter:"required,field=hunt_id,doc=The hunt to update"`
	Stop        bool        `vfilter:"optional,field=stop,doc=Stop the hunt"`
	Start       bool        `vfilter:"optional,field=start,doc=Start the hunt"`
	Description string      `vfilter:"optional,field=description,doc=Update hunt description"`
	Expires     vfilter.Any `vfilter:"optional,field=expires,doc=Update hunt expiry"`
	AddLabel    []string    `vfilter:"optional,field=add_labels,doc=Labels to be added to hunt"`
	DelLabel    []string    `vfilter:"optional,field=del_labels,doc=Labels to be removed from hunt"`
}

type UpdateHuntFunction struct{}

func (self *UpdateHuntFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &UpdateHuntFunctionArg{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("hunt_update: %v", err)
		return vfilter.Null{}
	}

	// As in the API's ModifyHunt: starting a hunt needs START_HUNT,
	// and any other change COLLECT_CLIENT.
	permission := acls.COLLECT_CLIENT
	if arg.Start {
		permission = acls.START_HUNT
	}
	err = vql_subsystem.CheckAccess(scope, permission)
	if err != nil {
		scope.Log("hunt_update: %v", err)
		return vfilter.Null{}
	}

	err = services.RequireFrontend()
	if err != nil {
		scope.Log("hunt_update: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("hunt_update: GetServerConfig not found")
		return vfilter.Null{}
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(config_obj)
	if err != nil {
		scope.Log("hunt_update: %v", err)
		return vfilter.Null{}
	}

	// The arg parser can't fill a time.Time field, so expires is taken
	// as anything a time can be read from, as hunt() does.
	// It is read before anything changes.
	var expiry_time time.Time
	if !utils.IsNil(arg.Expires) {
		expiry_time, err = functions.TimeFromAny(ctx, scope, arg.Expires)
		if err != nil {
			scope.Log("hunt_update: expiry time invalid: %v", err)
			return vfilter.Null{}
		}
		if utils.GetTime().Now().After(expiry_time) {
			scope.Log("hunt_update: expiry time spectified is in the past.")
			return vfilter.Null{}
		}
	}

	// The same audit record as the API's ModifyHunt, written before
	// anything changes, as there: a step that fails after an earlier
	// one took effect still leaves the record.
	err = services.LogAudit(ctx,
		config_obj, vql_subsystem.GetPrincipal(scope), "ModifyHunt",
		ordereddict.NewDict().
			Set("hunt_id", arg.HuntId).
			Set("details", vfilter.RowToDict(ctx, scope, arg)))
	if err != nil {
		scope.Log("hunt_update: audit: %v", err)
	}

	if arg.Start || arg.Stop {
		state := api_proto.Hunt_STOPPED
		if arg.Start {
			state = api_proto.Hunt_RUNNING
		}

		err = hunt_dispatcher.MutateHunt(
			ctx, config_obj, &api_proto.HuntMutation{
				HuntId: arg.HuntId,
				State:  state,
			})
		if err != nil {
			scope.Log("hunt_update: %v", err)
			return vfilter.Null{}
		}
	}

	if arg.Description != "" || !expiry_time.IsZero() {
		expires := uint64(0)
		if !expiry_time.IsZero() {
			expires = uint64(expiry_time.UnixNano()) / 1000
		}

		err = hunt_dispatcher.MutateHunt(
			ctx, config_obj, &api_proto.HuntMutation{
				HuntId:      arg.HuntId,
				Description: arg.Description,
				Expires:     expires,
			})
		if err != nil {
			scope.Log("hunt_update: %v", err)
			return vfilter.Null{}
		}
	}

	if len(arg.AddLabel) > 0 || len(arg.DelLabel) > 0 {
		hunt_obj, pres := hunt_dispatcher.GetHunt(ctx,
			services.GetHuntOptions{Request: false},
			arg.HuntId)
		if !pres {
			scope.Log("hunt_update: %v", err)
			return &vfilter.Null{}
		}

		tags := hunt_obj.Tags
		for _, tag := range arg.AddLabel {
			if !utils.InStringFolding(tags, tag) {
				tags = append(tags, tag)
			}
		}

		for _, tag := range arg.DelLabel {
			tags = utils.FilterSliceFolding(tags, tag)
		}

		if len(tags) == 0 {
			tags = append(tags, "-")
		}

		err = hunt_dispatcher.MutateHunt(
			ctx, config_obj, &api_proto.HuntMutation{
				HuntId: arg.HuntId,
				Tags:   tags,
			})
		if err != nil {
			scope.Log("hunt_update: %v", err)
			return vfilter.Null{}
		}
		return utils.FilterSlice(tags, "-")
	}

	return arg.HuntId
}

func (self UpdateHuntFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "hunt_update",
		Doc:      "Update a hunt.",
		ArgType:  type_map.AddType(scope, &UpdateHuntFunctionArg{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.START_HUNT).Build(),
		Version:  2,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&UpdateHuntFunction{})
}
