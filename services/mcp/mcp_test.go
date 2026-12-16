package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

// fakeAPI answers the handful of API calls the tools make. Embedding
// the interface satisfies the rest; calling one of them panics.
type fakeAPI struct {
	api_proto.APIClient

	clients   map[string]*api_proto.ApiClient
	flows     map[string]*flows_proto.ArtifactCollectorContext
	artifacts map[string]*artifacts_proto.Artifact
	table     *api_proto.GetTableResponse

	cancelled []string
	collected []*flows_proto.ArtifactCollectorArgs

	// Simulates a stuck backend: GetClient never answers.
	hang bool

	// Simulates a server that is down: GetClient fails at once.
	down bool

	// The state CollectArtifact gives the new collection; RUNNING
	// when unset, like the real launcher.
	newState flows_proto.ArtifactCollectorContext_State

	// How many artifacts a list_artifacts search matches.
	searchMatches int

	// What GetClient fails with, if set.
	getClientErr error

	// The API user's permissions, as GetUserUITraits gives them; the api
	// role when unset. traitsErr fails the call; traitsCalls counts them.
	permissions   *acl_proto.ApiClientACL
	traitsErr     error
	traitsCalls   int
	noPermissions bool

	// The other orgs the API user belongs to, its effective permissions
	// in each, and what GetUserRoles fails with for an org.
	orgs     []*api_proto.OrgRecord
	orgRoles map[string][]string
	orgErr   map[string]error

	// What GetArtifacts (the ping) fails with, if set.
	artifactsErr error
}

func (self *fakeAPI) GetUserRoles(ctx context.Context, in *api_proto.UserRequest,
	opts ...grpc.CallOption) (*api_proto.UserRoles, error) {
	if err := self.orgErr[in.Org]; err != nil {
		return nil, err
	}
	return &api_proto.UserRoles{Name: in.Name, Org: in.Org,
		EffectivePermissions: self.orgRoles[in.Org]}, nil
}

func (self *fakeAPI) GetUserUITraits(ctx context.Context, in *emptypb.Empty,
	opts ...grpc.CallOption) (*api_proto.ApiUser, error) {
	self.traitsCalls++
	if self.down {
		return nil, downErr
	}
	if self.traitsErr != nil {
		return nil, self.traitsErr
	}
	p := self.permissions
	if p == nil {
		p = &acl_proto.ApiClientACL{AnyQuery: true, ReadResults: true}
	}
	if self.noPermissions {
		p = nil
	}
	orgs := append([]*api_proto.OrgRecord{{Id: "root", Name: "<root>"}}, self.orgs...)
	return &api_proto.ApiUser{Username: "mcp-test", Orgs: orgs,
		InterfaceTraits: &api_proto.ApiUserInterfaceTraits{Permissions: p}}, nil
}

// downErr is what grpc-go returns when nothing listens on the API port.
var downErr = status.Error(codes.Unavailable, `connection error: desc = "transport: `+
	`Error while dialing: dial tcp 127.0.0.1:8001: connect: connection refused"`)

func (self *fakeAPI) GetClient(ctx context.Context, in *api_proto.GetClientRequest,
	opts ...grpc.CallOption) (*api_proto.ApiClient, error) {
	if self.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if self.down {
		return nil, downErr
	}
	if self.getClientErr != nil {
		return nil, self.getClientErr
	}
	if c, ok := self.clients[in.ClientId]; ok {
		return c, nil
	}
	// The real server answers an unknown client with an empty one.
	return &api_proto.ApiClient{}, nil
}

func (self *fakeAPI) GetFlowDetails(ctx context.Context, in *api_proto.ApiFlowRequest,
	opts ...grpc.CallOption) (*api_proto.FlowDetails, error) {
	if f, ok := self.flows[in.FlowId]; ok {
		return &api_proto.FlowDetails{Context: f}, nil
	}
	return nil, fmt.Errorf("Flow not found: %s", in.FlowId)
}

func (self *fakeAPI) CancelFlow(ctx context.Context, in *api_proto.ApiFlowRequest,
	opts ...grpc.CallOption) (*api_proto.StartFlowResponse, error) {
	self.cancelled = append(self.cancelled, in.FlowId)
	if f, ok := self.flows[in.FlowId]; ok {
		f.State = flows_proto.ArtifactCollectorContext_ERROR
	}
	return &api_proto.StartFlowResponse{}, nil
}

func (self *fakeAPI) GetTable(ctx context.Context, in *api_proto.GetTableRequest,
	opts ...grpc.CallOption) (*api_proto.GetTableResponse, error) {
	if self.table == nil {
		return &api_proto.GetTableResponse{}, nil
	}
	return self.table, nil
}

func (self *fakeAPI) GetArtifacts(ctx context.Context, in *api_proto.GetArtifactsRequest,
	opts ...grpc.CallOption) (*artifacts_proto.ArtifactDescriptors, error) {
	if self.down {
		return nil, downErr
	}
	if self.artifactsErr != nil {
		return nil, self.artifactsErr
	}
	out := &artifacts_proto.ArtifactDescriptors{}
	if len(in.Names) == 0 {
		// A search: this many matching artifacts, cut at the number
		// asked for, like the real server.
		for i := 0; i < self.searchMatches && i < int(in.NumberOfResults); i++ {
			out.Items = append(out.Items, &artifacts_proto.Artifact{
				Name: fmt.Sprintf("Generic.Fake.A%03d", i), Type: "client",
				Description: strings.Repeat("d", 100)})
		}
		return out, nil
	}
	for _, name := range in.Names {
		if a, ok := self.artifacts[name]; ok {
			out.Items = append(out.Items, a)
		}
	}
	return out, nil
}

func (self *fakeAPI) CollectArtifact(ctx context.Context, in *flows_proto.ArtifactCollectorArgs,
	opts ...grpc.CallOption) (*flows_proto.ArtifactCollectorResponse, error) {
	self.collected = append(self.collected, in)
	// Like the real launcher: RUNNING until the client picks it up.
	state := self.newState
	if state == flows_proto.ArtifactCollectorContext_UNSET {
		state = flows_proto.ArtifactCollectorContext_RUNNING
	}
	self.flows["F.NEW"] = &flows_proto.ArtifactCollectorContext{
		ClientId: in.ClientId, SessionId: "F.NEW", State: state,
		Request: &flows_proto.ArtifactCollectorArgs{Artifacts: in.Artifacts}}
	if state == flows_proto.ArtifactCollectorContext_FINISHED {
		self.flows["F.NEW"].ArtifactsWithResults = in.Artifacts
	}
	return &flows_proto.ArtifactCollectorResponse{FlowId: "F.NEW"}, nil
}

