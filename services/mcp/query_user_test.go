package mcp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"www.velocidex.com/golang/velociraptor/acls"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
)

// The api role passes, and so does less; every other permission is
// refused, one at a time, each named as acl grant takes it.
func TestOnlyTheAPIRolePasses(t *testing.T) {
	for _, role := range []string{"api", "reader"} {
		p := &acl_proto.ApiClientACL{}
		require.NoError(t, acls.GetRolePermissions(nil, []string{role}, p))
		assert.Empty(t, beyondAPIRole(p), role)
	}
	for _, role := range []string{"analyst", "investigator", "administrator", "artifact_writer", "org_admin"} {
		p := &acl_proto.ApiClientACL{}
		require.NoError(t, acls.GetRolePermissions(nil, []string{role}, p))
		assert.NotEmpty(t, beyondAPIRole(p), role)
	}
	p := &acl_proto.ApiClientACL{}
	require.NoError(t, acls.GetRolePermissions(nil, []string{"analyst"}, p))
	assert.Equal(t, []string{"label_clients", "notebook_editor", "prepare_results"}, beyondAPIRole(p))

	// Every field of the message, those added later included.
	checked := 0
	fields := (&acl_proto.ApiClientACL{}).ProtoReflect().Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		name := string(f.Name())
		if name == "roles" {
			continue
		}
		p := &acl_proto.ApiClientACL{AnyQuery: true, ReadResults: true}
		m := p.ProtoReflect()
		switch {
		case f.IsList() && f.Kind() == protoreflect.StringKind:
			m.Mutable(f).List().Append(protoreflect.ValueOfString("Server.Internal.Label"))
		case f.Kind() == protoreflect.BoolKind:
			m.Set(f, protoreflect.ValueOfBool(true))
		default:
			t.Fatalf("ApiClientACL.%s is new: decide how the query tier treats it", name)
		}
		// mcp only lets the user into the frontend's MCP service.
		if name == "any_query" || name == "read_results" || name == "mcp" {
			assert.Empty(t, beyondAPIRole(p), name)
			api := newFake()
			api.permissions = p
			_, err := CheckQueryUser(context.Background(), fakeBackendFor(api), false)
			assert.NoError(t, err, name)
			continue
		}
		assert.Equal(t, []string{name}, beyondAPIRole(p))

		api := newFake()
		api.permissions = p
		_, err := CheckQueryUser(context.Background(), fakeBackendFor(api), false)
		assert.ErrorContains(t, err, "(any_query, read_results): "+name+".")
		checked++
	}
	assert.GreaterOrEqual(t, checked, 21)

	// A permission this build doesn't know, from a newer server.
	assert.Equal(t, []string{"collect_client", "something_new"}, policyBeyondAPIRole(
		ordereddict.NewDict().Set("read_results", true).Set("any_query", true).
			Set("mcp", true).Set("collect_client", true).Set("artifact_writer", false).
			Set("roles", []any{"x"}).Set("something_new", true)))
}

// At start: a query user with more than the api role is refused, or warned about
// with --allow_query_with_collect; a server that can't be asked lets
// the process start, and run_vql asks later.
func TestCheckQueryUser(t *testing.T) {
	ctx := context.Background()
	api := newFake()

	warning, err := CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Empty(t, warning)

	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, CollectClient: true, StartHunt: true}
	_, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.ErrorContains(t, err, "--enable query: API user mcp-test has more than the api role "+
		"(any_query, read_results): collect_client, start_hunt.")
	assert.ErrorContains(t, err, "its own API user that has only the api role (config api_client --role api)")
	assert.ErrorContains(t, err, "--allow_query_with_collect")

	warning, err = CheckQueryUser(ctx, fakeBackendFor(api), true)
	require.NoError(t, err)
	assert.Contains(t, warning, "warning: --enable query: API user mcp-test has more than the api role")
	assert.Contains(t, warning, "(allowed by --allow_query_with_collect)")

	// query(runas=...) runs as a user that may collect.
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, Impersonation: true}
	_, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.ErrorContains(t, err, "read_results): impersonation.")

	api.down = true
	warning, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Empty(t, warning)
}

// query(org_id=...) moves a query to another org, where the user's
// permissions there apply: those count too.
func TestCheckQueryUserLooksAtEveryOrg(t *testing.T) {
	ctx := context.Background()
	api := newFake()
	api.orgs = []*api_proto.OrgRecord{
		{Id: "O1", Name: "Second"}, {Id: "O2", Name: "Closed"}, {Id: "O3", Name: "Gone"}}
	api.orgRoles = map[string][]string{"root": {"COLLECT_CLIENT"},
		"O1": {"READ_RESULTS", "COLLECT_CLIENT", "START_HUNT"}}
	api.orgErr = map[string]error{
		// Not allowed to ask: not allowed to move a query there either.
		"O2": status.Error(codes.PermissionDenied, "User is not allowed to access org O2."),
		"O3": status.Error(codes.NotFound, "Not Found"),
	}

	_, err := CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.ErrorContains(t, err, "(any_query, read_results): collect_client, start_hunt in org Second (O1).")
	assert.NotContains(t, err.Error(), "Closed")
	assert.NotContains(t, err.Error(), "root", "the user's own org comes from its traits")

	// An org that can't be asked for another reason can't pass.
	api.orgRoles["O1"] = nil
	api.orgErr["O2"] = status.Error(codes.Unavailable, "error reading from server: EOF")
	s := newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))

	api.orgErr["O2"] = nil
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
}

