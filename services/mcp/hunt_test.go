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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
)

// fakeHunts adds the hunt API calls to fakeAPI.
type fakeHunts struct {
	*fakeAPI

	hunts       map[string]*api_proto.Hunt
	created     []*api_proto.Hunt
	mutations   []*api_proto.HuntMutation
	estimate    uint64
	estimateErr error
	results     *api_proto.GetTableResponse
	flows       *api_proto.GetTableResponse

	// order is the hunt index, newest first, as GetHuntTable pages
	// through it. It can name hunts missing from hunts, like an index
	// that lags behind the dispatcher.
	order     []string
	huntTable *api_proto.GetTableResponse

	// Like the real server, which applies ModifyHunt through the
	// journal: a new state shows only after this many GetHunt calls.
	// Negative means it never shows within the test.
	lag     int
	pending map[string]api_proto.Hunt_State

	// GetHunt fails for the hunt CreateHunt made.
	failNewHunt bool

	// What GetHunt fails with, by hunt.
	getHuntErr map[string]error

	// If set, the state a hunt moves to right after ModifyHunt, as
	// when it expires or a user changes it: not the state asked for.
	meanwhile api_proto.Hunt_State
}

func newHuntFake() *fakeHunts {
	return &fakeHunts{
		fakeAPI: newFake(),
		hunts: map[string]*api_proto.Hunt{
			"H.PAUSED": {HuntId: "H.PAUSED", State: api_proto.Hunt_PAUSED,
				HuntDescription: "Find the bad thing",
				Artifacts:       []string{"Generic.Client.Info"},
				ArtifactSources: []string{"Generic.Client.Info/BasicInformation"},
				Condition: &api_proto.HuntCondition{
					Labels: &api_proto.HuntLabelCondition{Label: []string{"servers"}}}},
			"H.RUNNING": {HuntId: "H.RUNNING", State: api_proto.Hunt_RUNNING,
				Artifacts:       []string{"Generic.Client.Info"},
				ArtifactSources: []string{"Generic.Client.Info/BasicInformation"},
				Stats: &api_proto.HuntStats{TotalClientsScheduled: 4,
					TotalFinishedClients: 1, TotalCollectedRows: 4321}},
			"H.STOPPED": {HuntId: "H.STOPPED", State: api_proto.Hunt_STOPPED},
		},
		estimate: 42,
		order:    []string{"H.PAUSED", "H.RUNNING", "H.STOPPED"},
	}
}

func (self *fakeHunts) GetHunt(ctx context.Context, in *api_proto.GetHuntRequest,
	opts ...grpc.CallOption) (*api_proto.Hunt, error) {
	if state, ok := self.pending[in.HuntId]; ok {
		if self.lag == 0 {
			self.hunts[in.HuntId].State = state
			delete(self.pending, in.HuntId)
		} else if self.lag > 0 {
			self.lag--
		}
	}
	if self.failNewHunt && in.HuntId == "H.NEW" {
		return nil, fmt.Errorf("hunt not found")
	}
	if err, ok := self.getHuntErr[in.HuntId]; ok {
		return nil, err
	}
	if h, ok := self.hunts[in.HuntId]; ok {
		return h, nil
	}
	// What api.Status makes of HuntNotFoundError.
	return nil, status.Error(codes.NotFound, "Not Found")
}

// GetHuntTable pages through order like the real hunt table: the
// GUI's columns, only HuntId filled in, and the real total.
func (self *fakeHunts) GetHuntTable(ctx context.Context, in *api_proto.GetTableRequest,
	opts ...grpc.CallOption) (*api_proto.GetTableResponse, error) {
	if self.huntTable != nil {
		return self.huntTable, nil
	}
	out := &api_proto.GetTableResponse{
		Columns: []string{"State", "Tags", "HuntId", "Description",
			"Created", "Started", "Expires", "Scheduled", "Creator"},
		TotalRows: int64(len(self.order)),
	}
	for i := in.StartRow; i < uint64(len(self.order)) &&
		uint64(len(out.Rows)) < in.Rows; i++ {
		data, _ := json.Marshal([]any{
			"", nil, self.order[i], "", 0, 0, 0, 0, ""})
		out.Rows = append(out.Rows, &api_proto.Row{Json: string(data)})
	}
	return out, nil
}

func (self *fakeHunts) EstimateHunt(ctx context.Context, in *api_proto.HuntEstimateRequest,
	opts ...grpc.CallOption) (*api_proto.HuntStats, error) {
	if self.estimateErr != nil {
		return nil, self.estimateErr
	}
	return &api_proto.HuntStats{TotalClientsScheduled: self.estimate}, nil
}

