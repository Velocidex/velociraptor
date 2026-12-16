package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	lsp_client "www.velocidex.com/golang/velociraptor/services/lsp/client"
)

// fakeVQL adds the LSP and Query API calls to fakeAPI.
type fakeVQL struct {
	*fakeAPI

	// What ValidateOp returns, as JSON. Empty means valid.
	diagnostics string

	// What Query streams back.
	responses []*actions_proto.VQLResponse

	lsp_requests []*api_proto.LSPRequest
	queries      []*actions_proto.VQLCollectorArgs
}

func newVQLFake() *fakeVQL {
	return &fakeVQL{fakeAPI: newFake(), diagnostics: "[]"}
}

func (self *fakeVQL) LSP(ctx context.Context, in *api_proto.LSPRequest,
	opts ...grpc.CallOption) (*api_proto.LSPResponse, error) {
	self.lsp_requests = append(self.lsp_requests, in)
	return &api_proto.LSPResponse{Json: self.diagnostics}, nil
}

func (self *fakeVQL) Query(ctx context.Context, in *actions_proto.VQLCollectorArgs,
	opts ...grpc.CallOption) (api_proto.API_QueryClient, error) {
	self.queries = append(self.queries, in)
	return &fakeQueryStream{ctx: ctx, responses: self.responses}, nil
}

type fakeQueryStream struct {
	grpc.ClientStream

	ctx       context.Context
	responses []*actions_proto.VQLResponse
}

func (self *fakeQueryStream) Recv() (*actions_proto.VQLResponse, error) {
	if err := self.ctx.Err(); err != nil {
		return nil, err
	}
	if len(self.responses) == 0 {
		return nil, io.EOF
	}
	resp := self.responses[0]
	self.responses = self.responses[1:]
	return resp, nil
}

// rowsPart is one response part holding n rows of a single column.
func rowsPart(start, n int) *actions_proto.VQLResponse {
	rows := []map[string]any{}
	for i := start; i < start+n; i++ {
		rows = append(rows, map[string]any{"N": i})
	}
	data, _ := json.Marshal(rows)
	return &actions_proto.VQLResponse{Response: string(data), Columns: []string{"N"}}
}

func logPart(line string) *actions_proto.VQLResponse {
	return &actions_proto.VQLResponse{Log: line}
}

const syntaxError = `[{"range":{"start":{"line":0,"character":8},"end":{"line":0,"character":8}},` +
	`"severity":1,"source":"vql","message":"unexpected token"}]`

func connectVQL(t *testing.T, api *fakeVQL, opts Options) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	opts.Tiers = map[string]bool{TierRead: true, TierQuery: true}
	server := newServer(func() api_proto.APIClient { return api }, opts)
	server_transport, client_transport := sdk.NewInMemoryTransports()
	_, err := server.Connect(ctx, server_transport, nil)
	require.NoError(t, err)

	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, client_transport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func newVQLServer(api *fakeVQL, opts Options) *Server {
	return &Server{
		get_api: func() api_proto.APIClient { return api },
		opts:    opts.withDefaults(),
	}
}

// ------------------------------------------------------------ Validate