const mac = "C.1025c77069f0f652"

// The tests' clock, for "last seen" notes.
var testNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func init() {
	now = func() time.Time { return testNow }
}

func newFake() *fakeAPI {
	return &fakeAPI{
		clients: map[string]*api_proto.ApiClient{
			mac: {ClientId: mac, OsInfo: &api_proto.Uname{System: "darwin", Hostname: "Mac"},
				LastSeenAt: uint64(testNow.Add(-42 * time.Minute).UnixMicro())},
		},
		flows: map[string]*flows_proto.ArtifactCollectorContext{
			"F.DONE": {ClientId: mac, SessionId: "F.DONE",
				State:                flows_proto.ArtifactCollectorContext_FINISHED,
				ArtifactsWithResults: []string{"Generic.Client.Info/BasicInformation"}},
			"F.EMPTY": {ClientId: mac, SessionId: "F.EMPTY",
				State: flows_proto.ArtifactCollectorContext_FINISHED},
			"F.BUSY": {ClientId: mac, SessionId: "F.BUSY",
				State: flows_proto.ArtifactCollectorContext_IN_PROGRESS},
			// Scheduled, never delivered: the client is offline.
			"F.QUEUED": {ClientId: mac, SessionId: "F.QUEUED",
				State: flows_proto.ArtifactCollectorContext_RUNNING},
			"F.FAILED": {ClientId: mac, SessionId: "F.FAILED",
				State: flows_proto.ArtifactCollectorContext_ERROR},
		},
		artifacts: map[string]*artifacts_proto.Artifact{
			"Generic.Client.Info":   {Name: "Generic.Client.Info", Type: "client"},
			"Generic.Client.Stats":  {Name: "Generic.Client.Stats", Type: "client_event"},
			"Server.Monitor.Health": {Name: "Server.Monitor.Health", Type: "server_event"},
			"Server.Information.Users": {Name: "Server.Information.Users", Type: "server",
				Parameters: []*artifacts_proto.ArtifactParameter{{Name: "StandardUserAccounts"}}},
			"Windows.System.Pslist": {Name: "Windows.System.Pslist"},
			"MacOS.Sys.Pslist": {Name: "MacOS.Sys.Pslist",
				Parameters: []*artifacts_proto.ArtifactParameter{{Name: "processRegex"}}},
		},
	}
}

func newTestServer(api *fakeAPI) *Server {
	return &Server{
		get_api: func() api_proto.APIClient { return api },
		opts:    Options{}.withDefaults(),
	}
}

// table builds n rows of the given columns, each cell a string of
// the given width.
func table(total int64, n int, width int, columns ...string) *api_proto.GetTableResponse {
	resp := &api_proto.GetTableResponse{Columns: columns, TotalRows: total}
	for i := 0; i < n; i++ {
		cells := []any{}
		for range columns {
			cells = append(cells, strings.Repeat("x", width))
		}
		data, _ := json.Marshal(cells)
		resp.Rows = append(resp.Rows, &api_proto.Row{Json: string(data)})
	}
	return resp
}

// ------------------------------------------------------------ Clients

func TestGetClient(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getClient(context.Background(), ClientIn{ClientID: mac})
	require.NoError(t, err)
	if out.ClientID != mac || out.OS != "darwin" {
		t.Fatalf("got %+v", out)
	}
}

func TestGetClientUnknownIsAnError(t *testing.T) {
	s := newTestServer(newFake())
	_, err := s.getClient(context.Background(), ClientIn{ClientID: "C.0000000000000000"})
	require.ErrorContains(t, err, "no client C.0000000000000000")

	_, err = s.getClient(context.Background(), ClientIn{})
	require.ErrorContains(t, err, "client_id is required")
}

// ------------------------------------------------------------- States

func TestFlowStateNames(t *testing.T) {
	for _, c := range []struct {
		state    flows_proto.ArtifactCollectorContext_State
		client   string
		inflight uint64
		reported bool
		want     string
	}{
		// Not delivered yet: no in-flight time, nothing reported.
		{flows_proto.ArtifactCollectorContext_RUNNING, mac, 0, false, "queued"},
		{flows_proto.ArtifactCollectorContext_RUNNING, mac, 1796852189, false, "running"},
		// No in-flight time, but the client has reported on it: the
		// server isn't tracking in-flight flows (checks off, or an
		// older client).
		{flows_proto.ArtifactCollectorContext_RUNNING, mac, 0, true, "running"},
		// Server artifacts are never delivered to a client.
		{flows_proto.ArtifactCollectorContext_RUNNING, "server", 0, false, "running"},
		{flows_proto.ArtifactCollectorContext_WAITING, mac, 1796852189, false, "running"},
		{flows_proto.ArtifactCollectorContext_IN_PROGRESS, mac, 1796852189, true, "running"},
		{flows_proto.ArtifactCollectorContext_UNRESPONSIVE, mac, 1796852189, true, "unresponsive"},
		{flows_proto.ArtifactCollectorContext_FINISHED, mac, 0, true, "finished"},
		{flows_proto.ArtifactCollectorContext_ERROR, mac, 0, false, "error"},
	} {
		if got := flowState(c.state, c.client, c.inflight, c.reported); got != c.want {
			t.Errorf("flowState(%s, %s, %d, %v) = %q, want %q",
				c.state, c.client, c.inflight, c.reported, got, c.want)
		}
	}
	for state, want := range map[string]bool{
		"queued": true, "running": true, "unresponsive": true,
		"finished": false, "error": false,
	} {
		assert.Equal(t, want, isActive(state), state)
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Second: "less than a minute ago",
		time.Minute:      "1 minute ago",
		42 * time.Minute: "42 minutes ago",
		5 * time.Hour:    "5 hours ago",
		80 * time.Hour:   "3 days ago",
	} {
		assert.Equal(t, want, ago(uint64(testNow.Add(-d).UnixMicro())), d.String())
	}
}

func TestGetCollectionSaysQueued(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.QUEUED"})
	require.NoError(t, err)
	assert.Equal(t, "queued", out.State)
	assert.Contains(t, out.Note, "not been delivered to the client yet")
	assert.Contains(t, out.Note, "last seen 42 minutes ago (2026-12-14T11:18:00Z)")

	// Only a queued collection gets the note.
	out, err = s.getCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.BUSY"})
	require.NoError(t, err)
	assert.Empty(t, out.Note)
}

