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

	"github.com/Velocidex/ordereddict"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	vjson "www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The query tier runs whatever VQL the model writes, as the API user.
// CheckTiers stops one process from having both the query tier and a
// tier that collects, but it can't see the API user's permissions:
// two processes can share one API user, and a query-only process can
// use a user that can collect. So the query tier also asks the server
// what its user may do: user() gives the caller's own permissions with
// its roles applied, in its org and, asked there, in each other org
// orgs() lists, which are those it can read results in.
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
// does not, in the order ApiClientACL declares them.
func beyondAPIRole(p *acl_proto.ApiClientACL) []string {
	return policyBeyondAPIRole(vjson.ConvertProtoToOrderedDict(p))
}

// policyBeyondAPIRole names every permission a policy, as user()
// gives it, grants that the api role does not, in the order the policy
// lists them. It goes by the policy's own keys, not the fields this
// build of ApiClientACL knows, so it also sees a permission added to
// a newer server. Roles are left out: the server has already applied
// them to the rest.
func policyBeyondAPIRole(policy *ordereddict.Dict) []string {
	extra := []string{}
	for _, name := range policy.Keys() {
		value, _ := policy.Get(name)
		name = strings.ToLower(name)
		if name == "roles" || queryUserAllowed[name] || !granted(value) {
			continue
		}
		extra = append(extra, name)
	}
	return extra
}

// granted is true for the value of a permission that grants it: true, or
// a non-empty list or string.
func granted(value any) bool {
	switch t := value.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case []string:
		return len(t) > 0
	}
	return true
}

// errNoPermissions is the server answering without the user's
// permissions: it drops the error when it can't work them out
// (vql/server/users). The check can't pass on that.
var errNoPermissions = errors.New("the server did not say what this user may do, " +
	"so run_vql can't check that it has only the api role")

// askQueryUser asks the server what the API user may do, in its own
// org and in every other org it can read results in: query(org_id=...)
// moves a query to any such org, and there the user's permissions in
// that org apply. It returns what is wrong with running the query
// tier as this user, or "" if nothing is. An org that won't say (a
// refusal) or is gone is left out; any other failure is an error.
func askQueryUser(ctx context.Context, backend Backend, names Settings) (
	problem string, err error) {

	result, err := backend("").Function(ctx, "whoami", args())
	if err != nil {
		return "", err
	}
	username, _ := result.(string)
	if username == "" {
		return "", fmt.Errorf("whoami() did not name the %s", names.User)
	}

	current, p, err := userPolicy(ctx, backend(""), username)
	if err != nil {
		return "", err
	}
	found := []string{}
	if extra := policyBeyondAPIRole(p); len(extra) > 0 {
		found = append(found, strings.Join(extra, ", "))
	}

	rows, err := backend("").Plugin(ctx, "orgs", args(), 0)
	if err != nil {
		return "", err
	}

	// An org that can't be asked is an error, unless the user already
	// has more than the api role somewhere: that is reason enough.
	var ask_err error
	for _, row := range rows {
		org_id, _ := row.GetString("OrgId")
		org_name, _ := row.GetString("Name")
		if org_id == "" || utils.CompareOrgIds(org_id, current) {
			continue
		}
		p, err := orgUserPolicy(ctx, backend(""), org_id, username)
		switch {
		case errors.Is(err, errCannotMoveThere), status.Code(err) == codes.NotFound:
			// query() can't move there, or the org is gone.
			continue
		case err != nil:
			// Name the org, and keep the code: wrap tells an
			// unreachable server from the server's own error by it.
			if ask_err == nil {
				ask_err = status.Errorf(status.Code(err),
					"checking what %s %s may do in org %s (%s): %s",
					names.User, username, org_name, org_id, status.Convert(err).Message())
			}
			continue
		}
		if extra := policyBeyondAPIRole(p); len(extra) > 0 {
			found = append(found, fmt.Sprintf("%s in org %s (%s)",
				strings.Join(extra, ", "), org_name, org_id))
		}
	}
	if len(found) == 0 {
		return "", ask_err
	}
	return fmt.Sprintf("%s: %s %s has more than the api role "+
		"(any_query, read_results): %s. run_vql runs any VQL the model writes, so it could "+
		"use those too, for example to collect from clients or start hunts (collect_client(), "+
		"hunt(), query(runas=...), query(org_id=...)) without the confirmations, OS check and "+
		"limits of the collect, hunt and server tools",
		names.EnableQuery, names.User, username, strings.Join(found, "; ")), nil
}

// askMCPOrgs, with names.RequireMCP, returns as no_mcp the orgs where
// the user has a permission but not mcp: run_vql can act in any org
// the user has a permission in (query(org_id=...), hunt(org_id=[...]),
// collect_client(org_id=...)). That is no matter of the api role, so
// allow_query_with_collect doesn't waive it: a user granted MCP in
// one org must not act in another through run_vql. If those orgs
// can't be found, the check fails.
func askMCPOrgs(ctx context.Context, names Settings,
	orgs_without_mcp OrgsWithoutMCP) (no_mcp string, err error) {
	if !names.RequireMCP {
		return "", nil
	}
	if orgs_without_mcp == nil {
		return "", errors.New("no check of the MCP permission in other orgs")
	}
	missing, err := orgs_without_mcp(ctx)
	if err != nil {
		return "", fmt.Errorf("checking the MCP permission in other orgs: %w", err)
	}
	if len(missing) == 0 {
		return "", nil
	}
	return fmt.Sprintf("%s: %s can act in org %s from run_vql "+
		"(query(org_id=...), hunt(org_id=[...]), collect_client(org_id=...)), "+
		"but has no MCP permission there. Grant mcp in those orgs, or "+
		"take the user out of them",
		names.EnableQuery, names.User, strings.Join(missing, ", ")), nil
}

