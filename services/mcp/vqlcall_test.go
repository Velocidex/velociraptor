package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	_ "www.velocidex.com/golang/velociraptor/vql/parsers"
	_ "www.velocidex.com/golang/velociraptor/vql/server"
	_ "www.velocidex.com/golang/velociraptor/vql/server/clients"
	_ "www.velocidex.com/golang/velociraptor/vql/server/flows"
)

// ----------------------------------------------------- In process

type LocalVQLTest struct {
	test_utils.TestSuite
}

func (self *LocalVQLTest) as(user string, policy *acl_proto.ApiClientACL) VQLCaller {
	principal := utils.GetSuperuserName(self.ConfigObj)
	require.NoError(self.T(), services.SetPolicy(self.ConfigObj, principal, user, policy))
	return NewLocalVQL("root", user)
}

// A plugin's rows come back as dicts, run as the user.
func (self *LocalVQLTest) TestPluginRows() {
	self.CreateClient("C.1234")
	reader := self.as("reader", &acl_proto.ApiClientACL{ReadResults: true})

	rows, err := reader.Plugin(self.Ctx, "clients",
		ordereddict.NewDict().Set("client_id", "C.1234"), 0)
	require.NoError(self.T(), err)
	require.Len(self.T(), rows, 1)
	id, _ := rows[0].GetString("client_id")
	assert.Equal(self.T(), "C.1234", id)
}

// A plugin call that runs out of time fails, rather than returning the
// rows read so far as the whole answer.
func (self *LocalVQLTest) TestTimeout() {
	self.CreateClient("C.1234")
	reader := self.as("reader", &acl_proto.ApiClientACL{ReadResults: true})

	ctx, cancel := context.WithTimeout(self.Ctx, 0)
	defer cancel()
	<-ctx.Done()

	rows, err := reader.Plugin(ctx, "clients",
		ordereddict.NewDict().Set("client_id", "C.1234"), 0)
	assert.ErrorIs(self.T(), err, context.DeadlineExceeded)
	assert.Empty(self.T(), rows)
}

// A user without the permission gets an error naming the refusal,
// not an empty answer.
func (self *LocalVQLTest) TestDenied() {
	nobody := self.as("nobody", &acl_proto.ApiClientACL{})

	_, err := nobody.Plugin(self.Ctx, "clients", nil, 0)
	require.Error(self.T(), err)
	assert.True(self.T(), errors.Is(err, ErrVQLDenied), err.Error())
}

// A function that logs an error and returns nothing fails the call
// with what it logged.
func (self *LocalVQLTest) TestFunctionError() {
	admin := self.as("admin", &acl_proto.ApiClientACL{Roles: []string{"administrator"}})

	_, err := admin.Function(self.Ctx, "collect_client",
		ordereddict.NewDict().Set("client_id", "C.1234"))
	require.Error(self.T(), err)
	assert.Contains(self.T(), err.Error(), "collect_client:")
}

// Arguments are data: text that would end the query and start
// another one is only a search string.
func (self *LocalVQLTest) TestArgumentsAreData() {
	self.CreateClient("C.1234")
	reader := self.as("reader", &acl_proto.ApiClientACL{ReadResults: true})

	rows, err := reader.Plugin(self.Ctx, "clients",
		ordereddict.NewDict().Set("client_id", `C.1234") SELECT * FROM info() --`), 0)
	require.NoError(self.T(), err)
	assert.Empty(self.T(), rows)
}

func (self *LocalVQLTest) TestMaxRows() {
	self.CreateClient("C.1234")
	for _, id := range []string{"F.1", "F.2", "F.3"} {
		self.CreateFlow("C.1234", id)
	}
	reader := self.as("reader", &acl_proto.ApiClientACL{ReadResults: true})

	all, err := reader.Plugin(self.Ctx, "flows",
		ordereddict.NewDict().Set("client_id", "C.1234"), 0)
	require.NoError(self.T(), err)
	require.Len(self.T(), all, 3)

	rows, err := reader.Plugin(self.Ctx, "flows",
		ordereddict.NewDict().Set("client_id", "C.1234"), 2)
	require.NoError(self.T(), err)
	assert.Len(self.T(), rows, 2)
}

func TestLocalVQL(t *testing.T) {
	suite.Run(t, &LocalVQLTest{})
}