func TestValidateVQLUsesValidateOp(t *testing.T) {
	api := newVQLFake()
	s := newVQLServer(api, Options{})

	out, err := s.validateVQL(context.Background(),
		ValidateVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	assert.True(t, out.Valid)
	assert.Empty(t, out.Diagnostics)
	assert.NotNil(t, out.Diagnostics, "an empty list, not null")

	require.Len(t, api.lsp_requests, 1)
	assert.Equal(t, lsp_client.ValidateOp, api.lsp_requests[0].Operation)
	assert.JSONEq(t, `{"text":"SELECT * FROM info()"}`, api.lsp_requests[0].Json)
}

func TestValidateVQLReportsErrorsOneBased(t *testing.T) {
	api := newVQLFake()
	api.diagnostics = syntaxError
	s := newVQLServer(api, Options{})

	out, err := s.validateVQL(context.Background(), ValidateVQLIn{Query: "SELECT *"})
	require.NoError(t, err)
	assert.False(t, out.Valid)
	require.Len(t, out.Diagnostics, 1)
	assert.Equal(t, VQLDiagnostic{Line: 1, Column: 9, Severity: "error",
		Message: "unexpected token"}, out.Diagnostics[0])
}

func TestValidateVQLWarningsAreStillValid(t *testing.T) {
	api := newVQLFake()
	api.diagnostics = `[{"range":{"start":{"line":2,"character":0}},"severity":2,"message":"unused"}]`
	s := newVQLServer(api, Options{})

	out, err := s.validateVQL(context.Background(), ValidateVQLIn{Query: "LET X = 1"})
	require.NoError(t, err)
	assert.True(t, out.Valid)
	require.Len(t, out.Diagnostics, 1)
	assert.Equal(t, "warning", out.Diagnostics[0].Severity)
	assert.Equal(t, 3, out.Diagnostics[0].Line)
}

func TestValidateVQLNeedsAQuery(t *testing.T) {
	api := newVQLFake()
	s := newVQLServer(api, Options{})
	_, err := s.validateVQL(context.Background(), ValidateVQLIn{Query: "  "})
	assert.Error(t, err)
	assert.Empty(t, api.lsp_requests)
}

// ----------------------------------------------------------------- Run

func TestRunVQLRefusesInvalidQueries(t *testing.T) {
	api := newVQLFake()
	api.diagnostics = syntaxError
	session := connectVQL(t, api, Options{})

	res := callTool(t, session, "run_vql", map[string]any{"query": "SELECT *"})
	assert.True(t, res.IsError)
	assert.Contains(t, toolText(t, res), "was not run")
	assert.Contains(t, toolText(t, res), "line 1, column 9")
	assert.Empty(t, api.queries, "ran a query that failed validation")
}

func TestRunVQLReturnsRowsAndLogs(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("Starting query execution."),
		rowsPart(0, 2),
		logPart("Time 1: mcp: Sending response part 0 20 B (2 rows)."),
		logPart("glob: permission denied"),
		rowsPart(2, 1),
	}
	s := newVQLServer(api, Options{CallTimeout: 30 * time.Second, CollectCPULimit: 25})

	out, err := s.runVQL(context.Background(), RunVQLIn{
		Query: "SELECT * FROM range(end=3)",
		Env:   map[string]string{"B": "2", "A": "1"},
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"N"}, out.Results.Columns)
	assert.Len(t, out.Results.Rows, 3)
	assert.Equal(t, int64(3), out.Results.TotalRows)
	assert.False(t, out.Results.Truncated)
	assert.Zero(t, out.Results.NextStartRow, "nothing to page through")
	assert.Equal(t, []string{"glob: permission denied"}, out.Logs, "noise is dropped")

	require.Len(t, api.queries, 1)
	q := api.queries[0]
	require.Len(t, q.Query, 1)
	assert.Equal(t, "SELECT * FROM range(end=3)", q.Query[0].VQL)
	// Shorter than the 30 s call, so the server stops the query first.
	assert.Equal(t, uint64(25), q.Timeout)
	assert.Contains(t, out.Limits, "25 s")
	assert.Equal(t, float32(25), q.CpuLimit)
	assert.Equal(t, s.opts.MaxPageRows+1, q.MaxRow)
	assert.Equal(t, uint64(1), q.MaxWait)
	require.Len(t, q.Env, 2)
	assert.Equal(t, "A", q.Env[0].Key, "env is sorted")
	assert.Equal(t, "B", q.Env[1].Key)
}

func TestRunVQLStopsAtTheRowCap(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{rowsPart(0, 2), rowsPart(2, 3), rowsPart(5, 5)}
	s := newVQLServer(api, Options{MaxPageRows: 3})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM range(end=10)"})
	require.NoError(t, err)
	assert.Len(t, out.Results.Rows, 3)
	assert.True(t, out.Results.Truncated)
	assert.Contains(t, out.Results.Note, "Stopped after the first 3 rows")
	assert.Zero(t, out.Results.NextStartRow)
}

