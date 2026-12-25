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
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"www.velocidex.com/golang/velociraptor/acls"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/executor/throttler"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	acl_managers "www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"
)

// The tools reach the server through VQL: each call names one VQL
// plugin or function and passes its arguments as an ordered dict, so
// the interface to the server is the VQL reference, the same one
// artifacts and pyvelociraptor use. The arguments travel as JSON in
// an env variable, never in the query text, so a tool argument can't
// change the query. Rows come back as JSON-decoded dicts either way.
//
// Two backends carry the same query:
//
//   - localVQL runs it in this process, as the user, in the user's
//     org: the frontend's MCP service.
//   - relayVQL sends it to the API's Query endpoint with the org ID on
//     the request: velociraptor mcp, a separate process.
type VQLCaller interface {
	// Plugin returns every row the plugin gives, up to max_rows (0
	// for no limit).
	Plugin(ctx context.Context, name string, args *ordereddict.Dict,
		max_rows int) ([]*ordereddict.Dict, error)

	// Select is Plugin with WHERE, ORDER BY and columns.
	Select(ctx context.Context, name string, args *ordereddict.Dict,
		clauses Clauses, max_rows int) ([]*ordereddict.Dict, error)

	// Function returns what the function returns.
	Function(ctx context.Context, name string, args *ordereddict.Dict) (any, error)

	// Query runs VQL written by the model (run_vql), with env, and
	// returns its rows up to max_rows and everything it logged. Like
	// the API's Query endpoint, it needs the user to have ANY_QUERY.
	// It fails only if the query couldn't run: what the query logged
	// is for the caller to judge.
	Query(ctx context.Context, query string, env *ordereddict.Dict,
		limits QueryLimits) ([]*ordereddict.Dict, []string, error)
}

// Clauses are the parts of a Select around the plugin. They go into
// the query text, so they are fixed VQL: values from a tool's
// arguments go in Env, as variables the clauses name.
type Clauses struct {
	Columns string // All columns when empty.
	Where   string
	OrderBy string
	Env     *ordereddict.Dict
}

// QueryLimits bound a Query.
type QueryLimits struct {
	MaxRows  int
	Timeout  time.Duration
	CPULimit float32

	// Purpose says what the query is for in the server's log, where
	// the frontend's MCP service logs every query it runs: "run_vql"
	// if empty.
	Purpose string
}

// maxQueryLogLines is how many lines a Query keeps.
const maxQueryLogLines = 1000

// Backend gives the VQL caller for an org: "" is the org the
// connection is in.
type Backend func(org string) VQLCaller

// vqlName is what a plugin or function name may be: it goes into the
// query text, so nothing else may.
var vqlName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// decodedArgs turns the JSON in Args back into the arguments. It reads
// the JSON as YAML, which JSON is: parse_json would turn any string
// that looks like a timestamp into a time, and collect_client() then
// drops a parameter given as one. YAML keeps a quoted string a string,
// and keeps 64-bit integers exact.
const decodedArgs = `parse_yaml(filename=Args, accessor="data")`

func pluginQuery(name string) string {
	return fmt.Sprintf("SELECT * FROM %s(`**`=%s)", name, decodedArgs)
}

func selectQuery(name string, clauses Clauses, max_rows int) string {
	query := pluginQuery(name)
	if clauses.Columns != "" {
		query = "SELECT " + clauses.Columns + strings.TrimPrefix(query, "SELECT *")
	}
	if clauses.Where != "" {
		query += " WHERE " + clauses.Where
	}
	if clauses.OrderBy != "" {
		query += " ORDER BY " + clauses.OrderBy
	}
	if max_rows > 0 {
		query += fmt.Sprintf(" LIMIT %d", max_rows)
	}
	return query
}

func functionQuery(name string) string {
	return fmt.Sprintf("SELECT %s(`**`=%s) AS Result FROM scope()", name, decodedArgs)
}

func encodeArgs(name string, args *ordereddict.Dict) (string, error) {
	if !vqlName.MatchString(name) {
		return "", fmt.Errorf("not a VQL plugin or function name: %q", name)
	}
	if args == nil {
		args = ordereddict.NewDict()
	}
	data, err := args.MarshalJSON()
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(data), nil
}

