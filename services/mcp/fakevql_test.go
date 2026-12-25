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

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Velocidex/ordereddict"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	vjson "www.velocidex.com/golang/velociraptor/json"
	lsp_client "www.velocidex.com/golang/velociraptor/services/lsp/client"
)

// fakeBackend answers the tools' VQL from a fake API: each plugin and
// function becomes the API call that returns the same data, so the
// fakes' data and failures (a server that is down, a hunt that is
// gone) serve both. The real plugins and functions are tested against
// a real server in local_test.go; this only stands in for them.
type fakeBackend struct {
	api api_proto.APIClient
	org string
}

// fakeBackendFor is a Backend over api.
func fakeBackendFor(api api_proto.APIClient) Backend {
	return func(org string) VQLCaller {
		return fakeBackend{api: api, org: org}
	}
}

// fakePing is the ping the tests' servers use: it fails as the fake
// API does when it is down.
func fakePing(api api_proto.APIClient) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := api.GetArtifacts(ctx, &api_proto.GetArtifactsRequest{
			Names: []string{"Generic.Client.Info"}})
		return err
	}
}

// vqlError is what a plugin or function failing in a way the fake
// API reports as an error looks like to the tools.
func vqlError(name string, err error) error {
	if status.Code(err) == codes.PermissionDenied {
		return fmt.Errorf("%w: %s: %s", ErrVQLDenied, name, status.Convert(err).Message())
	}
	return err
}

func protoRow(m proto.Message) *ordereddict.Dict {
	return vjson.ConvertProtoToOrderedDict(m)
}

// roundTrip passes a function's result through JSON, as both real
// backends do: it comes back as the Result column of a row.
func roundTrip(value any) any {
	rows := roundTripRows([]*ordereddict.Dict{ordereddict.NewDict().Set("Result", value)})
	result, _ := rows[0].Get("Result")
	return result
}

func roundTripRows(rows []*ordereddict.Dict) []*ordereddict.Dict {
	result := []*ordereddict.Dict{}
	for _, row := range rows {
		data, err := row.MarshalJSON()
		if err != nil {
			panic(err)
		}
		d := ordereddict.NewDict()
		if err := d.UnmarshalJSON(data); err != nil {
			panic(err)
		}
		result = append(result, d)
	}
	return result
}