func (self *fakeHunts) CreateHunt(ctx context.Context, in *api_proto.Hunt,
	opts ...grpc.CallOption) (*api_proto.StartFlowResponse, error) {
	self.created = append(self.created, in)
	h := proto.Clone(in).(*api_proto.Hunt)
	h.HuntId = "H.NEW"
	self.hunts["H.NEW"] = h
	return &api_proto.StartFlowResponse{FlowId: "H.NEW"}, nil
}

func (self *fakeHunts) ModifyHunt(ctx context.Context, in *api_proto.HuntMutation,
	opts ...grpc.CallOption) (*emptypb.Empty, error) {
	self.mutations = append(self.mutations, in)
	if h, ok := self.hunts[in.HuntId]; ok && self.meanwhile != 0 {
		h.State = self.meanwhile
	}
	if _, ok := self.hunts[in.HuntId]; ok {
		if self.pending == nil {
			self.pending = map[string]api_proto.Hunt_State{}
		}
		self.pending[in.HuntId] = in.State
	}
	return &emptypb.Empty{}, nil
}

func (self *fakeHunts) GetHuntResults(ctx context.Context, in *api_proto.GetHuntResultsRequest,
	opts ...grpc.CallOption) (*api_proto.GetTableResponse, error) {
	if self.results == nil {
		return &api_proto.GetTableResponse{}, nil
	}
	return self.results, nil
}

func (self *fakeHunts) GetHuntFlows(ctx context.Context, in *api_proto.GetTableRequest,
	opts ...grpc.CallOption) (*api_proto.GetTableResponse, error) {
	if self.flows == nil {
		return &api_proto.GetTableResponse{}, nil
	}
	return self.flows, nil
}

func newHuntServer(api *fakeHunts) *Server {
	return &Server{
		get_api: func() api_proto.APIClient { return api },
		opts:    Options{}.withDefaults(),
	}
}

// connectHunts serves the tools, hunt tier included, over an
// in-memory transport.
func connectHunts(t *testing.T, api *fakeHunts, opts Options,
	client_opts *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	opts.Tiers = map[string]bool{TierRead: true, TierHunt: true}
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

func callTool(t *testing.T, session *sdk.ClientSession, name string,
	args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: name, Arguments: args})
	require.NoError(t, err)
	return res
}

// ------------------------------------------------------------- Create

func TestCreateHuntIsPausedTaggedAndLimited(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	out, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts:   []string{"Windows.System.Pslist"},
		Description: "Look for odd processes",
		Labels:      []string{"servers"},
	})
	require.NoError(t, err)
	require.Len(t, api.created, 1)

	h := api.created[0]
	assert.Equal(t, api_proto.Hunt_PAUSED, h.State)
	assert.Equal(t, []string{huntTag}, h.Tags)
	assert.Equal(t, s.opts.CollectMaxRows, h.StartRequest.MaxRows)
	assert.Equal(t, s.opts.CollectTimeout, h.StartRequest.Timeout)

	// A Windows artifact only targets Windows clients.
	assert.Equal(t, api_proto.HuntOsCondition_WINDOWS, h.Condition.Os.Os)
	assert.Equal(t, []string{"servers"}, h.Condition.Labels.Label)

	assert.Equal(t, uint64(42), out.EstimatedClients)
	assert.Equal(t, "paused", out.Hunt.State)
	assert.Contains(t, out.Note, "Targets windows clients only")
	assert.Contains(t, out.Note, "nothing runs until start_hunt (the user is asked to confirm)")
	assert.Empty(t, api.mutations, "create_hunt must not start the hunt")

	// Without confirmation, the note doesn't promise a question.
	s.opts.StartHuntWithoutConfirmation = true
	out, err = s.createHunt(context.Background(), CreateHuntIn{
		Artifacts: []string{"Generic.Client.Info"}, Description: "Unattended"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "does not ask the user")
	assert.NotContains(t, out.Note, "asked to confirm")
}

func TestCreateHuntGuards(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	ctx := context.Background()

	_, err := s.createHunt(ctx, CreateHuntIn{Artifacts: []string{"Generic.Client.Info"}})
	require.ErrorContains(t, err, "description are required")

	_, err = s.createHunt(ctx, CreateHuntIn{Artifacts: []string{"Nope"}, Description: "x"})
	require.ErrorContains(t, err, "no artifact")

	_, err = s.createHunt(ctx, CreateHuntIn{Artifacts: []string{"MacOS.Sys.Pslist"},
		Description: "x", Parameters: map[string]map[string]string{
			"MacOS.Sys.Pslist": {"nope": "1"}}})
	require.ErrorContains(t, err, "no parameter")

	_, err = s.createHunt(ctx, CreateHuntIn{Artifacts: []string{"Windows.System.Pslist"},
		Description: "x", OS: "linux"})
	require.ErrorContains(t, err, "is for windows, but os is linux")

	_, err = s.createHunt(ctx, CreateHuntIn{Artifacts: []string{"Generic.Client.Info"},
		Description: "x", OS: "plan9"})
	require.ErrorContains(t, err, "unknown os")

	assert.Empty(t, api.created)
}

