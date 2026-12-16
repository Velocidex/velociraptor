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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	lsp_client "www.velocidex.com/golang/velociraptor/services/lsp/client"
)

// ------------------------------------------------------------ Inputs

type ValidateVQLIn struct {
	Query string `json:"query" jsonschema:"The VQL to check: one or more statements."`
}

type RunVQLIn struct {
	Query   string            `json:"query" jsonschema:"The VQL to run on the server, like a notebook cell. One or more statements; LET statements carry over to the ones after them."`
	Env     map[string]string `json:"env,omitempty" jsonschema:"Variables to set before the query runs, by name. Values are strings: convert them in the query, for example int(int=Count). Omit for none."`
	Columns []string          `json:"columns,omitempty" jsonschema:"Only return these columns. Omit for all columns."`
}

// ----------------------------------------------------------- Outputs

type VQLDiagnostic struct {
	// 1 based, as an editor shows them.
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

type ValidateVQLOut struct {
	Valid       bool            `json:"valid"`
	Diagnostics []VQLDiagnostic `json:"diagnostics"`
}

type RunVQLOut struct {
	Results ResultsOut `json:"results"`
	// Log lines where the server refused part of the query. A refused
	// function still returns rows (with null), so rows alone don't
	// show it.
	Denied []string `json:"denied,omitempty"`
	// Other log lines the server logged as errors, such as an unknown
	// column. The query still returns rows, often with null where the
	// error happened.
	Errors   []string        `json:"errors,omitempty"`
	Logs     []string        `json:"logs,omitempty"`
	Warnings []VQLDiagnostic `json:"warnings,omitempty"`
	Limits   string          `json:"limits"`
}

// deniedCalls puts the refused calls in the --log line too.
func (self RunVQLOut) deniedCalls() []string {
	return self.Denied
}

// ------------------------------------------------------------- Tools

// validate_vql runs nothing, so it is in the read tier: the LSP
// endpoint only needs READ_RESULTS.
func (self *Server) addVQLReadTools(server *sdk.Server) {
	sdk.AddTool(server, &sdk.Tool{
		Name: "validate_vql",
		Description: "Check VQL without running it: syntax, unknown plugins and functions, and unknown or missing arguments. " +
			"Use it on any VQL you write before running it or putting it in an artifact. Returns each problem with its line and column.",
		Annotations: readOnly("Validate VQL"),
	}, wrap(self, "validate_vql", self.validateVQL))
}

func (self *Server) addQueryTools(server *sdk.Server) {
	sdk.AddTool(server, &sdk.Tool{
		Name: "run_vql",
		Description: "Run VQL on the Velociraptor server, like a notebook cell, and return its rows. " +
			"The query is checked first and not run if it has errors. It runs with this connection's permissions, " +
			"so plugins and functions that need more (for example execve, collect_client or hunt) are refused and listed in denied; " +
			"a refused function still returns a row with null, so check denied before trusting the rows. " +
			"Other errors the server logs, such as an unknown column, are listed in errors. " +
			"Results are not stored: if the query returns more rows than fit, narrow it with WHERE, LIMIT or fewer columns. " +
			"A query that runs past the time limit in limits is stopped, and returns the rows it had so far with a note.",
		Annotations: changes("Run VQL", true),
	}, wrap(self, "run_vql", self.runVQL))
}

// ---------------------------------------------------- Implementations

// The diagnostic fields the LSP endpoint returns that we use.
type lspDiagnostic struct {
	Range struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
	} `json:"range"`
	Severity int    `json:"severity"`
	Message  string `json:"message"`
}

func severityName(s int) string {
	switch s {
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	}
	// 1, or unset: the verifier reports errors.
	return "error"
}

// checkVQL validates a query through the LSP endpoint's stateless
// ValidateOp. ok is false if any diagnostic is an error.
func (self *Server) checkVQL(ctx context.Context, query string) (
	diagnostics []VQLDiagnostic, ok bool, err error) {

	request, err := json.Marshal(map[string]string{"text": query})
	if err != nil {
		return nil, false, err
	}

	resp, err := self.api().LSP(ctx, &api_proto.LSPRequest{
		Operation: lsp_client.ValidateOp,
		Json:      string(request),
	})
	if err != nil {
		return nil, false, err
	}

	var found []lspDiagnostic
	if err := json.Unmarshal([]byte(resp.GetJson()), &found); err != nil {
		return nil, false, fmt.Errorf("reading the validation result: %w", err)
	}

	ok = true
	diagnostics = []VQLDiagnostic{}
	for _, d := range found {
		severity := severityName(d.Severity)
		if severity == "error" {
			ok = false
		}
		diagnostics = append(diagnostics, VQLDiagnostic{
			Line:     d.Range.Start.Line + 1,
			Column:   d.Range.Start.Character + 1,
			Severity: severity,
			Message:  d.Message,
		})
	}
	return diagnostics, ok, nil
}

