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
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The query tier runs whatever VQL the model writes, as the API user.
// CheckTiers stops one process from having both the query tier and a
// tier that collects, but it can't see the API user's permissions:
// two processes can share one API user, and a query-only process can
// use a user that can collect. So the query tier also asks the server
// what its user may do: GetUserUITraits, which the GUI calls for every
// user, gives the caller's own permissions with its roles applied, and
// GetUserRoles gives them in each other org the user belongs to.
//
// The rule is the built-in api role: any_query and read_results, and
// nothing else. VQL can reach almost every permission, directly or not:
// collect_client() and hunt() collect, labeling a client puts it into
// hunts that target the label, artifact_set() changes what runs on
// clients, query(runas=...) runs as another user, and the admin
// permissions grant the rest. Listing the risky ones missed some, so
// everything beyond the api role is refused, permissions added to
// Velociraptor later among them.

// queryUserAllowed is the api role (acls.GetRolePermissions), by the
// ApiClientACL field names that acl grant takes, plus mcp: it only
// lets the user into the frontend's MCP service, and VQL can't use it.
var queryUserAllowed = map[string]bool{
	"any_query": true, "read_results": true, "mcp": true}

// beyondAPIRole names every permission p grants that the api role
// does not, in the order ApiClientACL declares them. It goes through
// the message's fields, so it also sees ones added after this was
// written. Roles are left out: the server has already applied them to
// the other fields.
func beyondAPIRole(p *acl_proto.ApiClientACL) []string {
	extra := []string{}
	m := p.ProtoReflect()
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		name := string(f.Name())
		if name == "roles" || queryUserAllowed[name] || !m.Has(f) {
			continue
		}
		extra = append(extra, name)
	}
	return extra
}

// namesBeyondAPIRole is beyondAPIRole for a list of permission names,
// as GetUserRoles gives them (acls.DescribePermissions), in lower case.
func namesBeyondAPIRole(names []string) []string {
	extra := []string{}
	for _, name := range names {
		name = strings.ToLower(name)
		if !queryUserAllowed[name] {
			extra = append(extra, name)
		}
	}
	return extra
}

// errNoPermissions is the server answering without the user's
// permissions: it drops the error when it can't work them out
// (api.GetUserUITraits). The check can't pass on that.
var errNoPermissions = errors.New("the server did not say what this API user may do, " +
	"so run_vql can't check that it has only the api role")

// askQueryUser asks the server what the API user may do, in its own
// org and in every other org it belongs to: query(org_id=...) moves a
// query to any org where the user can read results, and there the
// user's permissions in that org apply. It returns what is wrong with
// running the query tier as this user, or "" if nothing is. An org
// that won't say (PermissionDenied) is one the user can't move a query
// to either, so it is left out; any other failure is an error.
func askQueryUser(ctx context.Context, api api_proto.APIClient, names Settings) (string, error) {
	user, err := api.GetUserUITraits(ctx, &emptypb.Empty{})
	if err != nil {
		return "", err
	}
	p := user.GetInterfaceTraits().GetPermissions()
	if p == nil {
		return "", errNoPermissions
	}
	found := []string{}
	if extra := beyondAPIRole(p); len(extra) > 0 {
		found = append(found, strings.Join(extra, ", "))
	}

	// An org that can't be asked is an error, unless the user already
	// has more than the api role somewhere: that is reason enough.
	var ask_err error
	current := user.GetInterfaceTraits().GetOrg()
	for _, org := range user.GetOrgs() {
		if utils.CompareOrgIds(org.GetId(), current) {
			continue
		}
		roles, err := api.GetUserRoles(ctx, &api_proto.UserRequest{
			Name: user.GetUsername(), Org: org.GetId()})
		switch status.Code(err) {
		case codes.OK:
		case codes.PermissionDenied, codes.NotFound:
			continue
		default:
			// Name the org, and keep the code: wrap tells an
			// unreachable server from the server's own error by it.
			if ask_err == nil {
				ask_err = status.Errorf(status.Code(err),
					"checking what API user %s may do in org %s (%s): %s",
					user.GetUsername(), org.GetName(), org.GetId(),
					status.Convert(err).Message())
			}
			continue
		}
		if extra := namesBeyondAPIRole(roles.GetEffectivePermissions()); len(extra) > 0 {
			found = append(found, fmt.Sprintf("%s in org %s (%s)",
				strings.Join(extra, ", "), org.GetName(), org.GetId()))
		}
	}
	if len(found) == 0 {
		return "", ask_err
	}
	return fmt.Sprintf("%s: API user %s has more than the api role "+
		"(any_query, read_results): %s. run_vql runs any VQL the model writes, so it could "+
		"use those too, for example to collect from clients or start hunts (collect_client(), "+
		"hunt(), query(runas=...), query(org_id=...)) without the confirmations, OS check and "+
		"limits of the collect, hunt and server tools",
		names.EnableQuery, user.GetUsername(), strings.Join(found, "; ")), nil
}