func TestQueryTimeoutLeavesHeadroom(t *testing.T) {
	for call, want := range map[time.Duration]uint64{
		60 * time.Second: 55,
		10 * time.Second: 8,
		5 * time.Second:  4,
		2 * time.Second:  1,
		time.Second:      1,
	} {
		assert.Equal(t, want, queryTimeout(call), call.String())
	}
}

// A query the server stops at its timeout is too slow, not a server
// that is busy or unreachable: the rows so far come back with a note.
func TestRunVQLReportsTheTimeLimit(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		rowsPart(0, 2),
		logPart("collect: <red>Timeout Error:</> Collection timed out after 4.000713s"),
	}
	s := newVQLServer(api, Options{CallTimeout: 5 * time.Second})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM slow()"})
	require.NoError(t, err)
	assert.Len(t, out.Results.Rows, 2)
	assert.True(t, out.Results.Truncated)
	assert.Contains(t, out.Results.Note, "ran longer than its 4 s time limit and was stopped")
	assert.Contains(t, out.Results.Note, "--call_timeout")
	assert.NotContains(t, out.Results.Note, "busy or unreachable")

	// With no rows at all, the time limit is still the explanation.
	api.responses = []*actions_proto.VQLResponse{
		logPart("collect: <red>Timeout Error:</> Collection timed out after 4.000713s"),
	}
	out, err = s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM slow()"})
	require.NoError(t, err)
	assert.Contains(t, out.Results.Note, "time limit")
	assert.NotContains(t, out.Results.Note, "returned no rows")
}

func TestRunVQLExplainsNoRows(t *testing.T) {
	api := newVQLFake()
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info() WHERE FALSE"})
	require.NoError(t, err)
	assert.Empty(t, out.Results.Rows)
	assert.Contains(t, out.Results.Note, "Check the logs")
}

func TestRunVQLKeepsLogsShort(t *testing.T) {
	api := newVQLFake()
	for i := 0; i < maxLogLines+5; i++ {
		api.responses = append(api.responses, logPart(fmt.Sprintf("line %d", i)))
	}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	require.Len(t, out.Logs, maxLogLines+1)
	assert.Equal(t, "(5 more log lines not shown)", out.Logs[maxLogLines])
}

// ---------------------------------------------------------------- Tiers

func TestRunVQLNeedsTheQueryTier(t *testing.T) {
	names := func(session *sdk.ClientSession) []string {
		res, err := session.ListTools(context.Background(), nil)
		require.NoError(t, err)
		out := []string{}
		for _, tool := range res.Tools {
			out = append(out, tool.Name)
		}
		return out
	}

	read := names(connect(t, newFake(), Options{}))
	assert.Contains(t, read, "validate_vql")
	assert.NotContains(t, read, "run_vql")

	query := names(connectVQL(t, newVQLFake(), Options{}))
	assert.Contains(t, query, "validate_vql")
	assert.Contains(t, query, "run_vql")
}

// A refused function returns a row with null, so a refusal has to be
// reported even when rows came back.
func TestRunVQLReportsPermissionDenied(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("hunt: PermissionDenied: Permission denied: [START_HUNT]"),
		{Response: `[{"hunt(artifacts='Generic.Client.Info')":null}]`,
			Columns: []string{"hunt(artifacts='Generic.Client.Info')"}},
		logPart("User mcp-query is not allowed to launch flows COLLECT_CLIENT"),
		logPart("some other line"),
	}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{
		Query: "SELECT hunt(artifacts='Generic.Client.Info') FROM scope()"})
	require.NoError(t, err)
	assert.Len(t, out.Results.Rows, 1)
	assert.Equal(t, []string{
		"hunt: PermissionDenied: Permission denied: [START_HUNT]",
		"User mcp-query is not allowed to launch flows COLLECT_CLIENT",
	}, out.Denied)
	assert.Contains(t, out.Results.Note, "refused for lack of permission")
	assert.Equal(t, []string{"some other line"}, out.Logs, "denied lines are not repeated in the logs")
}