// With in-flight checks off (Defaults.disable_active_inflight_checks),
// or for an older client, a collection the client is running stays
// RUNNING with no in-flight time. Once the client has reported on it,
// it is running, not queued.
func TestRunningWithoutInflightTracking(t *testing.T) {
	api := newFake()
	api.flows["F.UNTRACKED"] = &flows_proto.ArtifactCollectorContext{
		ClientId: mac, SessionId: "F.UNTRACKED",
		State:              flows_proto.ArtifactCollectorContext_RUNNING,
		ActiveTime:         1796852189000000,
		TotalCollectedRows: 42,
		QueryStats: []*crypto_proto.VeloStatus{{
			Status: crypto_proto.VeloStatus_PROGRESS}},
	}
	api.table = table(42, 3, 10, "Name")
	s := newTestServer(api)
	ctx := context.Background()

	out, err := s.getCollection(ctx, CollectionIn{ClientID: mac, FlowID: "F.UNTRACKED"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.State)
	assert.NotContains(t, out.Note, "not been delivered")

	res, err := s.getResults(ctx, ResultsIn{ClientID: mac, FlowID: "F.UNTRACKED",
		Artifact: "MacOS.Search.FileFinder", Rows: 3})
	require.NoError(t, err)
	assert.Contains(t, res.Note, "The collection is still running")
	assert.NotContains(t, res.Note, "queued")

	// The list_collections fallback rows carry Last Active and Rows.
	flowsTable = &api_proto.GetTableResponse{
		Columns:   []string{"FlowId", "State", "Last Active", "Rows"},
		TotalRows: 2,
		Rows: []*api_proto.Row{
			{Json: `["F.5","RUNNING",1796852189000000,42]`},
			{Json: `["F.6","RUNNING",0,0]`},
		},
	}
	list, err := s.listCollections(ctx, ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	assert.Equal(t, "running", list.Collections[0].State)
	assert.Equal(t, "queued", list.Collections[1].State)
	assert.Contains(t, list.Note, "1 collection is queued")
}

func TestQueuedCollectionCanBeCancelled(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	_, err := s.cancelCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.QUEUED"})
	require.NoError(t, err)
	assert.Equal(t, []string{"F.QUEUED"}, api.cancelled)
}

func TestGetCollectionSaysRunning(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.BUSY"})
	require.NoError(t, err)
	if out.State != "running" {
		t.Fatalf("state %q, want running", out.State)
	}
}

// ------------------------------------------------------------- Cancel

func TestCancelFinishedIsRefused(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	_, err := s.cancelCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.DONE"})
	require.ErrorContains(t, err, "already finished")
	if len(api.cancelled) != 0 {
		t.Fatalf("CancelFlow was called on a finished collection")
	}
	if api.flows["F.DONE"].State != flows_proto.ArtifactCollectorContext_FINISHED {
		t.Fatalf("finished collection was changed")
	}
}

func TestCancelRunning(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	out, err := s.cancelCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.BUSY"})
	require.NoError(t, err)
	if len(api.cancelled) != 1 || out.State != "error" {
		t.Fatalf("cancelled %v, state %q", api.cancelled, out.State)
	}
}

func TestCancelUnknownFlow(t *testing.T) {
	s := newTestServer(newFake())
	_, err := s.cancelCollection(context.Background(), CollectionIn{ClientID: mac, FlowID: "F.NOPE"})
	require.ErrorContains(t, err, "not found")
}

// ------------------------------------------------------------ Results

func TestResultsUnknownSourceListsTheRightOnes(t *testing.T) {
	s := newTestServer(newFake())
	_, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "Generic.Client.Info/NoSuchSource"})
	require.ErrorContains(t, err, "Generic.Client.Info/BasicInformation")
}

func TestResultsEmptyWhileRunning(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.BUSY",
		Artifact: "MacOS.Sys.Pslist"})
	require.NoError(t, err)
	if !strings.Contains(out.Note, "running") {
		t.Fatalf("note %q", out.Note)
	}
}

func TestResultsEmptyWhileQueued(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.QUEUED",
		Artifact: "MacOS.Sys.Pslist"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "No rows yet. Queued")
	assert.Contains(t, out.Note, "42 minutes ago")
}

func TestResultsEmptyFailedCollection(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.FAILED",
		Artifact: "MacOS.Sys.Pslist"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "the collection ended in error with no results")
}

func TestResultsEmptyCollection(t *testing.T) {
	s := newTestServer(newFake())
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.EMPTY",
		Artifact: "MacOS.Sys.Pslist"})
	require.NoError(t, err)
	if !strings.Contains(out.Note, "does not mean the host is clean") ||
		!strings.Contains(out.Note, "the collection finished with no results") {
		t.Fatalf("note %q", out.Note)
	}
}

func TestResultsPastTheEnd(t *testing.T) {
	api := newFake()
	api.table = table(646, 0, 0, "Pid", "Name")
	s := newTestServer(api)
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "MacOS.Sys.Pslist", StartRow: 99999})
	require.NoError(t, err)
	if !strings.Contains(out.Note, "past the end") || out.NextStartRow != 0 {
		t.Fatalf("note %q next %d", out.Note, out.NextStartRow)
	}
}

func TestResultsByteCap(t *testing.T) {
	api := newFake()
	api.table = table(646, 200, 200, "Pid", "Name", "CommandLine")
	s := newTestServer(api)
	if s.opts.MaxReplyBytes != 24*1024 {
		t.Fatalf("default reply cap %d, want 24 KB", s.opts.MaxReplyBytes)
	}
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "MacOS.Sys.Pslist", Rows: 200})
	require.NoError(t, err)
	data, _ := json.Marshal(out)
	if len(data) > s.opts.MaxReplyBytes {
		t.Fatalf("reply is %d bytes, cap %d", len(data), s.opts.MaxReplyBytes)
	}
	if !out.Truncated || out.NextStartRow != uint64(len(out.Rows)) || len(out.Rows) == 0 {
		t.Fatalf("truncated %v, %d rows, next %d", out.Truncated, len(out.Rows), out.NextStartRow)
	}
}