// Only a name goes into the query text, so only names pass.
func TestVQLNameChecked(t *testing.T) {
	caller := NewLocalVQL("root", "x")
	for _, name := range []string{"", "Clients", "clients()", "clients(x=1) ", "info() --"} {
		_, err := caller.Plugin(context.Background(), name, nil, 0)
		assert.ErrorContains(t, err, "not a VQL plugin or function name", name)
	}
}

// --------------------------------------------------------- Relayed

// queryAPI records the Query request and answers with canned parts.
type queryAPI struct {
	api_proto.APIClient
	request *actions_proto.VQLCollectorArgs
	parts   []*actions_proto.VQLResponse
}

func (self *queryAPI) Query(ctx context.Context, in *actions_proto.VQLCollectorArgs,
	opts ...grpc.CallOption) (api_proto.API_QueryClient, error) {
	self.request = in
	return &queryStream{parts: self.parts}, nil
}

type queryStream struct {
	grpc.ClientStream
	parts []*actions_proto.VQLResponse
}

func (self *queryStream) Recv() (*actions_proto.VQLResponse, error) {
	if len(self.parts) == 0 {
		return nil, io.EOF
	}
	part := self.parts[0]
	self.parts = self.parts[1:]
	return part, nil
}

func relayTo(api *queryAPI, org string) VQLCaller {
	return NewRelayVQL(func() api_proto.APIClient { return api }, org, 30)
}

// The request carries the org, the arguments as JSON in an env
// variable, and a query that only names the plugin.
func TestRelayRequest(t *testing.T) {
	api := &queryAPI{parts: []*actions_proto.VQLResponse{
		{JSONLResponse: `{"client_id":"C.1"}` + "\n" + `{"client_id":"C.2"}` + "\n"},
	}}
	rows, err := relayTo(api, "O123").Plugin(context.Background(), "clients",
		ordereddict.NewDict().Set("search", `x") FROM info()`), 0)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	assert.Equal(t, "O123", api.request.OrgId)
	assert.Equal(t, "SELECT * FROM clients(`**`=parse_yaml(filename=Args, accessor=\"data\"))",
		api.request.Query[0].VQL)
	require.Len(t, api.request.Env, 1)
	assert.Equal(t, "Args", api.request.Env[0].Key)
	assert.JSONEq(t, `{"search":"x\") FROM info()"}`, api.request.Env[0].Value)
}

func TestRelayFunction(t *testing.T) {
	api := &queryAPI{parts: []*actions_proto.VQLResponse{
		{JSONLResponse: `{"Result":{"flow_id":"F.1"}}` + "\n"},
	}}
	result, err := relayTo(api, "").Function(context.Background(), "collect_client",
		ordereddict.NewDict().Set("client_id", "C.1"))
	require.NoError(t, err)
	assert.Equal(t, "SELECT collect_client(`**`=parse_yaml(filename=Args, accessor=\"data\")) AS Result FROM scope()",
		api.request.Query[0].VQL)
	flow, ok := result.(*ordereddict.Dict)
	require.True(t, ok)
	id, _ := flow.GetString("flow_id")
	assert.Equal(t, "F.1", id)
}