func TestRunVQLNoDeniedWhenAllowed(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{rowsPart(0, 1), logPart("all fine")}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM range(end=1)"})
	require.NoError(t, err)
	assert.Empty(t, out.Denied)
	assert.Empty(t, out.Results.Note)
}

// A query mistake, like an unknown column, returns a row with null and
// logs an error; that has to be reported too.
func TestRunVQLReportsErrors(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("ERROR:Symbol client_id not found. Current Scope is [NULL]"),
		{Response: `[{"client_id":null,"Hostname":"Mac.home.local"}]`,
			Columns: []string{"client_id", "Hostname"}},
		logPart("Will throttle query to 50 percent of 10 available CPU resources"),
	}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{
		Query: "SELECT client_id, Hostname FROM source(hunt_id='H.1', artifact='X')"})
	require.NoError(t, err)
	assert.Len(t, out.Results.Rows, 1)
	assert.Empty(t, out.Denied)
	assert.Equal(t, []string{"ERROR:Symbol client_id not found. Current Scope is [NULL]"}, out.Errors)
	assert.Contains(t, out.Results.Note, "logged errors")
	assert.Equal(t, []string{"Will throttle query to 50 percent of 10 available CPU resources"}, out.Logs,
		"error lines are not repeated in the logs")
}

// A refusal is reported as denied, not as an error, even when the
// server logs it at error level.
func TestRunVQLDeniedIsNotAnError(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("ERROR:execve: PermissionDenied: Permission denied: [EXECVE]"),
	}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM execve(argv=['id'])"})
	require.NoError(t, err)
	assert.Len(t, out.Denied, 1)
	assert.Empty(t, out.Errors)
	assert.Contains(t, out.Results.Note, "refused for lack of permission")
}

func TestRunVQLKeepsBigIntegersExact(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		{
			Response: `[{"MFTId":18446744073709551557}]`,
			Columns:  []string{"MFTId"},
		},
	}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT 18446744073709551557 AS MFTId FROM scope()"})
	require.NoError(t, err)
	require.Len(t, out.Results.Rows, 1)
	data, err := json.Marshal(out.Results.Rows[0])
	require.NoError(t, err)
	assert.Equal(t, `{"MFTId":18446744073709551557}`, string(data))
}

// --------------------------------------- Counts and notes (audit fixes)

// bigRowsPart is n rows, each about size bytes.
func bigRowsPart(start, n, size int) *actions_proto.VQLResponse {
	rows := []map[string]any{}
	for i := start; i < start+n; i++ {
		rows = append(rows, map[string]any{"N": i, "Big": strings.Repeat("x", size)})
	}
	data, _ := json.Marshal(rows)
	return &actions_proto.VQLResponse{Response: string(data), Columns: []string{"N", "Big"}}
}

// total_rows is what the reply holds: rows aren't stored, so there is
// nothing more to page to. The note says how many the query produced.
func TestRunVQLCountsWhatFits(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{bigRowsPart(0, 120, 600)}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM big()"})
	require.NoError(t, err)
	shown := len(out.Results.Rows)
	require.Less(t, shown, 120)
	assert.Equal(t, int64(shown), out.Results.TotalRows)
	assert.Zero(t, out.Results.NextStartRow)
	assert.True(t, out.Results.Truncated)
	assert.Contains(t, out.Results.Note, fmt.Sprintf("The query returned 120 rows; only %d fit", shown))
}

// Over the row cap and over the byte cap: the note gives both counts.
func TestRunVQLStoppedAndCut(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{bigRowsPart(0, 300, 600)}
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT * FROM big()"})
	require.NoError(t, err)
	shown := len(out.Results.Rows)
	assert.Equal(t, int64(shown), out.Results.TotalRows)
	assert.True(t, out.Results.Truncated)
	assert.Contains(t, out.Results.Note, fmt.Sprintf(
		"Stopped after the first %d rows: the query returns more, and only %d of those fit",
		s.opts.MaxPageRows, shown))
}