func TestResultsColumns(t *testing.T) {
	api := newFake()
	api.table = table(3, 3, 5, "Pid", "Name", "CommandLine")
	s := newTestServer(api)
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "MacOS.Sys.Pslist", Columns: []string{"pid", "Name"}})
	require.NoError(t, err)
	if strings.Join(out.Columns, ",") != "Pid,Name" || len(out.Rows[0]) != 2 {
		t.Fatalf("columns %v, row %v", out.Columns, out.Rows[0])
	}

	_, err = s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "MacOS.Sys.Pslist", Columns: []string{"Hash"}})
	require.ErrorContains(t, err, "columns are: Pid, Name, CommandLine")
}

// ------------------------------------------------------------ Collect

func TestCollectGuards(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	ctx := context.Background()

	_, err := s.collectArtifact(ctx, CollectIn{ClientID: "C.0000000000000000", Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "no client")

	_, err = s.collectArtifact(ctx, CollectIn{ClientID: mac, Artifact: "No.Such"})
	require.ErrorContains(t, err, "no artifact")

	_, err = s.collectArtifact(ctx, CollectIn{ClientID: mac, Artifact: "Windows.System.Pslist"})
	require.ErrorContains(t, err, "runs darwin")

	_, err = s.collectArtifact(ctx, CollectIn{ClientID: mac, Artifact: "MacOS.Sys.Pslist",
		Parameters: map[string]string{"NoSuch": "x"}})
	require.ErrorContains(t, err, "no parameter")

	if len(api.collected) != 0 {
		t.Fatalf("a refused collection reached the server")
	}
}

func TestCollectSendsLimitsAndParameters(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	out, err := s.collectArtifact(context.Background(), CollectIn{ClientID: mac,
		Artifact: "MacOS.Sys.Pslist", Parameters: map[string]string{"processRegex": "velo"}})
	require.NoError(t, err)
	if out.Collection.FlowID != "F.NEW" || out.Collection.State != "queued" ||
		!strings.Contains(out.Note, "last seen 42 minutes ago") {
		t.Fatalf("got %+v, note %q", out.Collection, out.Note)
	}
	args := api.collected[0]
	if args.MaxRows != 10000 || args.Timeout != 600 || args.CpuLimit != 50 {
		t.Fatalf("limits not sent: %+v", args)
	}
	env := args.Specs[0].Parameters.Env
	if len(env) != 1 || env[0].Key != "processRegex" || env[0].Value != "velo" {
		t.Fatalf("parameters not sent: %v", env)
	}

	// Forcing a wrong-OS artifact needs a user to confirm; with no
	// client session to ask through, it is refused.
	_, err = s.collectArtifact(context.Background(), CollectIn{ClientID: mac,
		Artifact: "Windows.System.Pslist", Force: true})
	require.ErrorContains(t, err, "cannot ask")
	assert.Len(t, api.collected, 1)
}

// Only client artifacts can be collected: an event artifact would run
// its monitoring query until the timeout, and a server artifact can't
// run on a client.
func TestCollectRefusesEventAndServerArtifacts(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	for name, kind := range map[string]string{
		"Generic.Client.Stats":     "client_event",
		"Server.Monitor.Health":    "server_event",
		"Server.Information.Users": "server",
	} {
		_, err := s.collectArtifact(context.Background(), CollectIn{ClientID: mac, Artifact: name})
		require.ErrorContains(t, err, name+" is a "+kind+" artifact")
		assert.NotContains(t, err.Error(), "run_vql", "the query tier is off")
	}
	assert.Empty(t, api.collected)

	// The hint never points at run_vql: VQL checks Artifact.Server.X()
	// against COLLECT_CLIENT, not COLLECT_SERVER.
	for _, tiers := range []map[string]bool{
		{TierQuery: true},
		{TierQuery: true, TierCollect: true},
	} {
		s.opts.Tiers = tiers
		_, err := s.collectArtifact(context.Background(), CollectIn{ClientID: mac,
			Artifact: "Server.Information.Users"})
		require.ErrorContains(t, err, "needs the server tier (--enable server)")
		assert.NotContains(t, err.Error(), "run_vql")
	}
	s.opts.Tiers = map[string]bool{TierServer: true}
	_, err := s.collectArtifact(context.Background(), CollectIn{ClientID: mac,
		Artifact: "Server.Information.Users"})
	require.ErrorContains(t, err, "with collect_server_artifact")
	assert.Empty(t, api.collected)
}

// ------------------------------------------- Reply size, all tools

func (self *fakeAPI) ListClients(ctx context.Context, in *api_proto.SearchClientsRequest,
	opts ...grpc.CallOption) (*api_proto.SearchClientsResponse, error) {
	if in.Offset != 0 {
		panic("find_clients must slice pages itself: the index search's offset is off by one")
	}
	out := &api_proto.SearchClientsResponse{Total: 100}
	for i := 0; i < int(in.Limit) && i < 100; i++ {
		out.Items = append(out.Items, &api_proto.ApiClient{
			ClientId: fmt.Sprintf("C.%016d", i),
			Labels:   []string{strings.Repeat("label", 60)},
			OsInfo:   &api_proto.Uname{System: "windows", Hostname: strings.Repeat("h", 60)},
		})
	}
	return out, nil
}

var flowsTable *api_proto.GetTableResponse

func (self *fakeAPI) GetClientFlows(ctx context.Context, in *api_proto.GetTableRequest,
	opts ...grpc.CallOption) (*api_proto.GetTableResponse, error) {
	return flowsTable, nil
}

// flowRow is one row of the GUI flows table, with the _Flow blob the
// real server sends (keys as in a live capture).
func flowRow(id, state, status string) *api_proto.Row {
	// A RUNNING flow here is one never delivered: the client has sent
	// nothing on it yet.
	reported := `"execution_duration":278945000,
		"artifacts_with_results":["MacOS.Sys.Pslist"],"total_collected_rows":2,
		"query_stats":[{"status":"OK","result_rows":2}],`
	if state == "RUNNING" {
		reported = ""
	}
	flow := fmt.Sprintf(`{"session_id":%q,"client_id":%q,"state":%q,"status":%q,
		"create_time":1796852189439239,%s
		"backtrace":"","dirty":false,
		"request":{"DoNotSchedule":false,"artifacts":["MacOS.Sys.Pslist"],"creator":"mcp-collect",
		"max_rows":10000,"specs":[]}}`, id, mac, state, status, reported)
	return &api_proto.Row{Json: fmt.Sprintf(`[%q,%q,%s]`, id, state, flow)}
}

func TestListCollectionsSummarized(t *testing.T) {
	flowsTable = &api_proto.GetTableResponse{
		Columns:   []string{"FlowId", "State", "_Flow"},
		TotalRows: 1,
		Rows:      []*api_proto.Row{flowRow("F.1", "ERROR", "Cancelled by mcp-collect")},
	}
	s := newTestServer(newFake())
	out, err := s.listCollections(context.Background(), ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	c := out.Collections[0]
	if c.FlowID != "F.1" || c.State != "error" || c.Status != "Cancelled by mcp-collect" ||
		c.Creator != "mcp-collect" || !strings.HasPrefix(c.Created, "2026-12-09T") ||
		c.ExecutionMs != 278 || c.TotalRows != 2 {
		t.Fatalf("got %+v", c)
	}
	data, _ := json.Marshal(out)
	if strings.Contains(string(data), "_Flow") || strings.Contains(string(data), "query_stats") {
		t.Fatalf("raw flow leaked: %s", data)
	}
}

func TestListCollectionsSaysQueued(t *testing.T) {
	flowsTable = &api_proto.GetTableResponse{
		Columns:   []string{"FlowId", "State", "_Flow"},
		TotalRows: 3,
		Rows: []*api_proto.Row{
			flowRow("F.1", "RUNNING", ""),
			flowRow("F.2", "RUNNING", ""),
			flowRow("F.3", "FINISHED", ""),
		},
	}
	s := newTestServer(newFake())
	out, err := s.listCollections(context.Background(), ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	assert.Equal(t, "queued", out.Collections[0].State)
	assert.Equal(t, "finished", out.Collections[2].State)
	assert.Contains(t, out.Note, "2 collections are queued")
	assert.Contains(t, out.Note, "last seen 42 minutes ago")

	// The fallback without _Flow names it the same way.
	flowsTable = &api_proto.GetTableResponse{
		Columns:   []string{"FlowId", "State"},
		TotalRows: 1,
		Rows:      []*api_proto.Row{{Json: `["F.4","RUNNING"]`}},
	}
	out, err = s.listCollections(context.Background(), ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	assert.Equal(t, "queued", out.Collections[0].State)
	assert.Contains(t, out.Note, "1 collection is queued")
}

func TestListCollectionsFallbackWithoutFlow(t *testing.T) {
	flowsTable = &api_proto.GetTableResponse{
		Columns:   []string{"FlowId", "State", "Creator", "Created"},
		TotalRows: 1,
		Rows:      []*api_proto.Row{{Json: `["F.2","IN_PROGRESS","admin",1796852189439239]`}},
	}
	s := newTestServer(newFake())
	out, err := s.listCollections(context.Background(), ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	c := out.Collections[0]
	if c.FlowID != "F.2" || c.State != "running" || c.Creator != "admin" ||
		!strings.HasPrefix(c.Created, "2026-12-09T") {
		t.Fatalf("got %+v", c)
	}
}

func TestEveryListStaysUnderTheCap(t *testing.T) {
	s := newTestServer(newFake())
	ctx := context.Background()
	limit := s.opts.MaxReplyBytes

	flowsTable = &api_proto.GetTableResponse{Columns: []string{"FlowId", "State", "_Flow"}, TotalRows: 100}
	for i := 0; i < 100; i++ {
		flowsTable.Rows = append(flowsTable.Rows,
			flowRow(fmt.Sprintf("F.%d", i), "ERROR", strings.Repeat("e", 500)))
	}
	cols, err := s.listCollections(ctx, ListCollectionsIn{ClientID: mac, Limit: 100})
	require.NoError(t, err)
	if jsonSize(cols) > limit || cols.Note == "" || len(cols.Collections) == 0 {
		t.Errorf("list_collections: %d bytes, %d shown, note %q", jsonSize(cols), len(cols.Collections), cols.Note)
	}

	clients, err := s.findClients(ctx, FindClientsIn{Limit: 100})
	require.NoError(t, err)
	if jsonSize(clients) > limit || clients.Note == "" || len(clients.Clients) == 0 {
		t.Errorf("find_clients: %d bytes, %d shown", jsonSize(clients), len(clients.Clients))
	}
}

func TestGetArtifactShowsImpliedPermissions(t *testing.T) {
	api := newFake()
	api.artifacts["Custom.Tool"] = &artifacts_proto.Artifact{Name: "Custom.Tool",
		RequiredPermissions: []string{"MACHINE_STATE"},
		ImpliedPermissions:  []string{"EXECVE"}}
	s := newTestServer(api)
	out, err := s.getArtifact(context.Background(), ArtifactIn{Name: "Custom.Tool"})
	require.NoError(t, err)
	assert.Equal(t, []string{"MACHINE_STATE"}, out.RequiredPermissions)
	assert.Equal(t, []string{"EXECVE"}, out.ImpliedPermissions)
}

func TestFindClientsPages(t *testing.T) {
	s := newTestServer(newFake())
	ctx := context.Background()

	out, err := s.findClients(ctx, FindClientsIn{Limit: 5})
	require.NoError(t, err)
	assert.Equal(t, uint64(100), out.Total)
	require.Len(t, out.Clients, 5)
	assert.Equal(t, uint64(5), out.NextStartRow)

	out, err = s.findClients(ctx, FindClientsIn{Limit: 5, StartRow: out.NextStartRow})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("C.%016d", 5), out.Clients[0].ClientID)

	// The last page has no next_start_row.
	out, err = s.findClients(ctx, FindClientsIn{Limit: 20, StartRow: 90})
	require.NoError(t, err)
	assert.Len(t, out.Clients, 10)
	assert.Zero(t, out.NextStartRow)
	assert.Empty(t, out.Note)

	out, err = s.findClients(ctx, FindClientsIn{StartRow: 150})
	require.NoError(t, err)
	assert.Empty(t, out.Clients)
	assert.Zero(t, out.NextStartRow)
	assert.Contains(t, out.Note, "start_row 150 is past the last client: there are 100")

	_, err = s.findClients(ctx, FindClientsIn{StartRow: 9990, Limit: 20})
	require.ErrorContains(t, err, "first 10000 clients only")
}

// The server's index search can send one client more than asked for.
type extraClientAPI struct{ *fakeAPI }

func (self extraClientAPI) ListClients(ctx context.Context, in *api_proto.SearchClientsRequest,
	opts ...grpc.CallOption) (*api_proto.SearchClientsResponse, error) {
	in.Limit++
	return self.fakeAPI.ListClients(ctx, in, opts...)
}

func TestFindClientsKeepsToTheLimit(t *testing.T) {
	api := extraClientAPI{newFake()}
	s := &Server{get_api: func() api_proto.APIClient { return api }, opts: Options{}.withDefaults()}
	out, err := s.findClients(context.Background(), FindClientsIn{Limit: 5})
	require.NoError(t, err)
	assert.Len(t, out.Clients, 5)
	assert.Equal(t, uint64(5), out.NextStartRow)
}

func TestListCollectionsPages(t *testing.T) {
	page := func(start, n int) *api_proto.GetTableResponse {
		resp := &api_proto.GetTableResponse{Columns: []string{"FlowId", "State", "_Flow"}, TotalRows: 30}
		for i := start; i < start+n; i++ {
			resp.Rows = append(resp.Rows, flowRow(fmt.Sprintf("F.%d", i), "FINISHED", ""))
		}
		return resp
	}
	s := newTestServer(newFake())
	ctx := context.Background()

	flowsTable = page(0, 20)
	out, err := s.listCollections(ctx, ListCollectionsIn{ClientID: mac})
	require.NoError(t, err)
	assert.Equal(t, int64(30), out.Total)
	assert.Len(t, out.Collections, 20)
	assert.Equal(t, uint64(20), out.NextStartRow)

	flowsTable = page(20, 10)
	out, err = s.listCollections(ctx, ListCollectionsIn{ClientID: mac, StartRow: 20})
	require.NoError(t, err)
	assert.Len(t, out.Collections, 10)
	assert.Zero(t, out.NextStartRow)

	flowsTable = page(0, 0)
	out, err = s.listCollections(ctx, ListCollectionsIn{ClientID: mac, StartRow: 40})
	require.NoError(t, err)
	assert.Empty(t, out.Collections)
	assert.Contains(t, out.Note, "start_row 40 is past the last collection: there are 30")

	// The real server reports no total past the end.
	flowsTable = &api_proto.GetTableResponse{}
	out, err = s.listCollections(ctx, ListCollectionsIn{ClientID: mac, StartRow: 500})
	require.NoError(t, err)
	assert.Equal(t, "start_row 500 is past the last collection.", out.Note)
}

func TestGetArtifactClipsHugeFields(t *testing.T) {
	api := newFake()
	big := &artifacts_proto.Artifact{Name: "Custom.Yara", Description: strings.Repeat("d", 50000)}
	for i := 0; i < 300; i++ {
		big.Parameters = append(big.Parameters, &artifacts_proto.ArtifactParameter{
			Name: fmt.Sprintf("p%d", i), Default: strings.Repeat("rule ", 20000)})
	}
	api.artifacts["Custom.Yara"] = big
	s := newTestServer(api)
	out, err := s.getArtifact(context.Background(), ArtifactIn{Name: "Custom.Yara"})
	require.NoError(t, err)
	if jsonSize(out) > s.opts.MaxReplyBytes || !strings.Contains(out.Note, "parameters") ||
		!strings.Contains(out.Description, "more bytes not shown") {
		t.Fatalf("%d bytes, note %q", jsonSize(out), out.Note)
	}
}

func TestResultsKeepBigIntegersExact(t *testing.T) {
	api := newFake()
	api.table = &api_proto.GetTableResponse{Columns: []string{"MFTId"}, TotalRows: 1,
		Rows: []*api_proto.Row{{Json: `[18446744073709551557]`}}}
	s := newTestServer(api)
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "X"})
	require.NoError(t, err)
	data, _ := json.Marshal(out.Rows[0])
	if string(data) != `{"MFTId":18446744073709551557}` {
		t.Fatalf("got %s", data)
	}
}

func TestResultsOneHugeRowIsShortened(t *testing.T) {
	api := newFake()
	api.table = table(1, 1, 200000, "Pid", "Data")
	s := newTestServer(api)
	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "X"})
	require.NoError(t, err)
	if jsonSize(out) > s.opts.MaxReplyBytes || !out.Truncated || len(out.Rows) != 1 {
		t.Fatalf("%d bytes, truncated %v", jsonSize(out), out.Truncated)
	}
}