func TestCreateHuntGenericArtifactTargetsAllClients(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	out, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts: []string{"Generic.Client.Info"}, Description: "Inventory"})
	require.NoError(t, err)
	assert.Nil(t, api.created[0].Condition.Os)
	assert.Equal(t, "all clients", out.Hunt.Targets)
}

func TestCreateHuntWithSeveralArtifacts(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	out, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts: []string{"Generic.Client.Info", "MacOS.Sys.Pslist",
			"Generic.Client.Info", " "},
		Parameters: map[string]map[string]string{
			"MacOS.Sys.Pslist": {"processRegex": "ssh"}},
		Description: "Inventory and processes",
	})
	require.NoError(t, err)
	require.Len(t, api.created, 1)

	// Repeated and empty names are dropped, in order.
	req := api.created[0].StartRequest
	assert.Equal(t, []string{"Generic.Client.Info", "MacOS.Sys.Pslist"}, req.Artifacts)
	require.Len(t, req.Specs, 2)
	assert.Equal(t, "Generic.Client.Info", req.Specs[0].Artifact)
	assert.Empty(t, req.Specs[0].Parameters.Env)
	assert.Equal(t, "MacOS.Sys.Pslist", req.Specs[1].Artifact)
	require.Len(t, req.Specs[1].Parameters.Env, 1)
	assert.Equal(t, "processRegex", req.Specs[1].Parameters.Env[0].Key)
	assert.Equal(t, "ssh", req.Specs[1].Parameters.Env[0].Value)

	// The one OS specific artifact decides the target.
	assert.Equal(t, api_proto.HuntOsCondition_OSX, api.created[0].Condition.Os.Os)
	assert.Contains(t, out.Note, "Targets darwin clients only, as MacOS.Sys.Pslist is written for darwin")
}

// Parameters say which artifact they belong to: two artifacts can
// have a parameter of the same name.
func TestHuntParametersNameTheirArtifact(t *testing.T) {
	api := newHuntFake()
	api.artifacts["Generic.System.Pstree"] = &artifacts_proto.Artifact{Name: "Generic.System.Pstree",
		Parameters: []*artifacts_proto.ArtifactParameter{{Name: "PidFilter"}}}
	api.artifacts["Generic.System.ProcessSiblings"] = &artifacts_proto.Artifact{
		Name:       "Generic.System.ProcessSiblings",
		Parameters: []*artifacts_proto.ArtifactParameter{{Name: "PidFilter"}}}
	s := newHuntServer(api)
	out, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts: []string{"Generic.System.Pstree", "Generic.System.ProcessSiblings"},
		Parameters: map[string]map[string]string{
			"Generic.System.Pstree":          {"PidFilter": "111"},
			"Generic.System.ProcessSiblings": {"PidFilter": "222"}},
		Description: "Two artifacts, one parameter name"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"Generic.System.Pstree: PidFilter=111",
		"Generic.System.ProcessSiblings: PidFilter=222",
	}, out.Hunt.Parameters)
}

// If the new hunt can't be read back, the reply says where its result
// sets are.
func TestCreateHuntReadBackFails(t *testing.T) {
	api := newHuntFake()
	api.failNewHunt = true
	s := newHuntServer(api)
	out, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts: []string{"Generic.Client.Info"}, Description: "x"})
	require.NoError(t, err)
	assert.Equal(t, "H.NEW", out.Hunt.HuntID)
	assert.Empty(t, out.Hunt.ResultSets)
	assert.Contains(t, out.Note, "result_sets is empty here; get_hunt shows them")
}

func TestCreateHuntSeveralArtifactsGuards(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	ctx := context.Background()

	// One hunt targets one OS.
	_, err := s.createHunt(ctx, CreateHuntIn{
		Artifacts:   []string{"Windows.System.Pslist", "MacOS.Sys.Pslist"},
		Description: "x"})
	require.ErrorContains(t, err, "one hunt can only target one OS")

	// Every artifact is checked, not just the first.
	_, err = s.createHunt(ctx, CreateHuntIn{
		Artifacts:   []string{"Generic.Client.Info", "Nope"},
		Description: "x"})
	require.ErrorContains(t, err, "no artifact")

	// Parameters must belong to an artifact in the hunt.
	_, err = s.createHunt(ctx, CreateHuntIn{
		Artifacts:   []string{"Generic.Client.Info"},
		Parameters:  map[string]map[string]string{"MacOS.Sys.Pslist": {"processRegex": "x"}},
		Description: "x"})
	require.ErrorContains(t, err, "not in artifacts")

	// Only empty names is no artifacts.
	_, err = s.createHunt(ctx, CreateHuntIn{Artifacts: []string{" "}, Description: "x"})
	require.ErrorContains(t, err, "artifacts and description are required")

	assert.Empty(t, api.created)
}