// A refusal and the row cap together: both are reported, and the
// reply is marked truncated.
func TestRunVQLDeniedAndStopped(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("read_file: PermissionDenied: Permission denied: [FILESYSTEM_READ]"),
		rowsPart(0, 5),
	}
	s := newVQLServer(api, Options{MaxPageRows: 3})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT read_file() FROM range()"})
	require.NoError(t, err)
	assert.Len(t, out.Results.Rows, 3)
	assert.True(t, out.Results.Truncated)
	assert.Contains(t, out.Results.Note, "refused for lack of permission")
	assert.Contains(t, out.Results.Note, "The refused calls did not run.")
	assert.Contains(t, out.Results.Note, "Stopped after the first 3 rows")
}

// Many refusals don't push the other log lines out.
func TestRunVQLDeniedDoesNotCrowdOutLogs(t *testing.T) {
	api := newVQLFake()
	for i := 0; i < maxLogLines+5; i++ {
		api.responses = append(api.responses,
			logPart("read_file: PermissionDenied: Permission denied: [FILESYSTEM_READ]"))
	}
	api.responses = append(api.responses, logPart("a line worth seeing"))
	s := newVQLServer(api, Options{})

	out, err := s.runVQL(context.Background(), RunVQLIn{Query: "SELECT read_file() FROM range()"})
	require.NoError(t, err)
	assert.Len(t, out.Denied, maxLogLines)
	assert.Equal(t, []string{"a line worth seeing"}, out.Logs)
}

// Only the server's refusal messages count as refusals.
func TestIsPermissionDenied(t *testing.T) {
	for _, line := range []string{
		"execve: PermissionDenied: Permission denied: [EXECVE]",
		"Artifact Server.Utils.ListUsers invalid: PermissionDenied: User mcp-query is not allowed to launch flows COLLECT_CLIENT.",
		"User mcp-query is not allowed to launch flows COLLECT_CLIENT",
		"User  is not allowed to launch flows COLLECT_CLIENT.",
		"Error: x, User bob is not allowed to change options for alice",
	} {
		assert.True(t, isPermissionDenied(line), line)
	}
	for _, line := range []string{
		"this setting is not allowed to exceed 10",
		"Will throttle query to 50 percent of 10 available CPU resources",
	} {
		assert.False(t, isPermissionDenied(line), line)
	}
}

// The --log line says what the server refused within a call that
// worked, as the reply does: an attempt to collect or label in VQL
// should show in the log, not only in the reply.
func TestLogShowsDeniedCalls(t *testing.T) {
	api := newVQLFake()
	api.responses = []*actions_proto.VQLResponse{
		logPart("label: PermissionDenied: Permission denied: [LABEL_CLIENT]"),
		{Response: `[{"label":null}]`, Columns: []string{"label"}},
	}
	var log bytes.Buffer
	session := connectVQL(t, api, Options{Logger: slog.New(slog.NewJSONHandler(&log, nil))})

	res := callTool(t, session, "run_vql", map[string]any{
		"query": "SELECT label(client_id='C.1', labels='x', op='set') FROM scope()"})
	require.False(t, res.IsError, toolText(t, res))
	res = callTool(t, session, "validate_vql", map[string]any{"query": "SELECT * FROM info()"})
	require.False(t, res.IsError, toolText(t, res))

	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	require.Len(t, lines, 2)
	var run, validate map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &run))
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &validate))
	assert.Equal(t, "run_vql", run["tool"])
	assert.Equal(t, []any{"label: PermissionDenied: Permission denied: [LABEL_CLIENT]"}, run["denied"])
	assert.NotContains(t, run, "error")
	assert.NotContains(t, validate, "denied", "only when something was refused")
}