// ----------------------------------------- Through the MCP protocol

// connect serves the tools over an in-memory transport and returns a
// client session: what an AI client sees.
func connect(t *testing.T, api *fakeAPI, opts Options) *sdk.ClientSession {
	t.Helper()
	return connectWith(t, api, opts, nil)
}

// connectWith also sets the client's options, for example how it
// answers elicitation.
func connectWith(t *testing.T, api *fakeAPI, opts Options,
	client_opts *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	server := newServer(func() api_proto.APIClient { return api }, opts)
	server_transport, client_transport := sdk.NewInMemoryTransports()
	_, err := server.Connect(ctx, server_transport, nil)
	require.NoError(t, err)

	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, client_opts)
	session, err := client.Connect(ctx, client_transport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func toolText(t *testing.T, res *sdk.CallToolResult) string {
	t.Helper()
	require.NotEmpty(t, res.Content)
	text, ok := res.Content[0].(*sdk.TextContent)
	require.True(t, ok, "first content is not text")
	return text.Text
}

// The tools' names, descriptions and schemas are the interface a
// model sees. The fixture makes every change to them show up in
// review.
func TestToolList(t *testing.T) {
	session := connect(t, newFake(), Options{
		Tiers: map[string]bool{TierRead: true, TierCollect: true, TierHunt: true, TierQuery: true,
			TierServer: true}})
	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)

	data, err := json.MarshalIndent(res.Tools, "", " ")
	require.NoError(t, err)
	goldie.Assert(t, "TestToolList", data)
}