// -------------------------------------------------------------- Start

func TestStartHuntAsksWithTheEstimate(t *testing.T) {
	api := newHuntFake()
	asked := []string{}
	session := connectHunts(t, api, Options{}, answering("accept", true, &asked))

	res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": "H.PAUSED"})
	assert.False(t, res.IsError, toolText(t, res))
	require.Len(t, asked, 1)
	assert.Contains(t, asked[0], "H.PAUSED")
	assert.Contains(t, asked[0], "about 42 clients")
	assert.Contains(t, asked[0], "labels servers")
	require.Len(t, api.mutations, 1)
	assert.Equal(t, api_proto.Hunt_RUNNING, api.mutations[0].State)
}

func TestStartHuntIsRefusedWhenTheUserDeclines(t *testing.T) {
	for _, answer := range []struct {
		action  string
		confirm bool
	}{{"decline", false}, {"cancel", false}, {"accept", false}} {
		api := newHuntFake()
		asked := []string{}
		session := connectHunts(t, api, Options{},
			answering(answer.action, answer.confirm, &asked))

		res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": "H.PAUSED"})
		assert.True(t, res.IsError, answer.action)
		assert.Contains(t, toolText(t, res), "did not confirm")
		assert.Empty(t, api.mutations, "started after %v", answer.action)
	}
}

func TestStartHuntIsRefusedWhenTheClientCannotAsk(t *testing.T) {
	api := newHuntFake()
	session := connectHunts(t, api, Options{}, nil)

	res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": "H.PAUSED"})
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "cannot ask")
	assert.Empty(t, api.mutations)
}

func TestStartHuntWithoutConfirmationForUnattendedAgents(t *testing.T) {
	api := newHuntFake()
	session := connectHunts(t, api, Options{StartHuntWithoutConfirmation: true}, nil)

	res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": "H.PAUSED"})
	assert.False(t, res.IsError, toolText(t, res))
	require.Len(t, api.mutations, 1)
}

func TestStartHuntOnlyStartsPausedHunts(t *testing.T) {
	api := newHuntFake()
	asked := []string{}
	session := connectHunts(t, api, Options{}, answering("accept", true, &asked))

	for _, id := range []string{"H.RUNNING", "H.STOPPED"} {
		res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": id})
		assert.True(t, res.IsError)
		assert.Contains(t, toolText(t, res), "only a paused hunt can be started")
	}
	res := callTool(t, session, "start_hunt", map[string]any{"hunt_id": "H.NOPE"})
	assert.True(t, res.IsError)
	assert.Empty(t, asked, "asked about a hunt that cannot start")
	assert.Empty(t, api.mutations)
}

// --------------------------------------------------------------- Stop