// ErrVQLDenied is a plugin or function refusing the call for lack of
// permission. The server's own message follows it.
var ErrVQLDenied = errors.New("permission denied")

// callLogs collects what the query logged and decides what is an
// error. VQL plugins and functions don't return errors: they log
// them, prefixed with their name ("collect_client: ...") or ERROR:,
// and return nothing.
type callLogs struct {
	mu    sync.Mutex
	name  string
	lines []string
	// How many lines to keep: maxLogLines when 0. A Query keeps more,
	// for run_vql to sort into refusals, errors and the rest.
	max int
	// Lines past max that were not kept.
	dropped int
}

// keptPastTheCap is a line kept even past the cap: a refusal, an
// error or a timeout says the rows are not the whole answer.
func keptPastTheCap(line string) bool {
	return isPermissionDenied(line) || isQueryError(line) || isQueryTimeout(line)
}

func (self *callLogs) add(line string) {
	line = strings.TrimSpace(line)
	if line == "" || isQueryNoise(line) {
		return
	}
	self.mu.Lock()
	defer self.mu.Unlock()
	max := self.max
	if max == 0 {
		max = maxLogLines
	}
	switch {
	case len(self.lines) < max,
		// Up to as many again for the lines that matter most.
		len(self.lines) < 2*max && keptPastTheCap(line):
		self.lines = append(self.lines, clip(line, maxLogBytes))
	default:
		self.dropped++
	}
}

// timedOut is the error for a plugin call that ran out of time: a
// plugin stops quietly then, in process when ctx ends, and through the
// relay when the server stops the query, logs the timeout and ends the
// stream as if it were done. Its rows so far are not the whole answer.
// A function that gave its row is left alone: it did its work, and
// failing it could make the model run it again.
func (self *callLogs) timedOut(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	self.mu.Lock()
	defer self.mu.Unlock()
	for _, line := range self.lines {
		if isQueryTimeout(line) {
			return fmt.Errorf("the server stopped the call when its time "+
				"ran out, so there is no complete answer (%s): %w",
				line, context.DeadlineExceeded)
		}
	}
	return nil
}

// droppedLines is the line all() ends with when lines were dropped.
var droppedLines = regexp.MustCompile(`^\((\d+) more log lines not shown\)$`)

// err is the call's error: a refusal always, and any error line when
// the call gave nothing back.
func (self *callLogs) err(empty bool) error {
	self.mu.Lock()
	defer self.mu.Unlock()
	for _, line := range self.lines {
		if isPermissionDenied(line) {
			return fmt.Errorf("%w: %s", ErrVQLDenied, line)
		}
	}
	if !empty {
		return nil
	}
	for _, line := range self.lines {
		if isQueryError(line) || strings.HasPrefix(line, self.name+":") {
			return &LoggedError{Line: line}
		}
	}
	return nil
}

// LoggedError is a plugin or function that gave nothing back and
// logged why, such as an unknown name: the call ran, unlike a call
// the server refused or never got.
type LoggedError struct {
	Line string
}

func (self *LoggedError) Error() string {
	return self.Line
}

// The plugin or function logged this error: the call ran.
func isLogged(err error) bool {
	var logged *LoggedError
	return errors.As(err, &logged)
}

// relayError adds what to do to the Query endpoint's refusal of a
// user without ANY_QUERY: the relay sends every tool's VQL there.
func relayError(err error) error {
	if status.Code(err) == codes.PermissionDenied &&
		strings.Contains(status.Convert(err).Message(), "ANY_QUERY") {
		return status.Errorf(codes.PermissionDenied,
			"%s. velociraptor mcp runs every tool as a query through the API, "+
				"so its API user needs ANY_QUERY, which the api role grants",
			status.Convert(err).Message())
	}
	return err
}

func (self *callLogs) all() []string {
	self.mu.Lock()
	defer self.mu.Unlock()
	result := append([]string{}, self.lines...)
	if self.dropped > 0 {
		result = append(result, fmt.Sprintf("(%d more log lines not shown)", self.dropped))
	}
	return result
}

