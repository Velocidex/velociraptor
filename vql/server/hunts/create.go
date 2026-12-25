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
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/Velocidex/ordereddict"
	"google.golang.org/protobuf/proto"
	"www.velocidex.com/golang/velociraptor/acls"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/functions"
	"www.velocidex.com/golang/velociraptor/vql/orgs"
	"www.velocidex.com/golang/velociraptor/vql/tools/collector"
	vql_utils "www.velocidex.com/golang/velociraptor/vql/utils"
	"www.velocidex.com/golang/vfilter/arg_parser"

	"www.velocidex.com/golang/vfilter"
)

var (
	// Set for tests only
	AllowHuntsOnServer = false
)

type ScheduleHuntFunctionArg struct {
	Description   string            `vfilter:"optional,field=description,doc=Description of the hunt"`
	Tags          []string          `vfilter:"optional,field=tags,doc=A list of tags to add to the hunt"`
	Artifacts     []string          `vfilter:"required,field=artifacts,doc=A list of artifacts to collect"`
	Expires       vfilter.LazyExpr  `vfilter:"optional,field=expires,doc=A time for expiry (e.g. now() + 1800)"`
	Spec          vfilter.Any       `vfilter:"optional,field=spec,doc=Parameters to apply to the artifacts"`
	Timeout       uint64            `vfilter:"optional,field=timeout,doc=Set query timeout (default 10 min)"`
	OpsPerSecond  float64           `vfilter:"optional,field=ops_per_sec,doc=Set query ops_per_sec value"`
	CpuLimit      float64           `vfilter:"optional,field=cpu_limit,doc=Set query ops_per_sec value"`
	IopsLimit     float64           `vfilter:"optional,field=iops_limit,doc=Set query ops_per_sec value"`
	MaxRows       uint64            `vfilter:"optional,field=max_rows,doc=Max number of rows to fetch"`
	MaxBytes      uint64            `vfilter:"optional,field=max_bytes,doc=Max number of bytes to upload"`
	Pause         bool              `vfilter:"optional,field=pause,doc=If specified the new hunt will be in the paused state"`
	ClientLimit   uint64            `vfilter:"optional,field=client_limit,doc=Schedule the hunt on at most this many clients"`
	IncludeLabels []string          `vfilter:"optional,field=include_labels,doc=If specified only include these labels"`
	ExcludeLabels []string          `vfilter:"optional,field=exclude_labels,doc=If specified exclude these labels"`
	OS            string            `vfilter:"optional,field=os,doc=If specified target this OS"`
	HostnameRegex string            `vfilter:"optional,field=hostname_regex,doc=If specified only include clients with a hostname or FQDN that matches this regex"`
	Metadata      *ordereddict.Dict `vfilter:"optional,field=metadata,doc=If specified only include clients with matching metadata. A dict of metadata key to a regex for the value. The keys must be listed in Defaults.indexed_client_metadata."`
	OrgIds        []string          `vfilter:"optional,field=org_id,doc=If set the collection will be started in the specified orgs."`
}

type ScheduleHuntFunction struct{}

