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
	"errors"
	"fmt"

	"github.com/Velocidex/ordereddict"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/status"
	"www.velocidex.com/golang/velociraptor/acls"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The operator sets this server's tiers, confirmations and limits
// when starting it; the Velociraptor server decides what its user may
// do. A call works only if both allow it. get_policy shows both
// halves, so a model (or the person reading along) can see why a
// tool is missing or a call was refused without reading the command
// line or the server's ACLs.

type PolicyIn struct{}

type PolicyOut struct {
	// This MCP server's own settings.
	Tiers         []TierOut     `json:"tiers"`
	Confirmations Confirmations `json:"confirmations"`
	// The query tier refuses to run as a user that can do more than
	// the api role (any_query and read_results), unless the operator
	// allowed it. Named without the tool, which this connection may
	// lack.
	QueryUserMayCollect bool   `json:"query_tier_user_may_collect"`
	Limits              Limits `json:"limits"`

	// What the Velociraptor server says its user may do.
	User        string   `json:"user,omitempty"`
	Org         string   `json:"org,omitempty"`
	Roles       []string `json:"roles,omitempty"`
	Permissions []string `json:"permissions,omitempty"`

	Note string `json:"note"`
}

type TierOut struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Gives   string `json:"gives"`
}

type Confirmations struct {
	Force     bool `json:"force_asks_user"`
	StartHunt bool `json:"start_hunt_asks_user"`
}

type Limits struct {
	MaxPageRows           uint64  `json:"max_page_rows"`
	MaxReplyBytes         int     `json:"max_reply_bytes"`
	CollectMaxRows        uint64  `json:"collect_max_rows"`
	CollectMaxUploadBytes uint64  `json:"collect_max_upload_bytes"`
	CollectTimeoutSeconds uint64  `json:"collect_timeout_seconds"`
	CollectCPULimit       float32 `json:"collect_cpu_limit_percent"`
	CallTimeoutSeconds    float64 `json:"call_timeout_seconds"`
}

// tierGives says what each tier lets the model do, in the order they
// are listed. It names no tools: a reply must not send the model to a
// tool this connection lacks, and the tiers that are off are listed
// too.
var tierGives = []struct{ name, gives string }{
	{TierRead, "read clients, artifacts, collections, hunts and results, and check VQL"},
	{TierCollect, "collect artifacts on one client, and cancel those collections"},
	{TierHunt, "create, start and stop hunts across many clients"},
	{TierQuery, "run VQL on the server, like a notebook cell"},
	{TierServer, "run server artifacts on the Velociraptor server"},
}

const policyNote = "A call works only if both this MCP server's settings " +
	"and the user's permissions allow it. The Velociraptor server checks " +
	"the permissions on every call; an artifact may also require more " +
	"(see get_artifact's required_permissions)."

func (self *Server) addPolicyTools(server *sdk.Server) {
	sdk.AddTool(server, &sdk.Tool{
		Name: "get_policy",
		Description: "What this MCP server lets you do: which tool tiers are on, " +
			"whether forcing a collection and starting a hunt ask the user to confirm, " +
			"whether the query tier may run as a user that can collect, the limits on pages, replies and " +
			"collections, and the Velociraptor user's own roles and permissions. " +
			"Use it to see why a tool is missing or a call was refused.",
		Annotations: readOnly("Get policy"),
	}, wrap(self, "get_policy", self.getPolicy))
}

func (self *Server) getPolicy(ctx context.Context, in PolicyIn) (PolicyOut, error) {
	opts := self.opts
	out := PolicyOut{
		Confirmations: Confirmations{
			Force:     !opts.ForceWithoutConfirmation,
			StartHunt: !opts.StartHuntWithoutConfirmation,
		},
		QueryUserMayCollect: opts.AllowQueryWithCollect,
		Limits: Limits{
			MaxPageRows:           opts.MaxPageRows,
			MaxReplyBytes:         opts.MaxReplyBytes,
			CollectMaxRows:        opts.CollectMaxRows,
			CollectMaxUploadBytes: opts.CollectMaxUploadBytes,
			CollectTimeoutSeconds: opts.CollectTimeout,
			CollectCPULimit:       opts.CollectCPULimit,
			CallTimeoutSeconds:    opts.CallTimeout.Seconds(),
		},
		Note: policyNote,
	}
	for _, t := range tierGives {
		out.Tiers = append(out.Tiers, TierOut{
			Name:    t.name,
			Enabled: t.name == TierRead || opts.Tiers[t.name],
			Gives:   t.gives,
		})
	}

	// This server's own settings are worth having even when the
	// Velociraptor server can't be asked, so its failure goes in the
	// note rather than failing the call.
	user, details, err := self.callerDetails(ctx)
	if err != nil {
		out.Note += " Could not ask the Velociraptor server for the user's permissions: " +
			status.Convert(err).Message()
		return out, nil
	}
	out.User = user
	org_id, _ := details.GetString("org_id")
	out.Org = utils.NormalizedOrgId(org_id)
	value, _ := details.Get("effective_policy")
	p := &acl_proto.ApiClientACL{}
	if utils.IsNil(value) || decodeProto(value, p) != nil {
		out.Note += " The Velociraptor server did not say what the user may do."
		return out, nil
	}
	// The server's own identity has every permission, but its policy
	// says only super_user, which DescribePermissions doesn't name.
	if p.GetSuperUser() {
		out.Permissions = []string{"SUPER_USER"}
		out.Note += " The user is the server's own superuser identity: " +
			"it passes every permission check."
		return out, nil
	}
	// The effective policy has the roles applied; user() gives the
	// roles themselves beside it.
	out.Roles, _ = details.GetStrings("roles")
	out.Permissions = acls.DescribePermissions(p)
	return out, nil
}

// callerDetails is the user this connection runs as, and what user()
// says about them in this connection's org.
func (self *Server) callerDetails(ctx context.Context) (
	string, *ordereddict.Dict, error) {
	result, err := self.vql().Function(ctx, "whoami", args())
	if err != nil {
		return "", nil, err
	}
	user, _ := result.(string)
	if user == "" {
		return "", nil, errors.New("whoami() did not name the user")
	}
	result, err = self.vql().Function(ctx, "user", args().Set("user", user))
	if err != nil {
		return "", nil, err
	}
	details, ok := result.(*ordereddict.Dict)
	if !ok {
		return "", nil, fmt.Errorf("user() returned %T", result)
	}
	return user, details, nil
}