func (self *Server) validateVQL(ctx context.Context, in ValidateVQLIn) (
	ValidateVQLOut, error) {
	if strings.TrimSpace(in.Query) == "" {
		return ValidateVQLOut{}, errors.New("query is required")
	}

	diagnostics, ok, err := self.checkVQL(ctx, in.Query)
	if err != nil {
		return ValidateVQLOut{}, err
	}
	return ValidateVQLOut{Valid: ok, Diagnostics: diagnostics}, nil
}

// Most log lines we keep, and the longest.
const (
	maxLogLines = 20
	maxLogBytes = 300
)

// isPermissionDenied matches the server's messages when a plugin or
// function is refused for lack of permission: "PermissionDenied" and
// "Permission denied" (vql/acls.go), and "User X is not allowed to ..."
// (for example launcher.CheckAccess refusing collect_client()).
func isPermissionDenied(line string) bool {
	return strings.Contains(line, "PermissionDenied") ||
		strings.Contains(line, "Permission denied") ||
		notAllowedRegex.MatchString(line)
}

var notAllowedRegex = regexp.MustCompile(`\bUser\s+(\S+\s+)?is not allowed to\b`)

// isQueryError matches lines the server logs at error level.
func isQueryError(line string) bool {
	return strings.HasPrefix(line, "ERROR:")
}

// isQueryTimeout matches the line the server logs when it stops a
// query at its timeout (api/query.go).
func isQueryTimeout(line string) bool {
	return strings.Contains(line, "Timeout Error") || strings.Contains(line, "timed out after")
}

// queryTimeout is how long run_vql lets the server run a query: a
// little less than the whole tool call, so the server stops the
// query and the rows so far still come back before the call's own
// deadline, which would leave only "no answer from the server".
func queryTimeout(call time.Duration) uint64 {
	headroom := min(5*time.Second, call/5)
	return max(1, uint64((call - headroom).Seconds()))
}

// The server logs every response part; that is noise for the model.
func isQueryNoise(line string) bool {
	return strings.Contains(line, "Starting query execution") ||
		strings.Contains(line, "Sending response part")
}