// queryUserAdvice is what to do about a query user with more than the
// api role.
func queryUserAdvice(names Settings) string {
	return fmt.Sprintf(". %s, or %s %s to allow this anyway",
		names.APIRoleUser, names.AllowVerb, names.Allow)
}

// CheckQueryUser asks the server what the API user may do, for a
// velociraptor mcp with the query tier. It refuses a user with more
// than the api role, unless allow is set: then it returns a warning
// to show instead. If the server can't be reached, it returns neither,
// and run_vql asks before its first query. If the server answers but
// the check fails, it warns: run_vql will refuse until the check
// passes, and the operator should know why before then.
func CheckQueryUser(ctx context.Context, api api_proto.APIClient, allow bool) (
	warning string, err error) {
	return CheckQueryUserFor(ctx, api, allow, CLISettings)
}

// CheckQueryUserFor is CheckQueryUser, naming the settings as names
// does.
func CheckQueryUserFor(ctx context.Context, api api_proto.APIClient, allow bool,
	names Settings) (warning string, err error) {
	problem, err := askQueryUser(ctx, api, names)
	switch {
	case err != nil && (allow || ctx.Err() != nil || isTransportError(err)):
		return "", nil
	case err != nil:
		return fmt.Sprintf("warning: %s: could not check what the API user "+
			"may do, so run_vql runs no query until it can: %s.", names.EnableQuery,
			status.Convert(err).Message()), nil
	case problem == "":
		return "", nil
	case allow:
		return "warning: " + problem + " (allowed by " + names.Allow + ").", nil
	}
	return "", fmt.Errorf("%s%s", problem, queryUserAdvice(names))
}

// queryUserRecheck is how long run_vql keeps the server's answer: a
// role granted to the API user later is seen within this time.
var queryUserRecheck = 5 * time.Minute

// checkQueryUser is CheckQueryUser for run_vql: no query runs until
// the server has said what the API user may do. The answer is kept
// for queryUserRecheck; a failed ask is tried again on the next call.
func (self *Server) checkQueryUser(ctx context.Context) error {
	if self.opts.AllowQueryWithCollect {
		return nil
	}
	self.query_user.Lock()
	defer self.query_user.Unlock()
	if !self.query_user.checked.IsZero() && time.Since(self.query_user.checked) < queryUserRecheck {
		return self.query_user.err
	}
	names := self.opts.Settings
	problem, err := askQueryUser(ctx, self.api(), names)
	if errors.Is(err, errNoPermissions) {
		return fmt.Errorf("run_vql is refused: %w%s", err, queryUserAdvice(names))
	}
	if err != nil {
		return err
	}
	self.query_user.checked = time.Now()
	self.query_user.err = nil
	if problem != "" {
		self.query_user.err = fmt.Errorf("run_vql is refused: %s%s", problem, queryUserAdvice(names))
	}
	return self.query_user.err
}