func TestReadTierHidesCollectTools(t *testing.T) {
	session := connect(t, newFake(), Options{})
	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)

	names := []string{}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	assert.Len(t, names, 12)
	assert.Contains(t, names, "get_hunt_results")
	assert.Contains(t, names, "get_results")
	assert.Contains(t, names, "validate_vql")
	assert.NotContains(t, names, "collect_artifact")
	assert.NotContains(t, names, "cancel_collection")
	assert.NotContains(t, names, "run_vql")
}

// Errors reach the model as tool results it can read, not as
// protocol errors.
func TestToolErrorsReachTheModel(t *testing.T) {
	session := connect(t, newFake(), Options{})
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_client",
		Arguments: map[string]any{"client_id": "C.0000000000000000"},
	})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "no client C.0000000000000000")
}

// A stuck backend turns into an error the model can act on, not a
// call that never returns.
func TestStuckBackendTimesOut(t *testing.T) {
	api := newFake()
	api.hang = true
	session := connect(t, api, Options{CallTimeout: 200 * time.Millisecond})

	started := time.Now()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_client",
		Arguments: map[string]any{"client_id": mac},
	})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "no answer from the Velociraptor server")
	assert.Less(t, time.Since(started), 5*time.Second)
}

// A server that is down is reported in words, not as gRPC text.
func TestServerDownIsReportedPlainly(t *testing.T) {
	api := newFake()
	api.down = true
	session := connect(t, api, Options{})

	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_client",
		Arguments: map[string]any{"client_id": mac},
	})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	text := toolText(t, res)
	assert.Contains(t, text, "get_client: can't reach the Velociraptor server")
	assert.NotContains(t, text, "dial tcp")
	assert.NotContains(t, text, "Unavailable")
}