// OrgsWithoutMCP names, as "name (id)", the orgs where the user has a
// permission but not mcp.
type OrgsWithoutMCP func(ctx context.Context) ([]string, error)

// userPolicy is a user's effective permissions, with its roles
// applied, in the caller's org, and that org's ID.
func userPolicy(ctx context.Context, caller VQLCaller, username string) (
	string, *ordereddict.Dict, error) {
	result, err := caller.Function(ctx, "user", args().Set("user", username))
	if err != nil {
		return "", nil, err
	}
	details, ok := result.(*ordereddict.Dict)
	if !ok {
		return "", nil, fmt.Errorf("user() returned %T", result)
	}
	org_id, _ := details.GetString("org_id")
	value, _ := details.Get("effective_policy")
	policy, ok := value.(*ordereddict.Dict)
	if !ok {
		return "", nil, errNoPermissions
	}
	return org_id, policy, nil
}

// orgUserQuery asks for the user's permissions in another org the way
// a model's query would get there: query(org_id=...) from the
// connection's own org, which needs only READ_RESULTS in that org.
// Asking the other org directly would need ANY_QUERY there too, and a
// refusal of that would hide an org the model can still reach.
const orgUserQuery = "SELECT Result FROM query(org_id=OrgId, env=dict(Name=Name), " +
	"query={SELECT user(user=Name) AS Result FROM scope()})"

// errCannotMoveThere is query() refusing to move into the org.
var errCannotMoveThere = errors.New("query() can't move into this org")

// orgUserPolicy is the user's effective permissions in another org.
func orgUserPolicy(ctx context.Context, caller VQLCaller, org_id, username string) (
	*ordereddict.Dict, error) {
	rows, logs, err := caller.Query(ctx, orgUserQuery, ordereddict.NewDict().
		Set("OrgId", org_id).Set("Name", username), QueryLimits{MaxRows: 1,
		Purpose: "checking the query tier's user"})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		for _, line := range logs {
			// query()'s own refusal (vql/tools/query.go).
			if strings.Contains(line, "does not have access to org") {
				return nil, errCannotMoveThere
			}
		}
		if len(logs) > 0 {
			return nil, errors.New(logs[0])
		}
		return nil, errors.New("query() gave no answer")
	}
	value, _ := rows[0].Get("Result")
	details, ok := value.(*ordereddict.Dict)
	if !ok {
		return nil, errNoPermissions
	}
	value, _ = details.Get("effective_policy")
	policy, ok := value.(*ordereddict.Dict)
	if !ok {
		return nil, errNoPermissions
	}
	return policy, nil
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
func CheckQueryUser(ctx context.Context, backend Backend, allow bool) (
	warning string, err error) {
	return CheckQueryUserFor(ctx, backend, allow, CLISettings, nil)
}

// CheckQueryUserFor is CheckQueryUser, naming the settings as names
// does.
func CheckQueryUserFor(ctx context.Context, backend Backend, allow bool,
	names Settings, orgs_without_mcp OrgsWithoutMCP) (warning string, err error) {
	no_mcp, mcp_err := askMCPOrgs(ctx, names, orgs_without_mcp)
	problem, err := askQueryUser(ctx, backend, names)
	if allow {
		// allow waives the api role check, and its failures, but
		// not the MCP permission.
		err = nil
	}
	if mcp_err != nil {
		err = mcp_err
	}
	switch {
	case no_mcp != "":
		return "", errors.New(no_mcp)
	case problem != "" && !allow:
		return "", fmt.Errorf("%s%s", problem, queryUserAdvice(names))
	case err != nil && (ctx.Err() != nil || isTransportError(err)):
		return "", nil
	case err != nil:
		return fmt.Sprintf("warning: %s: could not check what the %s "+
			"may do, so run_vql runs no query until it can: %s.", names.EnableQuery, names.User,
			status.Convert(err).Message()), nil
	case problem == "":
		return "", nil
	}
	return "warning: " + problem + " (allowed by " + names.Allow + ").", nil
}

// queryUserRecheck is how long run_vql keeps the server's answer: a
// role granted to the API user later is seen within this time.
var queryUserRecheck = 5 * time.Minute

// checkQueryUser is CheckQueryUser for run_vql: no query runs until
// the server has said what the API user may do. The answer is kept
// for queryUserRecheck; a failed ask is tried again on the next call.
func (self *Server) checkQueryUser(ctx context.Context) error {
	names := self.opts.Settings
	// The frontend checks the MCP permission on every request, so a
	// grant taken away takes effect at once: the other orgs are
	// checked as often. The check reads the ACLs, so it is cheap.
	no_mcp, err := askMCPOrgs(ctx, names, self.opts.OrgsWithoutMCP)
	if err != nil {
		return err
	}
	if no_mcp != "" {
		return fmt.Errorf("run_vql is refused: %s", no_mcp)
	}

	if self.opts.AllowQueryWithCollect {
		return nil
	}
	self.query_user.Lock()
	defer self.query_user.Unlock()
	if !self.query_user.checked.IsZero() && time.Since(self.query_user.checked) < queryUserRecheck {
		return self.query_user.err
	}
	problem, err := askQueryUser(ctx, self.backend, names)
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
