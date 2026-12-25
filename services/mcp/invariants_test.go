package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
)

// Rules every paged tool follows, checked across all of them rather
// than tool by tool, so a new tool or note can't quietly break them.

// page is what the rules look at in one reply.
type page struct {
	tool      string
	shown     int
	total     *int64 // known only on the last page
	start     uint64
	next      uint64
	truncated bool
	note      string
}

func checkPage(t *testing.T, p page) {
	t.Helper()
	where := fmt.Sprintf("%s start_row %d: %+v", p.tool, p.start, p)

	// next_start_row is set exactly when rows are left after this
	// page: when the total is known, by it; when it isn't, the list
	// goes on past this page.
	if p.total != nil {
		left := int64(p.start)+int64(p.shown) < *p.total
		assert.Equal(t, left, p.next != 0, "next_start_row while rows are left: "+where)
		if p.shown > 0 {
			assert.LessOrEqual(t, int64(p.start)+int64(p.shown), *p.total, "more rows than the total: "+where)
		}
	} else if p.shown > 0 {
		assert.NotZero(t, p.next, "a page with no total goes on: "+where)
	}
	if p.next != 0 {
		assert.Equal(t, p.start+uint64(p.shown), p.next, "next_start_row follows this page: "+where)
		assert.NotContains(t, p.note, "narrow the search for the rest",
			"a page that goes on says to continue, not to narrow: "+where)
	}

	// A reply cut to fit says so.
	if p.truncated {
		assert.NotEmpty(t, p.note, "a cut reply has a note: "+where)
	}

	// Past the end is past the end, not "empty" or "nobody ran it".
	if p.shown == 0 && p.start > 0 {
		assert.Contains(t, p.note, "past the", "past the end says so: "+where)
		assert.NotContains(t, p.note, "No clients have run", where)
		assert.NotContains(t, p.note, "No rows", where)
	}
}

func resultsPage(tool string, out ResultsOut) page {
	return page{tool: tool, shown: len(out.Rows), total: out.TotalRows, start: out.StartRow,
		next: out.NextStartRow, truncated: out.Truncated, note: out.Note}
}

func TestPagingRulesHoldForEveryPagedTool(t *testing.T) {
	ctx := context.Background()

	// find_clients: 100 large clients, a reply cap that cuts pages.
	s := newTestServer(newFake())
	s.opts.MaxReplyBytes = 4000
	for _, start := range []uint64{0, 7, 99, 150} {
		out, err := s.findClients(ctx, FindClientsIn{Limit: 50, StartRow: start})
		require.NoError(t, err)
		checkPage(t, page{tool: "find_clients", shown: len(out.Clients), total: out.Total,
			start: start, next: out.NextStartRow, note: out.Note,
			truncated: strings.Contains(out.Note, "reply size limit")})
	}

	// list_collections: five collections, two to a page.
	flowsTable = &api_proto.GetTableResponse{
		Columns: []string{"FlowId", "State", "_Flow"}}
	for i := 0; i < 5; i++ {
		flowsTable.Rows = append(flowsTable.Rows,
			flowRow(fmt.Sprintf("F.%d", i), "FINISHED", ""))
	}
	for _, start := range []uint64{0, 2, 4, 9} {
		out, err := newTestServer(newFake()).listCollections(ctx,
			ListCollectionsIn{ClientID: mac, Limit: 2, StartRow: start})
		require.NoError(t, err)
		checkPage(t, page{tool: "list_collections", shown: len(out.Collections), total: out.Total,
			start: start, next: out.NextStartRow, note: out.Note})
	}

	// list_hunts: 33 hunts, and a reply cap that cuts pages.
	api := newHuntFake()
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("H.MANY%02d", i)
		api.hunts[id] = &api_proto.Hunt{HuntId: id, State: api_proto.Hunt_STOPPED,
			HuntDescription: strings.Repeat("d", 300)}
		api.order = append(api.order, id)
	}
	hs := newHuntServer(api)
	for _, cap := range []int{24576, 3000} {
		hs.opts.MaxReplyBytes = cap
		for _, start := range []uint64{0, 20, 40} {
			out, err := hs.listHunts(ctx, ListHuntsIn{StartRow: start})
			require.NoError(t, err)
			checkPage(t, page{tool: "list_hunts", shown: len(out.Hunts), total: known(int(out.Total)),
				start: start, next: out.NextStartRow, note: out.Note,
				truncated: strings.Contains(out.Note, "reply size limit")})
		}
	}

	// get_results: a page cut to fit, and a start_row past the end.
	rs := newTestServer(newFake())
	rs.fakeTable(table(0, 500, 1000, "Name"))
	out, err := rs.getResults(ctx, ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "Generic.Client.Info/BasicInformation"})
	require.NoError(t, err)
	checkPage(t, resultsPage("get_results", out))
	rs.fakeTable(table(0, 500, 10, "Name"))
	out, err = rs.getResults(ctx, ResultsIn{ClientID: mac, FlowID: "F.DONE",
		Artifact: "Generic.Client.Info/BasicInformation", StartRow: 600})
	require.NoError(t, err)
	checkPage(t, resultsPage("get_results", out))

	// get_hunt_flows: past the end.
	hf := newHuntFake()
	hf.flows = &api_proto.GetTableResponse{}
	out, err = newHuntServer(hf).getHuntFlows(ctx, HuntFlowsIn{HuntID: "H.RUNNING", StartRow: 5})
	require.NoError(t, err)
	checkPage(t, resultsPage("get_hunt_flows", out))

	// get_hunt_results: pages within its rows, and past the end.
	hr := newHuntFake()
	hr.results = table(0, 37, 10, "Hostname")
	for _, start := range []uint64{0, 30, 50} {
		out, err := newHuntServer(hr).getHuntResults(ctx, HuntResultsIn{HuntID: "H.RUNNING",
			Artifact: "Generic.Client.Info/BasicInformation", StartRow: start, Rows: 20})
		require.NoError(t, err)
		checkPage(t, resultsPage("get_hunt_results", out))
	}
	// And past the 100 rows the API returned.
	hr.results = table(0, 250, 10, "Hostname")
	for _, start := range []uint64{0, 90, 240, 300} {
		out, err := newHuntServer(hr).getHuntResults(ctx, HuntResultsIn{HuntID: "H.RUNNING",
			Artifact: "Generic.Client.Info/BasicInformation", StartRow: start, Rows: 20})
		require.NoError(t, err)
		checkPage(t, resultsPage("get_hunt_results", out))
	}
}