func (self *Server) runVQL(ctx context.Context, in RunVQLIn) (RunVQLOut, error) {
	if strings.TrimSpace(in.Query) == "" {
		return RunVQLOut{}, errors.New("query is required")
	}
	if err := self.checkQueryUser(ctx); err != nil {
		return RunVQLOut{}, err
	}

	diagnostics, ok, err := self.checkVQL(ctx, in.Query)
	if err != nil {
		return RunVQLOut{}, err
	}
	if !ok {
		problems := []string{}
		for _, d := range diagnostics {
			problems = append(problems, fmt.Sprintf("line %d, column %d: %s: %s",
				d.Line, d.Column, d.Severity, d.Message))
		}
		return RunVQLOut{}, fmt.Errorf("the query has errors and was not run:\n%s",
			strings.Join(problems, "\n"))
	}

	names := make([]string, 0, len(in.Env))
	for name := range in.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	var env []*actions_proto.VQLEnv
	for _, name := range names {
		env = append(env, &actions_proto.VQLEnv{Key: name, Value: in.Env[name]})
	}

	// Stop the query on the server as soon as we have enough rows.
	// That loses no refusal or error behind the rows returned: the
	// server sends each log line as it is logged, but holds rows back
	// in batches (api/query.go, vfilter.GetResponseChannel), so the
	// line for a row arrives before the batch that holds the row.
	// Lines after the cap belong to rows that are not returned.
	query_ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timeout := queryTimeout(self.opts.CallTimeout)

	stream, err := self.api().Query(query_ctx, &actions_proto.VQLCollectorArgs{
		Query: []*actions_proto.VQLRequest{{Name: "mcp", VQL: in.Query}},
		Env:   env,
		// Flush promptly and avoid buffering unbounded rows on the server.
		MaxRow:  self.opts.MaxPageRows + 1,
		MaxWait: 1,
		// Shorter than the tool call's own deadline, so the server
		// stops the query first.
		Timeout:  timeout,
		CpuLimit: self.opts.CollectCPULimit,
	})
	if err != nil {
		return RunVQLOut{}, err
	}

	out := RunVQLOut{
		Results: ResultsOut{Artifact: "VQL", Columns: []string{}, Rows: []map[string]any{}},
		Limits: fmt.Sprintf("max %d rows returned, %d s, %.0f%% CPU",
			self.opts.MaxPageRows, timeout, self.opts.CollectCPULimit),
	}
	out.Warnings = append(out.Warnings, diagnostics...)

	seen_columns := map[string]bool{}
	dropped_logs := 0
	more := false
	timed_out := false

	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if more {
				// We cancelled it ourselves.
				break
			}
			return RunVQLOut{}, err
		}

		if line := strings.TrimSpace(resp.GetLog()); line != "" && !isQueryNoise(line) {
			if isQueryTimeout(line) {
				timed_out = true
			}
			// Refusals and errors are kept apart from the other logs,
			// and not repeated there: repeats cost reply bytes, and
			// could fill the logs' line cap and push out the rest.
			switch {
			case isPermissionDenied(line):
				if len(out.Denied) < maxLogLines {
					out.Denied = append(out.Denied, clip(line, maxLogBytes))
				}
			case isQueryError(line):
				if len(out.Errors) < maxLogLines {
					out.Errors = append(out.Errors, clip(line, maxLogBytes))
				}
			case len(out.Logs) < maxLogLines:
				out.Logs = append(out.Logs, clip(line, maxLogBytes))
			default:
				dropped_logs++
			}
		}

		if resp.GetResponse() == "" || more {
			continue
		}

		// UseNumber keeps 64-bit integers exact; float64 rounds values above 2^53.
		var rows []map[string]any
		dec := json.NewDecoder(strings.NewReader(resp.GetResponse()))
		dec.UseNumber()
		if err := dec.Decode(&rows); err != nil {
			return RunVQLOut{}, fmt.Errorf("reading the query's rows: %w", err)
		}
		for _, c := range resp.GetColumns() {
			if !seen_columns[c] {
				seen_columns[c] = true
				out.Results.Columns = append(out.Results.Columns, c)
			}
		}
		for _, row := range rows {
			if uint64(len(out.Results.Rows)) >= self.opts.MaxPageRows {
				more = true
				cancel()
				break
			}
			out.Results.Rows = append(out.Results.Rows, row)
		}
	}

	if dropped_logs > 0 {
		out.Logs = append(out.Logs, fmt.Sprintf("(%d more log lines not shown)", dropped_logs))
	}

	// There is nothing to page through: the rows are not stored. So
	// total_rows is what the reply holds, counted after shapePage has
	// cut it to fit, and the note says how many the query produced.
	produced := len(out.Results.Rows)
	if err := self.shapePage(&out.Results, in.Columns); err != nil {
		return RunVQLOut{}, err
	}
	shown := len(out.Results.Rows)
	out.Results.TotalRows = int64(shown)
	out.Results.NextStartRow = 0
	if more {
		out.Results.Truncated = true
	}

	notes := []string{}
	if len(out.Denied) > 0 {
		notes = append(notes, "One or more calls were refused for lack of permission (see denied). "+
			"A refused function returns null and a refused plugin returns no rows, "+
			"so the rows don't show what was refused. The refused calls did not run.")
	}
	if len(out.Errors) > 0 {
		notes = append(notes, "The query logged errors (see errors). It still returned what it could, "+
			"so null values in the rows may be where something failed, such as a column that doesn't exist.")
	}
	narrow := "Narrow the query with WHERE or LIMIT, or ask for fewer columns."
	switch {
	case more && shown < produced:
		notes = append(notes, fmt.Sprintf("Stopped after the first %d rows: the query returns more, "+
			"and only %d of those fit in the reply. %s", produced, shown, narrow))
	case more:
		notes = append(notes, fmt.Sprintf("Stopped after the first %d rows: the query returns more. %s",
			produced, narrow))
	case shown < produced:
		notes = append(notes, fmt.Sprintf("The query returned %d rows; only %d fit in the reply. %s",
			produced, shown, narrow))
	case out.Results.Truncated:
		notes = append(notes, "Cells over 2 KB were shortened to fit in the reply.")
	case shown == 0 && !timed_out && len(out.Denied) == 0 && len(out.Errors) == 0:
		notes = append(notes, "The query returned no rows. Check the logs: a plugin that is not allowed, "+
			"or that failed, reports it there rather than as an error.")
	}
	out.Results.Note = strings.Join(notes, " ")
	if timed_out {
		// Not "busy or unreachable": the server answered, the query
		// was just too slow.
		out.Results.Truncated = true
		out.Results.Note = strings.TrimSpace(fmt.Sprintf(
			"The query ran longer than its %d s time limit and was stopped, so these %d rows may not be all of them. "+
				"Narrow it with WHERE or LIMIT, or ask the operator for a longer --call_timeout. ",
			timeout, len(out.Results.Rows)) + out.Results.Note)
	}
	return out, nil
}