// In production the API gives Unavailable to its own errors too
// (api.Status). When the server answers, its words reach the model,
// not "the server may be down".
func TestServerErrorsAreNotCalledDown(t *testing.T) {
	api := newFake()
	api.getClientErr = status.Error(codes.Unavailable, "Invalid client id: bad spec")
	session := connect(t, api, Options{})

	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_client",
		Arguments: map[string]any{"client_id": mac},
	})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	text := toolText(t, res)
	assert.Contains(t, text, "get_client: Invalid client id: bad spec")
	assert.NotContains(t, text, "can't reach")
	assert.NotContains(t, text, "rpc error")
}

// A call that lost its connection is reported as the server being
// unreachable, even if the server is back by the time of the ping: a
// restart mid-call.
func TestLostConnectionIsReportedPlainly(t *testing.T) {
	for _, msg := range []string{
		"error reading from server: EOF",
		"transport is closing",
		"the connection is draining",
		`last connection error: connection error: desc = "transport: Error while dialing: dial tcp 127.0.0.1:8001: connect: connection refused"`,
		"transport: Error while dialing: dial tcp 127.0.0.1:8001: connect: connection refused",
	} {
		api := newFake()
		api.getClientErr = status.Error(codes.Unavailable, msg)
		session := connect(t, api, Options{})
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
			Name:      "get_client",
			Arguments: map[string]any{"client_id": mac},
		})
		require.NoError(t, err)
		text := toolText(t, res)
		assert.Contains(t, text, "get_client: can't reach the Velociraptor server", msg)
	}
	assert.False(t, isTransportError(status.Error(codes.Unavailable, "Invalid client id: bad spec")))
}

// A ping the server refuses still means the server is up: a query-only
// user may lack the read_results the ping needs.
func TestRefusedPingMeansTheServerIsUp(t *testing.T) {
	api := newFake()
	api.getClientErr = status.Error(codes.Unavailable, "Invalid client id: bad spec")
	api.artifactsErr = status.Error(codes.PermissionDenied, "Permission denied: [READ_RESULTS]")
	session := connect(t, api, Options{})
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_client",
		Arguments: map[string]any{"client_id": mac},
	})
	require.NoError(t, err)
	text := toolText(t, res)
	assert.Contains(t, text, "get_client: Invalid client id: bad spec")
	assert.NotContains(t, text, "can't reach")
}

// The instructions say what start_hunt really does.
func TestInstructionsFollowStartHuntConfirmation(t *testing.T) {
	asks := connect(t, newFake(), Options{}).InitializeResult().Instructions
	assert.Contains(t, asks, "start_hunt, which\nasks the user to confirm. Follow it")

	unattended := connect(t, newFake(), Options{StartHuntWithoutConfirmation: true}).
		InitializeResult().Instructions
	assert.Contains(t, unattended, "without asking the user")
	assert.NotContains(t, unattended, "asks the user to confirm")
	assert.NotContains(t, unattended, "%!")
}

// ------------------------------------------ force needs confirmation

func forceWindowsPslist(t *testing.T, session *sdk.ClientSession) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "collect_artifact",
		Arguments: map[string]any{
			"client_id": mac, "artifact": "Windows.System.Pslist", "force": true},
	})
	require.NoError(t, err)
	return res
}

func answering(action string, confirm bool, asked *[]string) *sdk.ClientOptions {
	return &sdk.ClientOptions{
		ElicitationHandler: func(ctx context.Context, req *sdk.ElicitRequest) (
			*sdk.ElicitResult, error) {
			*asked = append(*asked, req.Params.Message)
			if action != "accept" {
				return &sdk.ElicitResult{Action: action}, nil
			}
			return &sdk.ElicitResult{Action: "accept",
				Content: map[string]any{"confirm": confirm}}, nil
		},
	}
}

var collectTier = Options{Tiers: map[string]bool{TierRead: true, TierCollect: true}}

func TestForceRunsWhenTheUserConfirms(t *testing.T) {
	api := newFake()
	asked := []string{}
	session := connectWith(t, api, collectTier, answering("accept", true, &asked))

	res := forceWindowsPslist(t, session)
	assert.False(t, res.IsError, toolText(t, res))
	require.Len(t, asked, 1)
	assert.Contains(t, asked[0], "Windows.System.Pslist")
	assert.Contains(t, asked[0], "runs darwin")
	assert.Len(t, api.collected, 1)
}

func TestForceIsRefusedWhenTheUserDeclines(t *testing.T) {
	for _, answer := range []struct {
		action  string
		confirm bool
	}{{"decline", false}, {"cancel", false}, {"accept", false}} {
		api := newFake()
		asked := []string{}
		session := connectWith(t, api, collectTier,
			answering(answer.action, answer.confirm, &asked))

		res := forceWindowsPslist(t, session)
		assert.True(t, res.IsError, answer.action)
		assert.Contains(t, toolText(t, res), "did not confirm")
		assert.Len(t, asked, 1)
		assert.Len(t, api.collected, 0, "collected after %v", answer.action)
	}
}

func TestForceIsRefusedWhenTheClientCannotAsk(t *testing.T) {
	api := newFake()
	session := connect(t, api, collectTier)

	res := forceWindowsPslist(t, session)
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "cannot ask")
	assert.Len(t, api.collected, 0)
}