func (self *ScheduleHuntFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &ScheduleHuntFunctionArg{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	// As in the API's CreateHunt: a paused hunt needs only
	// COLLECT_CLIENT, and starting one needs START_HUNT, so that
	// some users can propose hunts and others start them.
	permission := acls.START_HUNT
	if arg.Pause {
		permission = acls.COLLECT_CLIENT
	}
	err = vql_subsystem.CheckAccess(scope, permission)
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	var expires uint64
	if !utils.IsNil(arg.Expires) {
		expiry_time, err := functions.TimeFromAny(ctx, scope, arg.Expires.Reduce(ctx))
		if err != nil {
			scope.Log("hunt: expiry time invalid: %v", err)
			return vfilter.Null{}
		}

		// Check the time is in the future
		if expiry_time.Before(time.Now()) {
			scope.Log("hunt: expiry time %v in the past", expiry_time)
			return vfilter.Null{}
		}

		expires = uint64(expiry_time.UnixNano() / 1000)
	}

	err = services.RequireFrontend()
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("hunt: Command can only run on the server")
		return vfilter.Null{}
	}

	// Schedule on the current org and other orgs
	arg.OrgIds = append(arg.OrgIds, utils.NormalizedOrgId(config_obj.OrgId))
	arg.OrgIds = utils.Uniquify(arg.OrgIds)

	repository, err := vql_utils.GetRepository(scope)
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	principal := vql_subsystem.GetPrincipal(scope)
	request := &flows_proto.ArtifactCollectorArgs{
		Creator:        principal,
		OpsPerSecond:   float32(arg.OpsPerSecond),
		CpuLimit:       float32(arg.CpuLimit),
		IopsLimit:      float32(arg.IopsLimit),
		Timeout:        arg.Timeout,
		MaxRows:        arg.MaxRows,
		MaxUploadBytes: arg.MaxBytes,
	}

	request.Specs, request.Artifacts, err = collector.AddSpecProtobuf(
		ctx, config_obj, repository, scope, arg.Spec, arg.Artifacts)
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	state := api_proto.Hunt_RUNNING
	if arg.Pause {
		state = api_proto.Hunt_PAUSED
	}

	hunt_request := &api_proto.Hunt{
		HuntDescription: arg.Description,
		Creator:         vql_subsystem.GetPrincipal(scope),
		StartRequest:    request,
		Expires:         expires,
		State:           state,
		ClientLimit:     arg.ClientLimit,
	}

	if len(arg.Tags) > 0 {
		hunt_request.Tags = append(hunt_request.Tags, arg.Tags...)
	}

	// All the conditions the caller gave must match the client.
	condition, err := huntCondition(arg.IncludeLabels, arg.ExcludeLabels,
		arg.OS, arg.HostnameRegex, arg.Metadata)
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	// Leave the condition unset for a hunt that runs everywhere.
	if !proto.Equal(condition, &api_proto.HuntCondition{}) {
		hunt_request.Condition = condition
	}

	org_manager, err := services.GetOrgManager()
	if err != nil {
		scope.Log("hunt: %v", err)
		return vfilter.Null{}
	}

	var orgs_we_scheduled []string
	var res_hunt vfilter.Any

	// Schedule the hunt on all the relevant orgs.
	for _, org_id := range arg.OrgIds {
		org_config_obj, err := org_manager.GetOrgConfig(org_id)
		if err != nil {
			scope.Log("hunt: %v", err)
			continue
		}

		// Handle redirected orgs
		if org_config_obj.OrgRedirected {
			// The other server sees a hunt in its own org, so it
			// can't tell that a paused one needs START_HUNT here.
			if org_id != utils.NormalizedOrgId(config_obj.OrgId) {
				err := vql_subsystem.CheckAccess(scope, acls.START_HUNT)
				if err != nil {
					scope.Log("hunt: %v", err)
					continue
				}
			}

			args.Delete("org_id")
			res := orgs.RedirectFunctionToOrg(
				ctx, org_config_obj, scope,
				org_id, self, args)
			if res_hunt == nil {
				res_hunt = res
			}
			continue
		}

		// Make sure the user is allowed to collect in that org. A
		// paused hunt needs less only in the caller's own org: in any
		// other, the caller needs START_HUNT there.
		org_permission := permission
		if org_id != utils.NormalizedOrgId(config_obj.OrgId) {
			org_permission = acls.START_HUNT
		}
		err = vql_subsystem.CheckAccessInOrg(scope, org_id, org_permission)
		if err != nil {
			scope.Log("hunt: %v", err)
			continue
		}

		// Run the hunt in the ACL context of the caller.
		acl_manager := acl_managers.NewServerACLManager(
			org_config_obj, vql_subsystem.GetPrincipal(scope))

		hunt_dispatcher, err := services.GetHuntDispatcher(org_config_obj)
		if err != nil {
			scope.Log("hunt: %v", err)
			continue
		}

		// Only mark the org ids in the root org version of the hunt.
		org_hunt_request := hunt_request
		if utils.IsRootOrg(org_id) {
			org_hunt_request = proto.Clone(hunt_request).(*api_proto.Hunt)
			org_hunt_request.OrgIds = arg.OrgIds
		}

		// It is possible that the hunt can not be scheduled on this
		// org because the artifacts do not exist there. Just skip it.
		new_hunt, err := hunt_dispatcher.CreateHunt(
			ctx, org_config_obj, acl_manager, org_hunt_request)
		if err != nil {
			scope.Log("hunt: %v", err)
			continue
		}

		orgs_we_scheduled = append(orgs_we_scheduled, org_id)

		// The first hunt will create an Id then subsequent hunts will
		// reuse same ID.
		hunt_request.HuntId = new_hunt.HuntId

		if res_hunt == nil {
			res_hunt = new_hunt
		}
	}

	if len(orgs_we_scheduled) == 0 {
		return vfilter.Null{}
	}

	err = services.LogAudit(ctx,
		config_obj, principal, "CreateHunt",
		ordereddict.NewDict().
			Set("hunt_id", hunt_request.HuntId).
			Set("details", vfilter.RowToDict(ctx, scope, arg)).
			Set("orgs", orgs_we_scheduled))
	if err != nil {
		logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
		logger.Error("<red>CreateHunt</> %v %v", principal, hunt_request.HuntId)
	}

	return ordereddict.NewDict().
		Set("HuntId", hunt_request.HuntId).
		Set("Request", res_hunt)
}

