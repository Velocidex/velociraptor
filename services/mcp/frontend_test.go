package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/utils"
)

// recordConn records the users each call carries.
type recordConn struct {
	users [][]string
}

func (self *recordConn) Invoke(ctx context.Context, method string,
	args, reply any, opts ...grpc.CallOption) error {
	md, _ := metadata.FromOutgoingContext(ctx)
	self.users = append(self.users, md.Get(constants.GRPC_MD_USER))
	return nil
}

func (self *recordConn) NewStream(ctx context.Context, desc *grpc.StreamDesc,
	method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	self.users = append(self.users, md.Get(constants.GRPC_MD_USER))
	return nil, errors.New("recorded")
}

// Every call carries the user, replacing one the context already
// has, and other metadata is kept.
func TestAsUserStampsEveryCall(t *testing.T) {
	conn := &recordConn{}
	api := AsUser(conn, "alice")

	_, _ = api.GetUserUITraits(context.Background(), &emptypb.Empty{})

	ctx := metadata.AppendToOutgoingContext(context.Background(),
		constants.GRPC_MD_USER, "mallory", "other", "kept")
	_, _ = api.GetArtifacts(ctx, &api_proto.GetArtifactsRequest{})
	md, _ := metadata.FromOutgoingContext(ctx)
	assert.Equal(t, []string{"mallory"}, md.Get(constants.GRPC_MD_USER),
		"the caller's context is not changed")

	_, _ = api.Query(context.Background(), &actions_proto.VQLCollectorArgs{})

	// Quoted, as the GUI's gateway sends it; the API server unquotes.
	require.Len(t, conn.users, 3)
	for _, users := range conn.users {
		assert.Equal(t, []string{utils.Quote("alice")}, users)
		assert.Equal(t, "alice", utils.UnQuote(users[0]))
	}
}

func TestParseTiersAndOptions(t *testing.T) {
	tiers, err := ParseTiers([]string{"collect, HUNT", "query"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{TierRead: true, TierCollect: true,
		TierHunt: true, TierQuery: true}, tiers)

	_, err = ParseTiers([]string{"collect,admin"})
	assert.ErrorContains(t, err, `unknown tier "admin"`)

	// The query tier with one that collects needs the override, and
	// the refusal names the config's fields, not velociraptor mcp's
	// flags.
	_, _, err = OptionsFromConfig(&config_proto.MCPConfig{
		Enable: []string{"query", "collect"}}, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MCP.enable query with collect")
	assert.Contains(t, err.Error(), "set MCP.allow_query_with_collect to allow this anyway")
	assert.NotContains(t, err.Error(), "--")

	opts, _, err := OptionsFromConfig(&config_proto.MCPConfig{
		Enable: []string{"collect"}, CollectMaxRows: 5, CallTimeout: 7}, "test")
	require.NoError(t, err)
	assert.True(t, opts.Tiers[TierCollect])
	assert.Equal(t, uint64(5), opts.CollectMaxRows)
	assert.Equal(t, "7s", opts.CallTimeout.String())
	// Unset limits get the defaults.
	assert.Equal(t, uint64(600), opts.CollectTimeout)
}

// A query user with more than the api role is refused in the config's
// terms too.
func TestQueryUserRefusalNamesConfig(t *testing.T) {
	api := newFake()
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, CollectClient: true}
	_, err := CheckQueryUserFor(context.Background(), api, false, ConfigSettings)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MCP.enable query: API user mcp-test has more than the api role")
	assert.Contains(t, err.Error(), "Give users of the query tier only the api role")
	assert.Contains(t, err.Error(), "set MCP.allow_query_with_collect")
	assert.NotContains(t, err.Error(), "--allow")
}