// Printf makes callLogs a VQL logger for localVQL.
func (self *callLogs) Printf(scope types.Scope, format string, v ...interface{}) {
	self.add(fmt.Sprintf(format, v...))
}

// ------------------------------------------------------ In process

// localVQL runs calls in this process as principal, in org_id. The
// ACL manager checks every plugin and function as that user, in that
// org, as for a notebook or a server artifact.
type localVQL struct {
	org_id    string
	principal string
}

func NewLocalVQL(org_id string, principal string) VQLCaller {
	return localVQL{org_id: org_id, principal: principal}
}

// LocalBackend runs calls as principal in this process, in org_id
// unless a call names another org.
func LocalBackend(principal, org_id string) Backend {
	return func(org string) VQLCaller {
		if org == "" {
			org = org_id
		}
		return NewLocalVQL(org, principal)
	}
}

func (self localVQL) run(ctx context.Context, name, query string,
	args, env *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, *callLogs, error) {
	encoded, err := encodeArgs(name, args)
	if err != nil {
		return nil, nil, err
	}
	logs := &callLogs{name: name}
	vars := ordereddict.NewDict().Set("Args", encoded)
	if env != nil {
		vars.MergeFrom(env)
	}
	rows, err := self.eval(ctx, query, vars, logs, max_rows, 0)
	return rows, logs, err
}

// eval runs query as the user in the org, and decodes its rows
// through JSON, as the relay does, so both backends give the same
// values.
func (self localVQL) eval(ctx context.Context, query string,
	env *ordereddict.Dict, logs *callLogs, max_rows int,
	cpu_limit float64) ([]*ordereddict.Dict, error) {
	org_manager, err := services.GetOrgManager()
	if err != nil {
		return nil, err
	}
	config_obj, err := org_manager.GetOrgConfig(self.org_id)
	if err != nil {
		return nil, err
	}
	manager, err := services.GetRepositoryManager(config_obj)
	if err != nil {
		return nil, err
	}
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     config_obj,
		ACLManager: acl_managers.NewServerACLManager(config_obj, self.principal),
		Logger:     logs,
		Env:        env,
	})
	defer scope.Close()

	// The CPU limit, as the API's Query endpoint applies it.
	if cpu_limit > 0 {
		t, closer := throttler.NewThrottler(ctx, scope, config_obj,
			0, cpu_limit, 0)
		scope.SetThrottler(t)
		err = scope.AddDestructor(closer)
		if err != nil {
			closer()
			return nil, err
		}
	}

	vqls, err := vfilter.MultiParse(query)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	rows := []*ordereddict.Dict{}
	for _, vql := range vqls {
		for row := range vql.Eval(ctx, scope) {
			// Through JSON, as the relay does, so both backends give
			// the same values.
			data, err := json.MarshalWithOptions(row, vql_subsystem.EncOptsFromScope(scope))
			if err != nil {
				return nil, err
			}
			decoded, err := utils.ParseJsonToDicts(data)
			if err != nil {
				return nil, err
			}
			rows = append(rows, decoded...)
			if max_rows > 0 && len(rows) >= max_rows {
				return rows[:max_rows], nil
			}
		}
	}
	return rows, nil
}