// In the frontend's MCP service the MCP permission is granted per org,
// so the query tier needs it in every org where the user has a
// permission: run_vql can act in any of them. allow_query_with_collect
// doesn't waive that. velociraptor mcp has no MCP permission to check.
func TestQueryTierNeedsMCPInEveryOrg(t *testing.T) {
	ctx := context.Background()
	api := newFake()
	var missing []string
	orgs := func(ctx context.Context) ([]string, error) { return missing, nil }
	missing = []string{"Second (O1)"}

	for _, allow := range []bool{false, true} {
		_, err := CheckQueryUserFor(ctx, fakeBackendFor(api), allow, ConfigSettings, orgs)
		require.ErrorContains(t, err, "MCP.enable query: user can act in org "+
			"Second (O1) from run_vql (query(org_id=...), hunt(org_id=[...]), "+
			"collect_client(org_id=...)), but has no MCP permission there.")
	}
	warning, err := CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Empty(t, warning)

	// run_vql checks again, with allow_query_with_collect too.
	s := newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{
		Settings: ConfigSettings, AllowQueryWithCollect: true, OrgsWithoutMCP: orgs})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.ErrorContains(t, err, "run_vql is refused: MCP.enable query: user can act in org Second (O1)")

	// Each run_vql asks again: a grant made or taken away counts at
	// once, in a session already open.
	missing = nil
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	missing = []string{"Second (O1)"}
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.ErrorContains(t, err, "run_vql is refused")

	missing = nil
	warning, err = CheckQueryUserFor(ctx, fakeBackendFor(api), false, ConfigSettings, orgs)
	require.NoError(t, err)
	assert.Empty(t, warning)
}

// If the orgs without mcp can't be found, the check fails, with
// allow_query_with_collect and a user with more than the api role too:
// the session starts with a warning that says why, and run_vql refuses
// until they can.
func TestQueryTierMCPCheckFailsClosed(t *testing.T) {
	ctx := context.Background()
	api := newFake()
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, ReadResults: true,
		CollectClient: true, Mcp: true}
	fail := true
	orgs := func(ctx context.Context) ([]string, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return nil, nil
	}

	warning, err := CheckQueryUserFor(ctx, fakeBackendFor(api), true, ConfigSettings, orgs)
	require.NoError(t, err)
	assert.Contains(t, warning, "could not check what the user may do, so run_vql runs no query until it can")
	assert.Contains(t, warning, "checking the MCP permission in other orgs: boom")

	s := newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{
		Settings: ConfigSettings, AllowQueryWithCollect: true, OrgsWithoutMCP: orgs})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.ErrorContains(t, err, "boom")

	// With no way to check, run_vql refuses too.
	s = newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{
		Settings: ConfigSettings, AllowQueryWithCollect: true})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.ErrorContains(t, err, "no check of the MCP permission in other orgs")

	fail = false
	s = newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{
		Settings: ConfigSettings, AllowQueryWithCollect: true, OrgsWithoutMCP: orgs})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)

	// allow_query_with_collect waives the api role check, and its
	// failures: only the MCP permission is checked.
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, ReadResults: true, Mcp: true}
	api.orgs = []*api_proto.OrgRecord{{Id: "O1", Name: "Second"}}
	api.orgErr = map[string]error{"O1": status.Error(codes.Internal, "boom")}
	s = newVQLServer(&fakeVQL{fakeAPI: api, diagnostics: "[]"}, Options{
		Settings: ConfigSettings, AllowQueryWithCollect: true, OrgsWithoutMCP: orgs})
	_, err = s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	warning, err = CheckQueryUserFor(ctx, fakeBackendFor(api), true, ConfigSettings, orgs)
	require.NoError(t, err)
	assert.Empty(t, warning)
}

// A server that answers without the user's permissions can't pass the
// check: it drops the error when it can't work them out.
func TestQueryUserWithoutPermissionsIsRefused(t *testing.T) {
	api := newVQLFake()
	api.noPermissions = true
	s := newVQLServer(api, Options{})
	for i := 0; i < 2; i++ {
		_, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
		require.ErrorContains(t, err, "run_vql is refused: the server did not say what this user may do")
	}
	assert.Empty(t, api.queries)
	assert.Equal(t, 2, api.traitsCalls, "asked again each time")
}