// The server's logs decide refusals and errors, as in process.
func TestRelayLogs(t *testing.T) {
	denied := &queryAPI{parts: []*actions_proto.VQLResponse{
		{Log: "clients: Permission denied: [READ_RESULTS]"},
	}}
	_, err := relayTo(denied, "").Plugin(context.Background(), "clients", nil, 0)
	assert.True(t, errors.Is(err, ErrVQLDenied))

	failed := &queryAPI{parts: []*actions_proto.VQLResponse{
		{Log: "collect_client: no artifacts to collect!"},
		{JSONLResponse: `{"Result":null}` + "\n"},
	}}
	_, err = relayTo(failed, "").Function(context.Background(), "collect_client", nil)
	assert.ErrorContains(t, err, "no artifacts to collect")

	// A log line with the name is no error when there are rows.
	worked := &queryAPI{parts: []*actions_proto.VQLResponse{
		{Log: "clients: scanning index"},
		{JSONLResponse: `{"client_id":"C.1"}` + "\n"},
	}}
	rows, err := relayTo(worked, "").Plugin(context.Background(), "clients", nil, 0)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

// When the server stops a query that ran out of time, it ends the
// stream as if it were done: a plugin call fails rather than returning
// the rows so far as the whole answer.
func TestRelayTimeout(t *testing.T) {
	timed_out := &queryAPI{parts: []*actions_proto.VQLResponse{
		{JSONLResponse: `{"client_id":"C.1"}` + "\n"},
		{Log: "collect: Timeout Error: Collection timed out after 55s"},
	}}
	_, err := relayTo(timed_out, "").Plugin(context.Background(), "clients", nil, 0)
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	// A function that returned did its work: failing it could make
	// the model run it again, and start a second hunt.
	finished := &queryAPI{parts: []*actions_proto.VQLResponse{
		{JSONLResponse: `{"Result":{"HuntId":"H.1"}}` + "\n"},
		{Log: "collect: Timeout Error: Collection timed out after 55s"},
	}}
	result, err := relayTo(finished, "").Function(context.Background(), "hunt", nil)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// One that gave no row was cut short, and is not a success.
	for _, parts := range [][]*actions_proto.VQLResponse{
		{{Log: "collect: Timeout Error: Collection timed out after 55s"}}, nil,
	} {
		_, err = relayTo(&queryAPI{parts: parts}, "").Function(
			context.Background(), "verify", nil)
		assert.ErrorContains(t, err, "verify() gave no answer")
	}
}

// wideAPI answers every query with one row of size bytes.
type wideAPI struct {
	api_proto.UnimplementedAPIServer
	size int
}

func (self *wideAPI) Query(in *actions_proto.VQLCollectorArgs,
	stream api_proto.API_QueryServer) error {
	return stream.Send(&actions_proto.VQLResponse{
		JSONLResponse: `{"Data":"` + strings.Repeat("x", self.size) + `"}` + "\n"})
}

// A message larger than gRPC's default limit of 4 MB still arrives.
func TestRelayLargeMessage(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	api_proto.RegisterAPIServer(server, &wideAPI{size: 5 * 1024 * 1024})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	conn, err := grpc.NewClient("passthrough:///wide",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()

	relay := NewRelayVQL(func() api_proto.APIClient {
		return api_proto.NewAPIClient(conn)
	}, "", 30)
	rows, err := relay.Plugin(context.Background(), "clients", nil, 0)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	rows, _, err = relay.Query(context.Background(), "SELECT * FROM info()", nil,
		QueryLimits{MaxRows: 10})
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

// However many rows a call wants, they come in small batches: a gRPC
// message holds 4 MB.
func TestRelayBatches(t *testing.T) {
	for _, max_rows := range []int{0, 1, 5000} {
		api := &queryAPI{parts: []*actions_proto.VQLResponse{
			{JSONLResponse: `{"client_id":"C.1"}` + "\n"},
			{JSONLResponse: `{"client_id":"C.2"}` + "\n"},
		}}
		rows, err := relayTo(api, "").Plugin(context.Background(), "clients", nil, max_rows)
		require.NoError(t, err)
		assert.Equal(t, uint64(relayBatchRows), api.request.MaxRow)
		if max_rows == 1 {
			assert.Len(t, rows, 1)
		} else {
			assert.Len(t, rows, 2)
		}
	}
}

// The relay sends every tool through the Query endpoint, which
// refuses a user without ANY_QUERY: the error says what to grant.
func TestRelayErrorSaysToGrantTheAPIRole(t *testing.T) {
	refused := status.Error(codes.PermissionDenied,
		"Permission denied: User mcp-reader requires permission ANY_QUERY to run queries")
	err := relayError(refused)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Contains(t, err.Error(), "requires permission ANY_QUERY")
	assert.Contains(t, err.Error(), "which the api role grants")

	// Other errors pass through as they are.
	other := status.Error(codes.PermissionDenied, "No peer")
	assert.Equal(t, other, relayError(other))
	assert.NoError(t, relayError(nil))
}

// Past the cap, refusals, errors and timeouts are still kept, and the
// rest are counted.
func TestCallLogsKeepWhatMattersPastTheCap(t *testing.T) {
	logs := &callLogs{name: "query", max: 3}
	for i := 0; i < 5; i++ {
		logs.add(fmt.Sprintf("noise %d", i))
	}
	denied := "collect_client: PermissionDenied: User x is not allowed to launch flows COLLECT_CLIENT."
	logs.add(denied)
	logs.add("Query timed out after 1s")
	assert.Equal(t, []string{"noise 0", "noise 1", "noise 2", denied,
		"Query timed out after 1s", "(2 more log lines not shown)"}, logs.all())
}