func TestStopHunt(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	out, err := s.stopHunt(context.Background(), HuntIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	assert.Equal(t, "stopped", out.State)

	_, err = s.stopHunt(context.Background(), HuntIn{HuntID: "H.STOPPED"})
	require.ErrorContains(t, err, "already stopped")
	assert.Len(t, api.mutations, 1)
}

// The server applies start and stop after ModifyHunt returns, so the
// hunt can show its old state for a moment. The tools wait for the
// new state, and never report the old one.
func TestStartAndStopHuntWaitForTheNewState(t *testing.T) {
	defer shortHuntChangeWait()()
	ctx := context.Background()

	api := newHuntFake()
	api.lag = 3
	s := newHuntServer(api)
	s.opts.StartHuntWithoutConfirmation = true
	out, err := s.startHunt(ctx, HuntIn{HuntID: "H.PAUSED"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.State)
	assert.Empty(t, out.Note, "the new state showed in time")

	api.lag = 3
	out, err = s.stopHunt(ctx, HuntIn{HuntID: "H.PAUSED"})
	require.NoError(t, err)
	assert.Equal(t, "stopped", out.State)
	assert.Empty(t, out.Note)
}

func TestStartAndStopHuntReportTheNewStateWhenSlow(t *testing.T) {
	defer shortHuntChangeWait()()
	ctx := context.Background()

	api := newHuntFake()
	api.lag = -1
	s := newHuntServer(api)
	s.opts.StartHuntWithoutConfirmation = true
	out, err := s.startHunt(ctx, HuntIn{HuntID: "H.PAUSED"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.State, "never the old state")
	assert.Contains(t, out.Note, "accepted the change to running")
	assert.Contains(t, out.Note, "Don't repeat the call")

	out, err = s.stopHunt(ctx, HuntIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	assert.Equal(t, "stopped", out.State)
	assert.Contains(t, out.Note, "accepted the change to stopped")
}

// A hunt that moves to some other state meanwhile is reported as it
// is: start_hunt must not say "running" for a hunt that is stopped.
func TestStartHuntReportsAnotherChange(t *testing.T) {
	defer shortHuntChangeWait()()
	api := newHuntFake()
	api.lag = -1
	api.meanwhile = api_proto.Hunt_STOPPED
	s := newHuntServer(api)
	s.opts.StartHuntWithoutConfirmation = true
	out, err := s.startHunt(context.Background(), HuntIn{HuntID: "H.PAUSED"})
	require.NoError(t, err)
	assert.Equal(t, "stopped", out.State)
	assert.Contains(t, out.Note, "accepted the change to running, but the hunt is now stopped")
	assert.NotContains(t, out.Note, "Don't repeat the call")
}

func shortHuntChangeWait() func() {
	wait, poll := huntChangeWait, huntChangePoll
	huntChangeWait, huntChangePoll = 50*time.Millisecond, time.Millisecond
	return func() { huntChangeWait, huntChangePoll = wait, poll }
}

// --------------------------------------------------------------- Read

func TestListHunts(t *testing.T) {
	s := newHuntServer(newHuntFake())
	out, err := s.listHunts(context.Background(), ListHuntsIn{})
	require.NoError(t, err)
	require.Len(t, out.Hunts, 3)
	assert.Equal(t, "paused", out.Hunts[0].State)
	assert.Equal(t, uint64(4), out.Hunts[1].ClientsScheduled)
	assert.Equal(t, int64(3), out.Total)
	assert.Zero(t, out.NextStartRow)
	assert.Empty(t, out.Note)
}

func TestListHuntsPages(t *testing.T) {
	api := newHuntFake()
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("H.MANY%02d", i)
		api.hunts[id] = &api_proto.Hunt{HuntId: id, State: api_proto.Hunt_STOPPED}
		api.order = append(api.order, id)
	}
	s := newHuntServer(api)

	out, err := s.listHunts(context.Background(), ListHuntsIn{})
	require.NoError(t, err)
	require.Len(t, out.Hunts, 20)
	assert.Equal(t, int64(33), out.Total)
	assert.Equal(t, uint64(20), out.NextStartRow)
	assert.Equal(t, "H.PAUSED", out.Hunts[0].HuntID)

	out, err = s.listHunts(context.Background(), ListHuntsIn{StartRow: 20})
	require.NoError(t, err)
	require.Len(t, out.Hunts, 13)
	assert.Equal(t, "H.MANY17", out.Hunts[0].HuntID)
	assert.Zero(t, out.NextStartRow)
}

func TestListHuntsSkipsVanishedHunts(t *testing.T) {
	api := newHuntFake()
	api.order = []string{"H.PAUSED", "H.GONE", "H.RUNNING"}
	s := newHuntServer(api)

	out, err := s.listHunts(context.Background(), ListHuntsIn{})
	require.NoError(t, err)
	require.Len(t, out.Hunts, 2)
	assert.Equal(t, "H.PAUSED", out.Hunts[0].HuntID)
	assert.Equal(t, "H.RUNNING", out.Hunts[1].HuntID)
}

// Only a hunt that is gone is left out; any other error is the
// tool's, not a hunt quietly missing from the list.
func TestListHuntsReportsOtherErrors(t *testing.T) {
	api := newHuntFake()
	api.getHuntErr = map[string]error{
		"H.RUNNING": status.Error(codes.PermissionDenied, "not allowed")}
	s := newHuntServer(api)
	_, err := s.listHunts(context.Background(), ListHuntsIn{})
	require.ErrorContains(t, err, "not allowed")
}

// A page cut to fit goes on from the row after the last hunt shown,
// counting the rows of hunts left out before it, so the next page
// neither repeats nor skips a hunt.
func TestListHuntsCutAfterSkippedHunts(t *testing.T) {
	api := newHuntFake()
	api.order = []string{"H.GONE1", "H.GONE2"}
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("H.BIG%02d", i)
		api.hunts[id] = &api_proto.Hunt{HuntId: id, State: api_proto.Hunt_STOPPED,
			HuntDescription: strings.Repeat("d", 1500)}
		api.order = append(api.order, id)
	}
	s := newHuntServer(api)
	s.opts.MaxReplyBytes = 8000
	seen := map[string]bool{}
	start := uint64(0)
	cut := false
	for page := 0; page < 30; page++ {
		out, err := s.listHunts(context.Background(), ListHuntsIn{StartRow: start, Limit: 100})
		require.NoError(t, err)
		cut = cut || strings.Contains(out.Note, "to stay under the reply size limit")
		for _, h := range out.Hunts {
			assert.False(t, seen[h.HuntID], "%s shown twice", h.HuntID)
			seen[h.HuntID] = true
		}
		if out.NextStartRow == 0 {
			break
		}
		start = out.NextStartRow
	}
	assert.True(t, cut, "the first page is cut to fit")
	assert.Len(t, seen, 30, "every hunt shown once")
}

func TestListHuntsPastTheEnd(t *testing.T) {
	s := newHuntServer(newHuntFake())
	out, err := s.listHunts(context.Background(), ListHuntsIn{StartRow: 10})
	require.NoError(t, err)
	assert.Empty(t, out.Hunts)
	assert.Zero(t, out.NextStartRow)
	assert.Contains(t, out.Note, "past the last hunt")
}

func TestListHuntsSurfacesBackendErrors(t *testing.T) {
	api := newHuntFake()
	api.huntTable = &api_proto.GetTableResponse{
		Error: &api_proto.Error{
			Code: api_proto.ErrorCode_ERROR,
			Str:  "hunt index unreadable",
		},
	}
	s := newHuntServer(api)
	_, err := s.listHunts(context.Background(), ListHuntsIn{})
	require.ErrorContains(t, err, "hunt index unreadable")
}

func TestGetHuntUnknownIsAnError(t *testing.T) {
	s := newHuntServer(newHuntFake())
	_, err := s.getHunt(context.Background(), HuntIn{})
	require.ErrorContains(t, err, "hunt_id is required")
	_, err = s.getHunt(context.Background(), HuntIn{HuntID: "H.NOPE"})
	require.Error(t, err)
}

func TestHuntResultsSaysWhenCapped(t *testing.T) {
	api := newHuntFake()
	api.results = table(0, huntResultsCap, 10, "Hostname", "Name")
	s := newHuntServer(api)

	out, err := s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation",
		StartRow: 90, Rows: 20})
	require.NoError(t, err)
	assert.Len(t, out.Rows, 10)
	assert.Contains(t, out.Note, "first 100 rows only")
	// 1 of its 4 clients has finished: the hunt's count covers that one.
	assert.Contains(t, out.Note, "The hunt's own count, 4321 rows in all its result sets together, "+
		"covers only the clients that have finished")
	assert.Contains(t, out.Note, "get_hunt_flows")
	assert.NotContains(t, out.Note, "run_vql")

	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Len(t, out.Rows, 50)
	assert.Equal(t, uint64(50), out.NextStartRow)
	assert.Contains(t, out.Note, "total_rows counts only them", "the first page says so too")

	// With clients still running, the hunt's count covers only the
	// finished ones, and can be below the rows already returned.
	api.hunts["H.RUNNING"].Stats = &api_proto.HuntStats{
		TotalClientsScheduled: 3, TotalFinishedClients: 0, TotalCollectedRows: 0}
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "The hunt's own count, 0 rows in all its result sets together, "+
		"covers only the clients that have finished, so the full total isn't known yet.")
	assert.NotContains(t, out.Note, "the hunt has collected 0 rows")

	// Once every scheduled client has finished, the count is the total.
	api.hunts["H.RUNNING"].Stats = &api_proto.HuntStats{
		TotalClientsScheduled: 3, TotalFinishedClients: 3, TotalCollectedRows: 4321}
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "the hunt has collected 4321 rows in all its result sets together")

	// The cap note is added to the page's own notes, not in their
	// place: a page cut to fit, and a start_row past the end.
	api.results = table(0, huntResultsCap, 10, "Hostname", "Name")
	for _, row := range api.results.Rows {
		row.Json = strings.Replace(row.Json, `"`, `"`+strings.Repeat("w", 3000), 1)
	}
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation", Rows: 50})
	require.NoError(t, err)
	assert.Less(t, len(out.Rows), 50)
	assert.Contains(t, out.Note, "Page cut to")
	assert.Contains(t, out.Note, "first 100 rows only")

	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation", StartRow: 150})
	require.NoError(t, err)
	assert.Empty(t, out.Rows)
	assert.Contains(t, out.Note, "start_row 150 is past the end")
	assert.Contains(t, out.Note, "first 100 rows only")
}