func TestForceWithoutConfirmationForUnattendedAgents(t *testing.T) {
	api := newFake()
	opts := collectTier
	opts.ForceWithoutConfirmation = true
	session := connect(t, api, opts)

	res := forceWindowsPslist(t, session)
	assert.False(t, res.IsError, toolText(t, res))
	assert.Len(t, api.collected, 1)
}

func TestWrongOSWithoutForceNeverAsks(t *testing.T) {
	api := newFake()
	asked := []string{}
	session := connectWith(t, api, collectTier, answering("accept", true, &asked))

	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "collect_artifact",
		Arguments: map[string]any{
			"client_id": mac, "artifact": "Windows.System.Pslist"},
	})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "they will be asked to confirm")
	assert.Len(t, asked, 0)
	assert.Len(t, api.collected, 0)
}

func TestResultsSurfacesGetTableError(t *testing.T) {
	api := newFake()
	api.table = &api_proto.GetTableResponse{
		Error: &api_proto.Error{
			Code: api_proto.ErrorCode_ERROR,
			Str:  "corrupt result table",
		},
	}
	s := newTestServer(api)
	_, err := s.getResults(context.Background(), ResultsIn{
		ClientID: mac, FlowID: "F.DONE", Artifact: "Generic.Client.Info/BasicInformation",
	})
	require.ErrorContains(t, err, "corrupt result table")
}

func TestForceRefusedWhenClientOnlySupportsURLElicitation(t *testing.T) {
	api := newFake()
	session := connectWith(t, api, collectTier, &sdk.ClientOptions{
		Capabilities: &sdk.ClientCapabilities{
			Elicitation: &sdk.ElicitationCapabilities{
				URL: &sdk.URLElicitationCapabilities{},
			},
		},
	})

	res := forceWindowsPslist(t, session)
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "cannot ask")
	assert.Empty(t, api.collected)
}

// ------------------------------------- Counts and notes (audit fixes)

// A list cut to fit the reply says to continue from next_start_row,
// which it sets, not to narrow the search.
func TestCutListsSayToContinue(t *testing.T) {
	s := newTestServer(newFake())
	s.opts.MaxReplyBytes = 4000
	out, err := s.findClients(context.Background(), FindClientsIn{Limit: 100})
	require.NoError(t, err)
	require.NotZero(t, out.NextStartRow)
	assert.Equal(t, uint64(len(out.Clients)), out.NextStartRow)
	assert.Contains(t, out.Note, "continue from next_start_row")
	assert.NotContains(t, out.Note, "narrow the search")
}

// list_artifacts can't page: it says when more artifacts match than
// it shows.
func TestListArtifactsSaysWhenMoreMatch(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	ctx := context.Background()

	api.searchMatches = 5
	out, err := s.listArtifacts(ctx, ListArtifactsIn{Limit: 5})
	require.NoError(t, err)
	assert.Len(t, out.Artifacts, 5)
	assert.Empty(t, out.Note, "exactly the limit is not more")

	api.searchMatches = 6
	out, err = s.listArtifacts(ctx, ListArtifactsIn{Limit: 5})
	require.NoError(t, err)
	assert.Len(t, out.Artifacts, 5)
	assert.Contains(t, out.Note, "More than 5 artifacts match")
	assert.Contains(t, out.Note, "limit (at most 100)")

	api.searchMatches = 150
	out, err = s.listArtifacts(ctx, ListArtifactsIn{Limit: 100})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "More than 100 artifacts match: narrow the search.")

	// Cut to fit: still says there are more, and to narrow the search.
	s.opts.MaxReplyBytes = 3000
	out, err = s.listArtifacts(ctx, ListArtifactsIn{Limit: 100})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "of more than 100 artifacts")
	assert.Contains(t, out.Note, "narrow the search")
}

// A result set with no index can't be paged and has no known size.
// A result set with no index has no known size, but still pages: the
// API returns up to 100 rows from start_row (api/tables.GetTable).
func TestResultsWithoutAnIndex(t *testing.T) {
	api := newFake()
	s := newTestServer(api)
	ctx := context.Background()
	in := ResultsIn{ClientID: mac, FlowID: "F.DONE", Artifact: "Generic.Client.Info/BasicInformation"}

	// A short page is the end.
	api.table = table(-1, 3, 10, "Name")
	out, err := s.getResults(ctx, in)
	require.NoError(t, err)
	assert.Len(t, out.Rows, 3)
	assert.Zero(t, out.NextStartRow)
	assert.Contains(t, out.Note, "no index")
	assert.Contains(t, out.Note, "3 rows from row 0")
	assert.NotContains(t, out.Note, "continue")

	// A full page may not be.
	api.table = table(-1, noIndexRows, 10, "Name")
	in.StartRow = 200
	out, err = s.getResults(ctx, in)
	require.NoError(t, err)
	assert.Len(t, out.Rows, noIndexRows)
	assert.Equal(t, uint64(300), out.NextStartRow)
	assert.Contains(t, out.Note, "100 rows from row 200")
	assert.Contains(t, out.Note, "continue from next_start_row")

	// A page cut to fit goes on after the rows shown.
	api.table = table(-1, noIndexRows, 2000, "Name")
	out, err = s.getResults(ctx, in)
	require.NoError(t, err)
	assert.Less(t, len(out.Rows), noIndexRows)
	assert.Equal(t, uint64(200+len(out.Rows)), out.NextStartRow)
	assert.Contains(t, out.Note, "Page cut to")

	// Past the end.
	api.table = table(-1, 0, 10, "Name")
	out, err = s.getResults(ctx, in)
	require.NoError(t, err)
	assert.Zero(t, out.NextStartRow)
	assert.Contains(t, out.Note, "start_row 200 is past its end")
}

// Rows from a collection that is still running are the rows so far.
func TestResultsWhileTheCollectionRuns(t *testing.T) {
	api := newFake()
	api.table = table(42, 3, 10, "Name")
	s := newTestServer(api)

	out, err := s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.BUSY",
		Artifact: "MacOS.Search.FileFinder", Rows: 3})
	require.NoError(t, err)
	assert.Len(t, out.Rows, 3)
	assert.Contains(t, out.Note, "The collection is still running: more rows may arrive")

	out, err = s.getResults(context.Background(), ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "Generic.Client.Info/BasicInformation", Rows: 3})
	require.NoError(t, err)
	assert.Empty(t, out.Note, "a finished collection's rows are all there is")
}