// fakeTable sets what GetTable returns for this server's fake.
func (self *Server) fakeTable(resp *api_proto.GetTableResponse) {
	self.backend("").(fakeBackend).api.(*fakeAPI).table = resp
}

// Every tool a reply or an error names must be one this connection
// has, and nothing may send the model to run_vql to collect or to run
// a server artifact.
func TestRepliesOnlyNameToolsThisConnectionHas(t *testing.T) {
	all := allToolNames(t)
	mention := regexp.MustCompile(`\b(` + strings.Join(all, "|") + `)\b`)

	for _, tiers := range []map[string]bool{
		{TierRead: true},
		{TierRead: true, TierCollect: true},
		{TierRead: true, TierHunt: true},
		{TierRead: true, TierQuery: true},
		{TierRead: true, TierServer: true},
		{TierRead: true, TierCollect: true, TierHunt: true, TierServer: true},
		{TierRead: true, TierCollect: true, TierQuery: true},
	} {
		api := newHuntFake()
		api.results = table(0, 250, 10, "Hostname")
		session := connectWithTiers(t, api, tiers)
		have := map[string]bool{}
		res, err := session.ListTools(context.Background(), nil)
		require.NoError(t, err)
		for _, tool := range res.Tools {
			have[tool.Name] = true
		}

		calls := []struct {
			tool string
			args map[string]any
		}{
			{"collect_artifact", map[string]any{"client_id": mac, "artifact": "Server.Information.Users"}},
			{"collect_artifact", map[string]any{"client_id": "server", "artifact": "Generic.Client.Info"}},
			{"collect_artifact", map[string]any{"client_id": mac, "artifact": "Windows.System.Pslist"}},
			{"create_hunt", map[string]any{"artifacts": []string{"Server.Information.Users"}, "description": "x"}},
			{"create_hunt", map[string]any{"artifacts": []string{"Generic.Client.Info"}, "description": "x"}},
			{"collect_server_artifact", map[string]any{"artifact": "Generic.Client.Info"}},
			{"get_hunt_results", map[string]any{"hunt_id": "H.RUNNING",
				"artifact": "Generic.Client.Info/BasicInformation", "start_row": 90}},
			{"get_hunt_flows", map[string]any{"hunt_id": "H.RUNNING", "start_row": 5}},
			{"get_results", map[string]any{"client_id": mac, "flow_id": "F.QUEUED", "artifact": "X"}},
			{"get_policy", nil},
		}
		for _, c := range calls {
			if !have[c.tool] {
				continue
			}
			text := replyText(t, session, c.tool, c.args)
			for _, named := range mention.FindAllString(text, -1) {
				assert.True(t, have[named], "with tiers %v, %s names %s, which this connection lacks: %s",
					tiers, c.tool, named, text)
			}
			assert.NotRegexp(t, `run_vql[^.]*Artifact\.`, text,
				"%s sends the model to run_vql for an artifact: %s", c.tool, text)
		}
	}
}

// allToolNames lists every tool, with every tier on.
func allToolNames(t *testing.T) []string {
	session := connectWithTiers(t, newHuntFake(), map[string]bool{TierRead: true,
		TierCollect: true, TierHunt: true, TierQuery: true, TierServer: true})
	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	names := []string{}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	require.Len(t, names, 20)
	return names
}

// connectWithTiers serves the tools for these tiers over an in-memory
// transport, with no way to ask the user (so confirmations refuse).
func connectWithTiers(t *testing.T, api *fakeHunts, tiers map[string]bool) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	server := newServer(fakeBackendFor(api), fakePing(api), Options{Tiers: tiers})
	server_transport, client_transport := sdk.NewInMemoryTransports()
	_, err := server.Connect(ctx, server_transport, nil)
	require.NoError(t, err)
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, client_transport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// replyText is everything a tool call gives the model: its error text,
// or its structured reply.
func replyText(t *testing.T, session *sdk.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	require.NoError(t, err)
	parts := []string{}
	for _, c := range res.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	if res.StructuredContent != nil {
		data, _ := json.Marshal(res.StructuredContent)
		parts = append(parts, string(data))
	}
	return strings.Join(parts, " ")
}