// tableDicts turns a GUI table into rows.
func tableDicts(resp *api_proto.GetTableResponse) []*ordereddict.Dict {
	rows := []*ordereddict.Dict{}
	for _, r := range resp.GetRows() {
		var cells []json.RawMessage
		if err := json.Unmarshal([]byte(r.GetJson()), &cells); err != nil {
			continue
		}
		// Decode the row as the real backends do, which keeps 64-bit
		// integers exact.
		object := []string{}
		for i, c := range resp.GetColumns() {
			if i < len(cells) {
				name, _ := json.Marshal(c)
				object = append(object, string(name)+":"+string(cells[i]))
			}
		}
		row := ordereddict.NewDict()
		if err := row.UnmarshalJSON([]byte("{" + strings.Join(object, ",") + "}")); err != nil {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

func argString(a *ordereddict.Dict, name string) string {
	v, _ := a.Get(name)
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func argBool(a *ordereddict.Dict, name string) bool {
	v, _ := a.Get(name)
	b, _ := v.(bool)
	return b
}

func argUint(a *ordereddict.Dict, name string) uint64 {
	v, _ := a.Get(name)
	switch t := v.(type) {
	case int:
		return uint64(t)
	case int64:
		return uint64(t)
	case uint64:
		return t
	case float32:
		return uint64(t)
	case float64:
		return uint64(t)
	}
	return 0
}

func argStrings(a *ordereddict.Dict, name string) []string {
	v, _ := a.Get(name)
	s, _ := v.([]string)
	return s
}

// pageArgs skips to start_row, as flow_results() does.
func pageArgs(rows []*ordereddict.Dict, a *ordereddict.Dict) []*ordereddict.Dict {
	start := argUint(a, "start_row")
	if start >= uint64(len(rows)) {
		return nil
	}
	return rows[start:]
}

func (self fakeBackend) Plugin(ctx context.Context, name string,
	a *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	if _, err := encodeArgs(name, a); err != nil {
		return nil, err
	}
	rows, err := self.plugin(ctx, name, a, max_rows)
	if err != nil {
		return nil, vqlError(name, err)
	}
	if max_rows > 0 && len(rows) > max_rows {
		rows = rows[:max_rows]
	}
	return roundTripRows(rows), nil
}

// Select ignores the clauses: the fake API gives the rows they would.
func (self fakeBackend) Select(ctx context.Context, name string,
	a *ordereddict.Dict, clauses Clauses, max_rows int) ([]*ordereddict.Dict, error) {
	return self.Plugin(ctx, name, a, max_rows)
}

func (self fakeBackend) plugin(ctx context.Context, name string,
	a *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	switch name {
	case "clients":
		if id := argString(a, "client_id"); id != "" {
			c, err := self.api.GetClient(ctx, &api_proto.GetClientRequest{ClientId: id})
			if err != nil || c.GetClientId() == "" {
				return nil, err
			}
			return []*ordereddict.Dict{protoRow(c)}, nil
		}
		resp, err := self.api.ListClients(ctx, &api_proto.SearchClientsRequest{
			Query: argString(a, "search"), Limit: uint64(max_rows)})
		if err != nil {
			return nil, err
		}
		rows := []*ordereddict.Dict{}
		for _, c := range resp.GetItems() {
			rows = append(rows, protoRow(c))
		}
		return rows, nil

	case "artifact_definitions":
		request := &api_proto.GetArtifactsRequest{Names: argStrings(a, "names")}
		if len(request.Names) == 0 {
			request.NumberOfResults = uint64(max_rows)
		}
		resp, err := self.api.GetArtifacts(ctx, request)
		if err != nil {
			return nil, err
		}
		rows := []*ordereddict.Dict{}
		for _, item := range resp.GetItems() {
			rows = append(rows, protoRow(item))
		}
		return rows, nil

	case "flows":
		if id := argString(a, "flow_id"); id != "" {
			resp, err := self.api.GetFlowDetails(ctx, &api_proto.ApiFlowRequest{
				ClientId: argString(a, "client_id"), FlowId: id})
			if err != nil || resp.GetContext() == nil {
				// A hunt's collection may be only in its flows table.
				if _, ok := self.api.(*fakeHunts); !ok {
					return nil, nil
				}
				hunt, err := self.plugin(ctx, "hunt_flows", ordereddict.NewDict(), 0)
				if err != nil {
					return nil, nil
				}
				for _, row := range hunt {
					if f, _ := row.GetString("FlowId"); f == id {
						flow, _ := row.Get("Flow")
						return []*ordereddict.Dict{flow.(*ordereddict.Dict)}, nil
					}
				}
				// flows() logs an unknown flow and returns no rows.
				return nil, nil
			}
			return []*ordereddict.Dict{protoRow(resp.GetContext())}, nil
		}
		resp, err := self.api.GetClientFlows(ctx, &api_proto.GetTableRequest{
			ClientId: argString(a, "client_id")})
		if err != nil {
			return nil, err
		}
		rows := []*ordereddict.Dict{}
		for _, row := range tableDicts(resp) {
			flow, _ := row.Get("_Flow")
			f := &flows_proto.ArtifactCollectorContext{}
			if err := decodeProto(flow, f); err != nil {
				return nil, err
			}
			rows = append(rows, protoRow(f))
		}
		return rows, nil

	case "flow_results":
		resp, err := self.api.GetTable(ctx, &api_proto.GetTableRequest{
			ClientId: argString(a, "client_id"),
			FlowId:   argString(a, "flow_id"),
			Artifact: argString(a, "artifact"),
		})
		if err != nil {
			return nil, err
		}
		// source() logs a result set it can't read.
		if e := resp.GetError(); e != nil && e.GetStr() != "" {
			return nil, fmt.Errorf("source: %s", e.GetStr())
		}
		return pageArgs(tableDicts(resp), a), nil

	case "hunts":
		if id := argString(a, "hunt_id"); id != "" {
			h, err := self.api.GetHunt(ctx, &api_proto.GetHuntRequest{HuntId: id})
			if status.Code(err) == codes.NotFound {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return []*ordereddict.Dict{protoRow(h)}, nil
		}
		// Every hunt the index lists that the dispatcher has.
		table, err := self.api.GetHuntTable(ctx, &api_proto.GetTableRequest{Rows: 10000})
		if err != nil {
			return nil, err
		}
		if e := table.GetError(); e != nil && e.GetStr() != "" {
			return nil, fmt.Errorf("hunts: %s", e.GetStr())
		}
		// The index lists the newest first: give the fake hunts
		// creation times in that order.
		rows := []*ordereddict.Dict{}
		listed := tableDicts(table)
		for i, row := range listed {
			id, _ := row.GetString("HuntId")
			h, err := self.api.GetHunt(ctx, &api_proto.GetHuntRequest{HuntId: id})
			if status.Code(err) == codes.NotFound {
				continue
			}
			if err != nil {
				return nil, err
			}
			if h.GetCreateTime() == 0 {
				h = proto.Clone(h).(*api_proto.Hunt)
				h.CreateTime = uint64(len(listed) - i)
			}
			rows = append(rows, protoRow(h))
		}
		return rows, nil

	case "hunt_flows":
		// From the GUI's hunt flows table, whose columns are the
		// flow's fields the tool uses.
		resp, err := self.api.GetHuntFlows(ctx, &api_proto.GetTableRequest{
			HuntId: argString(a, "hunt_id"), StartRow: argUint(a, "start_row")})
		if err != nil {
			return nil, err
		}
		if e := resp.GetError(); e != nil && e.GetStr() != "" {
			return nil, fmt.Errorf("hunt_flows: %s", e.GetStr())
		}
		rows := []*ordereddict.Dict{}
		for _, row := range tableDicts(resp) {
			number := func(name string) uint64 {
				v, _ := row.Get(name)
				f, _ := strconv.ParseFloat(fmt.Sprint(v), 64)
				return uint64(f)
			}
			client_id, _ := row.GetString("ClientId")
			flow_id, _ := row.GetString("FlowId")
			state, _ := row.GetString("State")
			f := &flows_proto.ArtifactCollectorContext{
				ClientId:           client_id,
				SessionId:          flow_id,
				StartTime:          number("StartedTime") * 1000,
				State:              flows_proto.ArtifactCollectorContext_State(flows_proto.ArtifactCollectorContext_State_value[state]),
				ExecutionDuration:  int64(number("Duration")) * 1000000000,
				TotalUploadedBytes: number("TotalBytes"),
				TotalCollectedRows: number("TotalRows"),
			}
			rows = append(rows, ordereddict.NewDict().
				Set("HuntId", argString(a, "hunt_id")).
				Set("ClientId", client_id).Set("FlowId", flow_id).
				Set("Flow", protoRow(f)))
		}
		return rows, nil

	case "hunt_results":
		resp, err := self.api.GetHuntResults(ctx, &api_proto.GetHuntResultsRequest{
			HuntId: argString(a, "hunt_id"), Artifact: argString(a, "artifact")})
		if err != nil {
			return nil, err
		}
		if e := resp.GetError(); e != nil && e.GetStr() != "" {
			return nil, fmt.Errorf("hunt_results: %s", e.GetStr())
		}
		return tableDicts(resp), nil

	case "orgs":
		user, err := self.traits()
		if err != nil {
			return nil, err
		}
		rows := []*ordereddict.Dict{}
		for _, org := range user.GetOrgs() {
			rows = append(rows, ordereddict.NewDict().
				Set("Name", org.GetName()).Set("OrgId", org.GetId()))
		}
		return rows, nil
	}
	panic("the fake backend has no plugin " + name)
}

func (self fakeBackend) Function(ctx context.Context, name string,
	a *ordereddict.Dict) (any, error) {
	if _, err := encodeArgs(name, a); err != nil {
		return nil, err
	}
	result, err := self.function(ctx, name, a)
	if err != nil {
		return nil, vqlError(name, err)
	}
	return roundTrip(result), nil
}

// collectorArgs is the request collect_client() and hunt() make of
// their arguments.
func collectorArgs(a *ordereddict.Dict) *flows_proto.ArtifactCollectorArgs {
	request := &flows_proto.ArtifactCollectorArgs{
		ClientId:       argString(a, "client_id"),
		Artifacts:      argStrings(a, "artifacts"),
		MaxRows:        argUint(a, "max_rows"),
		MaxUploadBytes: argUint(a, "max_bytes"),
		Timeout:        argUint(a, "timeout"),
	}
	if v, ok := a.Get("cpu_limit"); ok {
		request.CpuLimit, _ = v.(float32)
	}
	spec_any, _ := a.Get("spec")
	spec, _ := spec_any.(*ordereddict.Dict)
	for _, artifact := range request.Artifacts {
		var env []*actions_proto.VQLEnv
		if spec != nil {
			params_any, _ := spec.Get(artifact)
			if params, ok := params_any.(*ordereddict.Dict); ok {
				for _, k := range params.Keys() {
					v, _ := params.GetString(k)
					env = append(env, &actions_proto.VQLEnv{Key: k, Value: v})
				}
			}
		}
		request.Specs = append(request.Specs, &flows_proto.ArtifactSpec{
			Artifact:   artifact,
			Parameters: &flows_proto.ArtifactParameters{Env: env},
		})
	}
	return request
}

// huntCondition is the condition hunt() and hunt_estimate() make of
// their arguments.
func huntCondition(a *ordereddict.Dict) *api_proto.HuntCondition {
	c := &api_proto.HuntCondition{HostnameRegex: argString(a, "hostname_regex")}
	if labels := argStrings(a, "include_labels"); len(labels) > 0 {
		c.Labels = &api_proto.HuntLabelCondition{Label: labels}
	}
	if labels := argStrings(a, "exclude_labels"); len(labels) > 0 {
		c.ExcludedLabels = &api_proto.HuntLabelCondition{Label: labels}
	}
	if os := argString(a, "os"); os != "" {
		v, err := huntOS(os)
		if err != nil {
			panic(err)
		}
		c.Os = &api_proto.HuntOsCondition{Os: v}
	}
	if m, ok := a.Get("metadata"); ok {
		if d, ok := m.(*ordereddict.Dict); ok {
			for _, k := range d.Keys() {
				for _, v := range argStrings(d, k) {
					c.Metadata = append(c.Metadata, &api_proto.HuntMetadataCondition{
						Key: k, Regex: v})
				}
			}
		}
	}
	return c
}

func (self fakeBackend) function(ctx context.Context, name string,
	a *ordereddict.Dict) (any, error) {
	switch name {
	case "collect_client":
		resp, err := self.api.CollectArtifact(ctx, collectorArgs(a))
		if err != nil {
			return nil, err
		}
		return protoRow(resp), nil

	case "cancel_flow":
		_, err := self.api.CancelFlow(ctx, &api_proto.ApiFlowRequest{
			ClientId: argString(a, "client_id"), FlowId: argString(a, "flow_id")})
		if err != nil {
			return nil, err
		}
		return ordereddict.NewDict().Set("flow_id", argString(a, "flow_id")), nil

	case "hunt_estimate":
		stats, err := self.api.EstimateHunt(ctx, &api_proto.HuntEstimateRequest{
			Condition: huntCondition(a)})
		if err != nil {
			return nil, err
		}
		return stats.GetTotalClientsScheduled(), nil

	case "hunt":
		request := collectorArgs(a)
		request.ClientId = ""
		hunt := &api_proto.Hunt{
			HuntDescription: argString(a, "description"),
			Tags:            argStrings(a, "tags"),
			StartRequest:    request,
			Condition:       huntCondition(a),
			ClientLimit:     argUint(a, "client_limit"),
			State:           api_proto.Hunt_RUNNING,
		}
		if argBool(a, "pause") {
			hunt.State = api_proto.Hunt_PAUSED
		}
		if expires := argUint(a, "expires"); expires > 0 {
			hunt.Expires = uint64(time.Unix(int64(expires), 0).UnixMicro())
		}
		resp, err := self.api.CreateHunt(ctx, hunt)
		if err != nil {
			return nil, err
		}
		return ordereddict.NewDict().
			Set("HuntId", resp.GetFlowId()).
			Set("Request", protoRow(hunt)), nil

	case "hunt_update":
		mutation := &api_proto.HuntMutation{HuntId: argString(a, "hunt_id")}
		switch {
		case argBool(a, "start"):
			mutation.State = api_proto.Hunt_RUNNING
		case argBool(a, "stop"):
			mutation.State = api_proto.Hunt_STOPPED
		}
		_, err := self.api.ModifyHunt(ctx, mutation)
		if err != nil {
			return nil, err
		}
		return mutation.HuntId, nil

	case "verify":
		request, _ := json.Marshal(map[string]string{"text": argString(a, "query")})
		resp, err := self.api.LSP(ctx, &api_proto.LSPRequest{
			Operation: lsp_client.ValidateOp, Json: string(request)})
		if err != nil {
			return nil, err
		}
		var found []lspDiagnostic
		if err := json.Unmarshal([]byte(resp.GetJson()), &found); err != nil {
			return nil, err
		}
		errs, warnings := []*ordereddict.Dict{}, []*ordereddict.Dict{}
		for _, d := range found {
			problem := ordereddict.NewDict().
				Set("Message", d.Message).
				Set("Pos", ordereddict.NewDict().Set("Pos", ordereddict.NewDict().
					Set("Line", d.Range.Start.Line+1).
					Set("Column", d.Range.Start.Character+1)))
			if severityName(d.Severity) == "warning" {
				warnings = append(warnings, problem)
			} else {
				errs = append(errs, problem)
			}
		}
		return ordereddict.NewDict().Set("Errors", errs).Set("Warnings", warnings), nil

	case "whoami":
		user, err := self.api.GetUserUITraits(ctx, nil)
		if err != nil {
			return nil, err
		}
		return user.GetUsername(), nil

	case "user":
		user, err := self.traits()
		if err != nil {
			return nil, err
		}
		current := user.GetInterfaceTraits().GetOrg()
		if self.org == "" || self.org == current {
			details := ordereddict.NewDict().Set("name", user.GetUsername()).
				Set("org_id", current)
			if p := user.GetInterfaceTraits().GetPermissions(); p != nil {
				details.Set("roles", p.GetRoles()).
					Set("effective_policy", protoRow(p))
			} else {
				details.Set("effective_policy", nil)
			}
			return details, nil
		}
		roles, err := self.api.GetUserRoles(ctx, &api_proto.UserRequest{
			Name: argString(a, "user"), Org: self.org})
		if err != nil {
			return nil, err
		}
		policy := ordereddict.NewDict()
		for _, p := range roles.GetEffectivePermissions() {
			policy.Set(strings.ToLower(p), true)
		}
		return ordereddict.NewDict().Set("name", roles.GetName()).
			Set("org_id", self.org).Set("effective_policy", policy), nil
	}
	panic("the fake backend has no function " + name)
}

// traits are the user's traits for orgs() and user(), which a check
// calls after whoami() has asked.
func (self fakeBackend) traits() (*api_proto.ApiUser, error) {
	return self.api.(interface {
		peekTraits() (*api_proto.ApiUser, error)
	}).peekTraits()
}

func (self fakeBackend) Query(ctx context.Context, query string,
	env *ordereddict.Dict, limits QueryLimits) ([]*ordereddict.Dict, []string, error) {
	// The query user check's move into another org: the fake's
	// user() in that org, with a refusal as query() logs it.
	if query == orgUserQuery {
		org, _ := env.GetString("OrgId")
		name, _ := env.GetString("Name")
		details, err := fakeBackend{api: self.api, org: org}.Function(ctx, "user",
			args().Set("user", name))
		if errors.Is(err, ErrVQLDenied) || status.Code(err) == codes.PermissionDenied {
			return nil, []string{fmt.Sprintf(
				"ERROR:query: User %s does not have access to org %s (READ_RESULTS)", name, org)}, nil
		}
		if err != nil {
			return nil, nil, err
		}
		return roundTripRows([]*ordereddict.Dict{ordereddict.NewDict().Set("Result", details)}), nil, nil
	}
	// run_vql: through the fake's Query stream, as the relay would.
	return NewRelayVQL(func() api_proto.APIClient { return self.api },
		self.org, 0).Query(ctx, query, env, limits)
}

// The diagnostic fields the LSP endpoint returns.
type lspDiagnostic struct {
	Range struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
	} `json:"range"`
	Severity int    `json:"severity"`
	Message  string `json:"message"`
}

func severityName(s int) string {
	switch s {
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	}
	return "error"
}
