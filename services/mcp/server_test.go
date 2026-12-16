package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
)

func newServerTierServer(api *fakeAPI) *Server {
	s := newTestServer(api)
	s.opts.Tiers = map[string]bool{TierRead: true, TierServer: true}
	return s
}

// A server artifact runs on the server, with its parameters and the
// operator's limits, and its rows are read with client_id server.
func TestCollectServerArtifact(t *testing.T) {
	api := newFake()
	api.newState = flows_proto.ArtifactCollectorContext_FINISHED
	s := newServerTierServer(api)

	out, err := s.collectServerArtifact(context.Background(), CollectServerIn{
		Artifact:   "Server.Information.Users",
		Parameters: map[string]string{"StandardUserAccounts": "S-1-5-18"},
	})
	require.NoError(t, err)
	require.Len(t, api.collected, 1)
	args := api.collected[0]
	assert.Equal(t, "server", args.ClientId)
	assert.Equal(t, []string{"Server.Information.Users"}, args.Artifacts)
	env := args.Specs[0].Parameters.Env
	require.Len(t, env, 1)
	assert.Equal(t, "StandardUserAccounts", env[0].Key)
	assert.Equal(t, "S-1-5-18", env[0].Value)
	assert.Equal(t, uint64(10000), args.MaxRows)
	assert.Equal(t, uint64(600), args.Timeout)

	assert.Equal(t, "server", out.Collection.ClientID)
	assert.Equal(t, "F.NEW", out.Collection.FlowID)
	assert.Equal(t, "finished", out.Collection.State)
	assert.Contains(t, out.Note, "get_results: client_id server")
}

// A server collection that is still going is running, never queued:
// there is no client to deliver it to.
func TestCollectServerArtifactRunning(t *testing.T) {
	api := newFake()
	s := newServerTierServer(api)
	out, err := s.collectServerArtifact(context.Background(), CollectServerIn{
		Artifact: "Server.Information.Users"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.Collection.State)
	assert.Contains(t, out.Note, "Still running")
	assert.NotContains(t, out.Note, "last seen")
}

func TestCollectServerArtifactGuards(t *testing.T) {
	api := newFake()
	s := newServerTierServer(api)
	ctx := context.Background()

	_, err := s.collectServerArtifact(ctx, CollectServerIn{})
	require.ErrorContains(t, err, "artifact is required")

	_, err = s.collectServerArtifact(ctx, CollectServerIn{Artifact: "No.Such"})
	require.ErrorContains(t, err, "no artifact")

	_, err = s.collectServerArtifact(ctx, CollectServerIn{Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "Generic.Client.Info is a client artifact, not a server artifact")

	_, err = s.collectServerArtifact(ctx, CollectServerIn{Artifact: "Generic.Client.Stats"})
	require.ErrorContains(t, err, "is a client_event artifact")

	_, err = s.collectServerArtifact(ctx, CollectServerIn{Artifact: "Server.Monitor.Health"})
	require.ErrorContains(t, err, "server_event artifact: a monitoring query")

	_, err = s.collectServerArtifact(ctx, CollectServerIn{Artifact: "Server.Information.Users",
		Parameters: map[string]string{"NoSuch": "x"}})
	require.ErrorContains(t, err, "no parameter")

	assert.Empty(t, api.collected)
}

// collect_artifact still refuses the server, and points to the tool
// this connection has for it.
func TestCollectArtifactPointsAtTheServerTier(t *testing.T) {
	api := newFake()
	s := newServerTierServer(api)
	ctx := context.Background()

	_, err := s.collectArtifact(ctx, CollectIn{ClientID: mac, Artifact: "Server.Information.Users"})
	require.ErrorContains(t, err, "collect_server_artifact")

	_, err = s.collectArtifact(ctx, CollectIn{ClientID: "server", Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "collect_artifact collects from clients")
	require.ErrorContains(t, err, "collect_server_artifact")

	// The query tier is not a way to run server artifacts: VQL checks
	// Artifact.Server.X() against COLLECT_CLIENT, not COLLECT_SERVER.
	s.opts.Tiers = map[string]bool{TierRead: true, TierQuery: true}
	_, err = s.collectArtifact(ctx, CollectIn{ClientID: "server", Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "needs the server tier")
	assert.NotContains(t, err.Error(), "run_vql")

	s.opts.Tiers = map[string]bool{TierRead: true}
	_, err = s.collectArtifact(ctx, CollectIn{ClientID: "server", Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "needs the server tier")
	assert.Empty(t, api.collected)
}

func TestServerToolNeedsTheServerTier(t *testing.T) {
	names := func(opts Options) []string {
		res, err := connect(t, newFake(), opts).ListTools(context.Background(), nil)
		require.NoError(t, err)
		out := []string{}
		for _, tool := range res.Tools {
			out = append(out, tool.Name)
		}
		return out
	}
	assert.NotContains(t, names(Options{Tiers: map[string]bool{TierCollect: true, TierQuery: true}}),
		"collect_server_artifact")
	assert.Contains(t, names(Options{Tiers: map[string]bool{TierServer: true}}),
		"collect_server_artifact")
}

// Changing the server is destructive, so clients that ask before
// destructive tools ask here too.
func TestServerToolIsDestructive(t *testing.T) {
	res, err := connect(t, newFake(), Options{Tiers: map[string]bool{TierServer: true}}).
		ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tool := range res.Tools {
		if tool.Name == "collect_server_artifact" {
			require.NotNil(t, tool.Annotations.DestructiveHint)
			assert.True(t, *tool.Annotations.DestructiveHint)
			return
		}
	}
	t.Fatal("collect_server_artifact not listed")
}

// One velociraptor mcp runs as one API user, so query together with a
// tier that collects would let run_vql collect without that tier's
// confirmations. It is refused unless explicitly allowed.
func TestCheckTiers(t *testing.T) {
	for _, tiers := range []map[string]bool{
		{TierRead: true},
		{TierRead: true, TierQuery: true},
		{TierRead: true, TierCollect: true, TierHunt: true, TierServer: true},
	} {
		warning, err := CheckTiers(tiers, false)
		assert.NoError(t, err, "%v", tiers)
		assert.Empty(t, warning, "%v", tiers)
	}

	for _, other := range []string{TierCollect, TierHunt, TierServer} {
		tiers := map[string]bool{TierRead: true, TierQuery: true, other: true}
		_, err := CheckTiers(tiers, false)
		require.Error(t, err, other)
		assert.Contains(t, err.Error(), "--enable query with "+other)
		assert.Contains(t, err.Error(), "its own API user")
		assert.Contains(t, err.Error(), "--allow_query_with_collect")

		warning, err := CheckTiers(tiers, true)
		require.NoError(t, err, other)
		assert.Contains(t, warning, "warning: --enable query with "+other)
		assert.Contains(t, warning, "allowed by --allow_query_with_collect")
	}

	_, err := CheckTiers(map[string]bool{TierQuery: true, TierCollect: true, TierHunt: true}, false)
	require.ErrorContains(t, err, "--enable query with collect, hunt:")
}