// With the query tier, the model can read all of a hunt's rows.
func TestHuntResultsPointsAtRunVQL(t *testing.T) {
	api := newHuntFake()
	api.results = table(0, huntResultsCap, 10, "Hostname", "Name")
	s := newHuntServer(api)
	s.opts.Tiers = map[string]bool{TierQuery: true}

	out, err := s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation",
		StartRow: 90, Rows: 20})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "first 100 rows only")
	assert.Contains(t, out.Note, `run_vql with SELECT * FROM hunt_results(hunt_id="H.RUNNING", `+
		`artifact="Generic.Client.Info/BasicInformation")`)
}

func TestHuntResultsUnknownSetListsTheRightOnes(t *testing.T) {
	s := newHuntServer(newHuntFake())
	_, err := s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info"})
	require.ErrorContains(t, err, "Generic.Client.Info/BasicInformation")

	_, err = s.getHuntResults(context.Background(), HuntResultsIn{HuntID: "H.RUNNING"})
	require.ErrorContains(t, err, "artifact is required")
}

// Rows from a running hunt are the rows so far, even when every
// scheduled client has finished: offline clients join later.
func TestHuntResultsSayWhileRunning(t *testing.T) {
	api := newHuntFake()
	api.results = table(0, 3, 10, "Hostname")
	api.hunts["H.RUNNING"].Stats = &api_proto.HuntStats{
		TotalClientsScheduled: 1, TotalFinishedClients: 1}
	s := newHuntServer(api)
	out, err := s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Len(t, out.Rows, 3)
	assert.Contains(t, out.Note, "The hunt is still running, so these are the rows so far: "+
		"1 of 1 scheduled clients have finished")

	// At its client limit, a hunt takes no more clients: once those
	// have finished, its rows are all there will be.
	api.hunts["H.RUNNING"].ClientLimit = 1
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Empty(t, out.Note)

	api.hunts["H.RUNNING"].ClientLimit = 2
	api.hunts["H.RUNNING"].Stats = &api_proto.HuntStats{
		TotalClientsScheduled: 2, TotalFinishedClients: 1}
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "1 of 2 scheduled clients have finished. "+
		"It has reached its client limit, so only those may add rows.")

	// A stopped hunt's rows are all there will be.
	api.hunts["H.STOPPED"].ArtifactSources = []string{"Generic.Client.Info/BasicInformation"}
	out, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.STOPPED", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Empty(t, out.Note)
}