// A permission granted later is seen once the answer is old.
func TestQueryUserIsCheckedAgain(t *testing.T) {
	recheck := queryUserRecheck
	defer func() { queryUserRecheck = recheck }()
	queryUserRecheck = 20 * time.Millisecond

	api := newVQLFake()
	s := newVQLServer(api, Options{})
	_, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)

	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, CollectClient: true}
	_, err = s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err, "the answer is kept for a while")

	time.Sleep(30 * time.Millisecond)
	_, err = s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
	require.ErrorContains(t, err, "read_results): collect_client.")
}

// run_vql runs no query as a user that can collect, and asks once.
func TestRunVQLRefusesAQueryUserThatCanCollect(t *testing.T) {
	api := newVQLFake()
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, CollectClient: true}
	s := newVQLServer(api, Options{})
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		_, err := s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
		require.ErrorContains(t, err, "run_vql is refused: --enable query: API user mcp-test has more than the api role")
	}
	assert.Empty(t, api.queries, "ran a query as a user that can collect")
	assert.Equal(t, 1, api.traitsCalls, "the answer is kept")

	// With --allow_query_with_collect it runs, without asking.
	api.traitsCalls = 0
	s = newVQLServer(api, Options{AllowQueryWithCollect: true})
	_, err := s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	assert.Len(t, api.queries, 1)
	assert.Zero(t, api.traitsCalls)
}

// A user with the api role runs queries, and is asked about once.
func TestRunVQLAsksAboutTheUserOnce(t *testing.T) {
	api := newVQLFake()
	s := newVQLServer(api, Options{})
	for i := 0; i < 3; i++ {
		_, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
		require.NoError(t, err)
	}
	assert.Len(t, api.queries, 3)
	assert.Equal(t, 1, api.traitsCalls)
}

// If the server can't say what the user may do, no query runs; the
// next call asks again.
func TestRunVQLAsksAgainAfterAFailedAsk(t *testing.T) {
	api := newVQLFake()
	api.traitsErr = status.Error(codes.Unavailable, "error reading from server: EOF")
	session := connectVQL(t, api, Options{})

	res := callTool(t, session, "run_vql", map[string]any{"query": "SELECT * FROM info()"})
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "can't reach the Velociraptor server")
	assert.Empty(t, api.queries)

	api.traitsErr = nil
	res = callTool(t, session, "run_vql", map[string]any{"query": "SELECT * FROM info()"})
	assert.False(t, res.IsError, toolText(t, res))
	assert.Len(t, api.queries, 1)
	assert.Equal(t, 2, api.traitsCalls)
}

// A server that answers but can't be checked is shown at start, not
// only later in run_vql; an unreachable one is not, and with
// --allow_query_with_collect nothing is checked later, so nothing is
// shown.
func TestCheckQueryUserWarnsWhenTheCheckFails(t *testing.T) {
	ctx := context.Background()
	api := newFake()
	api.noPermissions = true
	warning, err := CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Contains(t, warning, "warning: --enable query: could not check what the API user may do")
	assert.Contains(t, warning, "the server did not say what this user may do")

	api = newFake()
	api.orgs = []*api_proto.OrgRecord{{Id: "O2", Name: "Gone"}}
	api.orgErr = map[string]error{"O2": status.Error(codes.Unavailable, "Org not found")}
	warning, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Contains(t, warning, "in org Gone (O2): Org not found")

	warning, err = CheckQueryUser(ctx, fakeBackendFor(api), true)
	require.NoError(t, err)
	assert.Empty(t, warning, "with the flag, run_vql doesn't check, so there is nothing to warn about")

	api.down = true
	warning, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.NoError(t, err)
	assert.Empty(t, warning, "an unreachable server is checked later")
}

// run_vql says which org's check failed, and a user with more than
// the api role is refused even when another org can't be asked.
func TestQueryUserOrgErrors(t *testing.T) {
	ctx := context.Background()
	api := newVQLFake()
	api.orgs = []*api_proto.OrgRecord{{Id: "O2", Name: "Gone"}}
	api.orgErr = map[string]error{"O2": status.Error(codes.Unavailable, "Org not found")}
	s := newVQLServer(api, Options{})
	_, err := s.runVQL(ctx, RunVQLIn{Query: "SELECT * FROM info()"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "checking what API user mcp-test may do in org Gone (O2): Org not found")
	assert.Equal(t, codes.Unavailable, status.Code(err), "the code is kept for wrap")
	assert.Empty(t, api.queries)

	// Through the MCP: the server is up, so it's the server's own
	// error, with the org named, not "can't reach the server".
	session := connectVQL(t, api, Options{})
	res := callTool(t, session, "run_vql", map[string]any{"query": "SELECT * FROM info()"})
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "in org Gone (O2): Org not found")
	assert.NotContains(t, toolText(t, res), "can't reach")

	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, ReadResults: true, CollectClient: true}
	_, err = CheckQueryUser(ctx, fakeBackendFor(api), false)
	require.ErrorContains(t, err, "(any_query, read_results): collect_client.")
}