func (self localVQL) Query(ctx context.Context, query string,
	env *ordereddict.Dict, limits QueryLimits) ([]*ordereddict.Dict, []string, error) {
	// The check the API's Query endpoint makes (api.Query): any VQL
	// needs ANY_QUERY, on top of what each plugin checks.
	org_manager, err := services.GetOrgManager()
	if err != nil {
		return nil, nil, err
	}
	config_obj, err := org_manager.GetOrgConfig(self.org_id)
	if err != nil {
		return nil, nil, err
	}
	ok, err := services.CheckAccess(config_obj, self.principal, acls.API_QUERY)
	if err != nil || !ok {
		return nil, nil, status.Errorf(codes.PermissionDenied,
			"Permission denied: User %v requires permission %v to run queries",
			self.principal, acls.API_QUERY)
	}

	// The API's Query endpoint logs every query it runs, with the
	// user and org: so does this.
	purpose := limits.Purpose
	if purpose == "" {
		purpose = "run_vql"
	}
	logging.GetLogger(config_obj, &logging.APICmponent).WithFields(logrus.Fields{
		"query":   query,
		"org":     self.org_id,
		"user":    self.principal,
		"purpose": purpose,
	}).Info("MCP query")

	if limits.Timeout > 0 {
		var cancel func()
		ctx, cancel = context.WithTimeout(ctx, limits.Timeout)
		defer cancel()
	}
	if env == nil {
		env = ordereddict.NewDict()
	}
	logs := &callLogs{max: maxQueryLogLines}
	rows, err := self.eval(ctx, query, env, logs, limits.MaxRows, float64(limits.CPULimit))
	if err == nil && ctx.Err() == context.DeadlineExceeded {
		logs.add(fmt.Sprintf("Query timed out after %v", limits.Timeout))
	}
	return rows, logs.all(), err
}

func (self localVQL) Plugin(ctx context.Context, name string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	return self.Select(ctx, name, args, Clauses{}, max_rows)
}

func (self localVQL) Select(ctx context.Context, name string, args *ordereddict.Dict,
	clauses Clauses, max_rows int) ([]*ordereddict.Dict, error) {
	rows, logs, err := self.run(ctx, name, selectQuery(name, clauses, max_rows),
		args, clauses.Env, max_rows)
	if err != nil {
		return nil, err
	}
	if err := logs.timedOut(ctx); err != nil {
		return nil, err
	}
	return rows, logs.err(len(rows) == 0)
}

func (self localVQL) Function(ctx context.Context, name string,
	args *ordereddict.Dict) (any, error) {
	rows, logs, err := self.run(ctx, name, functionQuery(name), args, nil, 1)
	if err != nil {
		return nil, err
	}
	return functionResult(ctx, name, rows, logs)
}

func functionResult(ctx context.Context, name string,
	rows []*ordereddict.Dict, logs *callLogs) (any, error) {
	var result any
	if len(rows) > 0 {
		result, _ = rows[0].Get("Result")
	}
	if err := logs.err(result == nil); err != nil {
		return nil, err
	}
	// The query gives one row, even when the function returns nothing:
	// without it, the call was cut short.
	if len(rows) == 0 {
		err := logs.timedOut(ctx)
		if err == nil {
			err = errors.New("the query ended early")
		}
		return nil, fmt.Errorf("%s() gave no answer, so it may or may not have run: %w",
			name, err)
	}
	return result, nil
}

// ---------------------------------------------------------- Relayed

// relayVQL sends calls to the API's Query endpoint, which runs them
// as the API user in org_id (the root org when empty).
type relayVQL struct {
	get_api func() api_proto.APIClient
	org_id  string
	// Seconds the server may run one call.
	timeout uint64
}

// relayBatchRows is how many rows the server puts in one message: a deep
// page reads every row before it.
const relayBatchRows = 100

// relayMaxMessage is the largest message the relay takes. gRPC's
// default is 4 MB, which a batch of wide rows, or one hunt with a large
// artifact, can pass. The replies are cut to size later.
const relayMaxMessage = 256 * 1024 * 1024

func NewRelayVQL(get_api func() api_proto.APIClient, org_id string,
	timeout uint64) VQLCaller {
	return relayVQL{get_api: get_api, org_id: org_id, timeout: timeout}
}