func (self ScheduleHuntFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "hunt",
		Doc:      "Launch an artifact collection against a client.",
		ArgType:  type_map.AddType(scope, &ScheduleHuntFunctionArg{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.START_HUNT).Build(),
		Version:  5,
	}
}

type AddToHuntFunctionArg struct {
	ClientId string `vfilter:"required,field=client_id"`
	HuntId   string `vfilter:"required,field=hunt_id"`
	FlowId   string `vfilter:"optional,field=flow_id,doc=If a flow id is specified we do not create a new flow, but instead add this flow_id to the hunt."`
	Relaunch bool   `vfilter:"optional,field=relaunch,doc=If specified we relaunch the hunt on this client again."`
}

type AddToHuntFunction struct{}

func (self *AddToHuntFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	err := vql_subsystem.CheckAccess(scope, acls.START_HUNT)
	if err != nil {
		scope.Log("hunt_add: %v", err)
		return vfilter.Null{}
	}

	arg := &AddToHuntFunctionArg{}
	err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("hunt_add: %v", err)
		return vfilter.Null{}
	}

	err = services.RequireFrontend()
	if err != nil {
		scope.Log("hunt_add: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("hunt_add: Command can only run on the server")
		return vfilter.Null{}
	}

	journal, _ := services.GetJournal(config_obj)
	if journal == nil {
		return vfilter.Null{}
	}

	if !AllowHuntsOnServer &&
		arg.ClientId == constants.VELOCIRAPTOR_SERVER_CLIENT_ID {
		scope.Log("hunt_add: The server can not participate in a hunt")
		return vfilter.Null{}
	}

	principal := vql_subsystem.GetPrincipal(scope)

	// Relaunch the collection.
	if arg.Relaunch {
		hunt_dispatcher, err := services.GetHuntDispatcher(config_obj)
		if err != nil {
			return vfilter.Null{}
		}

		hunt_obj, pres := hunt_dispatcher.GetHunt(ctx,
			// Get the full request as we will launch it below.
			services.GetHuntOptions{Request: true},
			arg.HuntId)
		if !pres || hunt_obj == nil ||
			hunt_obj.StartRequest == nil ||
			hunt_obj.StartRequest.CompiledCollectorArgs == nil {
			scope.Log("hunt_add: Hunt id not found %v", arg.HuntId)
			return vfilter.Null{}
		}

		launcher, err := services.GetLauncher(config_obj)
		if err != nil {
			return vfilter.Null{}
		}

		// Launch the collection against a client. We assume it is
		// already compiled because hunts always pre-compile their
		// artifacts.
		request := proto.Clone(
			hunt_obj.StartRequest).(*flows_proto.ArtifactCollectorArgs)
		request.ClientId = arg.ClientId

		// Generate a new flow id for each request
		request.FlowId = ""

		arg.FlowId, err = launcher.WriteArtifactCollectionRecord(
			ctx, config_obj, request,
			hunt_obj.StartRequest.CompiledCollectorArgs,
			func(task *crypto_proto.VeloMessage) {
				client_manager, err := services.GetClientInfoManager(config_obj)
				if err != nil {
					return
				}

				// Queue and notify the client about the new tasks
				_ = client_manager.QueueMessageForClient(
					ctx, arg.ClientId, task,
					services.NOTIFY_CLIENT, utils.BackgroundWriter)
			})
		if err != nil {
			scope.Log("hunt_add: %v", err)
			return vfilter.Null{}
		}

		err = hunt_dispatcher.MutateHunt(ctx, config_obj,
			&api_proto.HuntMutation{
				HuntId: arg.HuntId,
				Assignment: &api_proto.FlowAssignment{
					ClientId: arg.ClientId,
					FlowId:   arg.FlowId,
				}})
		if err != nil {
			scope.Log("hunt_add: %v", err)
			return vfilter.Null{}
		}

		return arg.FlowId
	}

	// Send this
	if arg.FlowId != "" {
		err = journal.PushRowsToArtifact(ctx, config_obj,
			[]*ordereddict.Dict{ordereddict.NewDict().
				Set("HuntId", arg.HuntId).
				Set("mutation", &api_proto.HuntMutation{
					HuntId: arg.HuntId,
					Assignment: &api_proto.FlowAssignment{
						ClientId: arg.ClientId,
						FlowId:   arg.FlowId,
					},
				})},
			artifacts.HUNT_MODIFICATIONS.
				WithSuperUser().WithFrom(principal))

	} else {
		err = journal.PushRowsToArtifact(ctx, config_obj,
			[]*ordereddict.Dict{ordereddict.NewDict().
				Set("HuntId", arg.HuntId).
				Set("ClientId", arg.ClientId).
				Set("Override", true)},
			artifacts.HUNT_PARTICIPATION.
				WithSuperUser().WithFrom(principal))
	}

	if err != nil {
		scope.Log("hunt_add: %v", err)
		return vfilter.Null{}
	}

	return arg.ClientId
}