func TestHuntResultsEmptyWhileRunning(t *testing.T) {
	s := newHuntServer(newHuntFake())
	out, err := s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "1 of 4 scheduled clients have finished")
}

func TestHuntFlowsUseCollectionStateNames(t *testing.T) {
	api := newHuntFake()
	row, _ := json.Marshal([]any{mac, "Mac", "F.1", 1700000000000, "FINISHED", 3, 0, 12})
	api.flows = &api_proto.GetTableResponse{
		Columns: []string{"ClientId", "Hostname", "FlowId", "StartedTime",
			"State", "Duration", "TotalBytes", "TotalRows"},
		Rows:      []*api_proto.Row{{Json: string(row)}},
		TotalRows: 1,
	}
	s := newHuntServer(api)
	out, err := s.getHuntFlows(context.Background(), HuntFlowsIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	require.Len(t, out.Rows, 1)
	assert.Equal(t, "finished", out.Rows[0]["State"])
	assert.Equal(t, "2023-11-14T22:13:20Z", out.Rows[0]["StartedTime"])
	assert.NotContains(t, out.Note, "queued")
}

func TestHuntFlowsSayQueued(t *testing.T) {
	api := newHuntFake()
	row, _ := json.Marshal([]any{mac, "Mac", "F.1", 0, "RUNNING", 0, 0, 0})
	api.flows = &api_proto.GetTableResponse{
		Columns: []string{"ClientId", "Hostname", "FlowId", "StartedTime",
			"State", "Duration", "TotalBytes", "TotalRows"},
		Rows:      []*api_proto.Row{{Json: string(row)}},
		TotalRows: 1,
	}
	s := newHuntServer(api)
	out, err := s.getHuntFlows(context.Background(), HuntFlowsIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	require.Len(t, out.Rows, 1)
	assert.Equal(t, "queued", out.Rows[0]["State"])
	assert.Contains(t, out.Note, "1 collection on this page is queued")

	// A RUNNING row with rows is one the client is running, though the
	// server doesn't track it in flight (checks off, or an older client).
	row, _ = json.Marshal([]any{mac, "Mac", "F.1", 0, "RUNNING", 0, 0, 12})
	api.flows.Rows = []*api_proto.Row{{Json: string(row)}}
	out, err = s.getHuntFlows(context.Background(), HuntFlowsIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.Rows[0]["State"])
	assert.NotContains(t, out.Note, "queued")

	// The client has reported (the start time is set from its first
	// status), but has no rows or bytes yet and ran for under a second.
	row, _ = json.Marshal([]any{mac, "Mac", "F.1", 1700000000000, "RUNNING", 0, 0, 0})
	api.flows.Rows = []*api_proto.Row{{Json: string(row)}}
	out, err = s.getHuntFlows(context.Background(), HuntFlowsIn{HuntID: "H.RUNNING"})
	require.NoError(t, err)
	assert.Equal(t, "running", out.Rows[0]["State"])
	assert.NotContains(t, out.Note, "queued")
}

// Past the last row the API reports a total of 0: that is not "no
// clients have run this hunt".
func TestHuntFlowsPastTheEnd(t *testing.T) {
	s := newHuntServer(newHuntFake())
	ctx := context.Background()

	out, err := s.getHuntFlows(ctx, HuntFlowsIn{HuntID: "H.RUNNING", StartRow: 5})
	require.NoError(t, err)
	assert.Empty(t, out.Rows)
	assert.Contains(t, out.Note, "start_row 5 is past the last collection: the hunt has 4 scheduled so far")
	assert.NotContains(t, out.Note, "No clients have run")

	out, err = s.getHuntFlows(ctx, HuntFlowsIn{HuntID: "H.PAUSED"})
	require.NoError(t, err)
	assert.Contains(t, out.Note, "No clients have run this hunt yet; it is paused.")
}

func TestHuntToolsNeedTheHuntTier(t *testing.T) {
	session := connect(t, newFake(), collectTier)
	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	names := []string{}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	assert.Contains(t, names, "get_hunt")
	assert.NotContains(t, names, "create_hunt")
	assert.NotContains(t, names, "start_hunt")
	assert.NotContains(t, names, "stop_hunt")
}

// start_hunt reaches the fleet, so it is marked destructive, and its
// description matches whether the user will actually be asked.
func TestStartHuntDescribesConfirmation(t *testing.T) {
	startHunt := func(opts Options) *sdk.Tool {
		session := connectHunts(t, newHuntFake(), opts, nil)
		res, err := session.ListTools(context.Background(), nil)
		require.NoError(t, err)
		for _, tool := range res.Tools {
			if tool.Name == "start_hunt" {
				return tool
			}
		}
		t.Fatal("start_hunt not listed")
		return nil
	}

	asks := startHunt(Options{})
	require.NotNil(t, asks.Annotations.DestructiveHint)
	assert.True(t, *asks.Annotations.DestructiveHint)
	assert.Contains(t, asks.Description, "asked to confirm")

	unattended := startHunt(Options{StartHuntWithoutConfirmation: true})
	require.NotNil(t, unattended.Annotations.DestructiveHint)
	assert.True(t, *unattended.Annotations.DestructiveHint)
	assert.Contains(t, unattended.Description, "without asking")
	assert.NotContains(t, unattended.Description, "asked to confirm")
}

func TestHuntFlowsAndResultsSurfaceBackendErrors(t *testing.T) {
	api := newHuntFake()
	api.flows = &api_proto.GetTableResponse{
		Error: &api_proto.Error{
			Code: api_proto.ErrorCode_ERROR,
			Str:  "hunt index unavailable",
		},
	}
	s := newHuntServer(api)
	_, err := s.getHuntFlows(context.Background(), HuntFlowsIn{HuntID: "H.RUNNING"})
	require.ErrorContains(t, err, "hunt index unavailable")

	api.results = &api_proto.GetTableResponse{
		Error: &api_proto.Error{
			Code: api_proto.ErrorCode_ERROR,
			Str:  "hunt result table unreadable",
		},
	}
	_, err = s.getHuntResults(context.Background(), HuntResultsIn{
		HuntID: "H.RUNNING", Artifact: "Generic.Client.Info/BasicInformation",
	})
	require.ErrorContains(t, err, "hunt result table unreadable")
}

func TestCreateHuntRefusesEventAndServerArtifacts(t *testing.T) {
	api := newHuntFake()
	s := newHuntServer(api)
	for _, name := range []string{"Generic.Client.Stats", "Server.Monitor.Health", "Server.Information.Users"} {
		_, err := s.createHunt(context.Background(), CreateHuntIn{
			Artifacts: []string{"Generic.Client.Info", name}, Description: "Mixed"})
		require.ErrorContains(t, err, name+" is a ")
	}
	assert.Empty(t, api.created)
}

func TestCreateHuntEstimateFailureDoesNotOrphanHunt(t *testing.T) {
	api := newHuntFake()
	api.estimateErr = fmt.Errorf("estimate rpc timeout")
	s := newHuntServer(api)

	_, err := s.createHunt(context.Background(), CreateHuntIn{
		Artifacts:   []string{"Generic.Client.Info"},
		Description: "Should not orphan hunt",
	})
	require.ErrorContains(t, err, "estimate rpc timeout")
	assert.Empty(t, api.created, "CreateHunt must not run if EstimateHunt fails")
}