func (self relayVQL) run(ctx context.Context, name, query string,
	args, env *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, *callLogs, error) {
	encoded, err := encodeArgs(name, args)
	if err != nil {
		return nil, nil, err
	}

	// Stop the query on the server once we have enough rows.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	request := &actions_proto.VQLCollectorArgs{
		OrgId:   self.org_id,
		Env:     []*actions_proto.VQLEnv{{Key: "Args", Value: encoded}},
		Query:   []*actions_proto.VQLRequest{{Name: "mcp-" + name, VQL: query}},
		MaxRow:  relayBatchRows,
		MaxWait: 1,
		Timeout: self.timeout,
	}
	if env != nil {
		for _, item := range env.Items() {
			request.Env = append(request.Env, &actions_proto.VQLEnv{
				Key: item.Key, Value: utils.ToString(item.Value)})
		}
	}
	stream, err := self.get_api().Query(ctx, request,
		grpc.MaxCallRecvMsgSize(relayMaxMessage))
	if err != nil {
		return nil, nil, relayError(err)
	}

	logs := &callLogs{name: name}
	rows := []*ordereddict.Dict{}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, relayError(err)
		}
		logs.add(resp.GetLog())

		data := resp.GetResponse()
		if data == "" {
			data = resp.GetJSONLResponse()
		}
		if data == "" {
			continue
		}
		decoded, err := utils.ParseJsonToDicts([]byte(data))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		rows = append(rows, decoded...)
		if max_rows > 0 && len(rows) >= max_rows {
			return rows[:max_rows], logs, nil
		}
	}
	return rows, logs, nil
}

// RelayBackend sends calls to the API's Query endpoint, in org_id
// unless a call names another org.
func RelayBackend(get_api func() api_proto.APIClient, org_id string,
	timeout uint64) Backend {
	return func(org string) VQLCaller {
		if org == "" {
			org = org_id
		}
		return NewRelayVQL(get_api, org, timeout)
	}
}

func (self relayVQL) Query(ctx context.Context, query string,
	env *ordereddict.Dict, limits QueryLimits) ([]*ordereddict.Dict, []string, error) {
	var vql_env []*actions_proto.VQLEnv
	if env != nil {
		for _, k := range env.Keys() {
			v, _ := env.Get(k)
			vql_env = append(vql_env, &actions_proto.VQLEnv{Key: k, Value: utils.ToString(v)})
		}
	}

	// Stop the query on the server as soon as we have enough rows.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	request := &actions_proto.VQLCollectorArgs{
		OrgId:    self.org_id,
		Query:    []*actions_proto.VQLRequest{{Name: "mcp", VQL: query}},
		Env:      vql_env,
		MaxWait:  1,
		Timeout:  uint64(limits.Timeout.Seconds()),
		CpuLimit: limits.CPULimit,
	}
	if limits.MaxRows > 0 {
		request.MaxRow = uint64(limits.MaxRows)
	}
	stream, err := self.get_api().Query(ctx, request,
		grpc.MaxCallRecvMsgSize(relayMaxMessage))
	if err != nil {
		return nil, nil, relayError(err)
	}

	logs := &callLogs{max: maxQueryLogLines}
	rows := []*ordereddict.Dict{}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if limits.MaxRows > 0 && len(rows) >= limits.MaxRows {
				// We cancelled it ourselves.
				break
			}
			return nil, nil, relayError(err)
		}
		logs.add(resp.GetLog())
		data := resp.GetResponse()
		if data == "" {
			data = resp.GetJSONLResponse()
		}
		if data == "" {
			continue
		}
		decoded, err := utils.ParseJsonToDicts([]byte(data))
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, decoded...)
		if limits.MaxRows > 0 && len(rows) >= limits.MaxRows {
			// The server sends each log line as it is logged but rows
			// in batches, so the lines for these rows are already in.
			return rows, logs.all(), nil
		}
	}
	return rows, logs.all(), nil
}

func (self relayVQL) Plugin(ctx context.Context, name string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	return self.Select(ctx, name, args, Clauses{}, max_rows)
}

func (self relayVQL) Select(ctx context.Context, name string, args *ordereddict.Dict,
	clauses Clauses, max_rows int) ([]*ordereddict.Dict, error) {
	rows, logs, err := self.run(ctx, name, selectQuery(name, clauses, max_rows),
		args, clauses.Env, max_rows)
	if err != nil {
		return nil, err
	}
	if err := logs.timedOut(ctx); err != nil {
		return nil, err
	}
	return rows, logs.err(len(rows) == 0)
}

func (self relayVQL) Function(ctx context.Context, name string,
	args *ordereddict.Dict) (any, error) {
	rows, logs, err := self.run(ctx, name, functionQuery(name), args, nil, 1)
	if err != nil {
		return nil, err
	}
	return functionResult(ctx, name, rows, logs)
}