func (self AddToHuntFunction) Info(scope vfilter.Scope,
	type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "hunt_add",
		Doc:      "Assign a client to a hunt.",
		ArgType:  type_map.AddType(scope, &AddToHuntFunctionArg{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.START_HUNT).Build(),
		Version:  2,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&ScheduleHuntFunction{})
	vql_subsystem.RegisterFunction(&AddToHuntFunction{})
}

// huntCondition is the condition hunt() and hunt_estimate() build from
// their targeting arguments: a client must match all of them.
func huntCondition(include_labels, exclude_labels []string,
	os, hostname_regex string, metadata *ordereddict.Dict) (
	*api_proto.HuntCondition, error) {
	condition := &api_proto.HuntCondition{
		HostnameRegex: hostname_regex,
	}

	if len(include_labels) > 0 {
		condition.Labels = &api_proto.HuntLabelCondition{
			Label: include_labels,
		}
	}

	if len(exclude_labels) > 0 {
		condition.ExcludedLabels = &api_proto.HuntLabelCondition{
			Label: exclude_labels,
		}
	}

	switch os {
	case "":
		// Not specified
	case "linux":
		condition.Os = &api_proto.HuntOsCondition{
			Os: api_proto.HuntOsCondition_LINUX,
		}
	case "windows":
		condition.Os = &api_proto.HuntOsCondition{
			Os: api_proto.HuntOsCondition_WINDOWS,
		}
	case "darwin":
		condition.Os = &api_proto.HuntOsCondition{
			Os: api_proto.HuntOsCondition_OSX,
		}
	default:
		return nil, fmt.Errorf("OS condition invalid %v (should be linux, windows, darwin)", os)
	}

	if metadata != nil {
		for _, item := range metadata.Items() {
			regexes, err := metadataRegexes(item.Value)
			if err != nil {
				return nil, fmt.Errorf("metadata %v: %w", item.Key, err)
			}
			for _, regex := range regexes {
				condition.Metadata = append(condition.Metadata,
					&api_proto.HuntMetadataCondition{
						Key:   item.Key,
						Regex: regex,
					})
			}
		}
	}
	return condition, nil
}

// metadataRegexes is the regexes a metadata key must match: one, or
// every one in a list. A list item that is no regex is an error: without
// it the hunt would reach more clients than asked.
func metadataRegexes(value vfilter.Any) ([]string, error) {
	list := reflect.Indirect(reflect.ValueOf(value))
	_, is_bytes := value.([]byte)
	if list.Kind() != reflect.Slice || is_bytes {
		return []string{utils.ToString(value)}, nil
	}
	if list.Len() == 0 {
		return nil, errors.New("the list of regexes is empty")
	}
	result := []string{}
	for i := 0; i < list.Len(); i++ {
		item := list.Index(i).Interface()
		switch item.(type) {
		case string, bool, int, int64, uint64, float64:
			result = append(result, utils.ToString(item))
		default:
			return nil, fmt.Errorf("%v is not a regex", item)
		}
	}
	return result, nil
}
