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

	"github.com/Velocidex/ordereddict"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"

	acl_managers "www.velocidex.com/golang/velociraptor/vql/acl_managers"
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

	// Function returns what the function returns.
	Function(ctx context.Context, name string, args *ordereddict.Dict) (any, error)
}

// vqlName is what a plugin or function name may be: it goes into the
// query text, so nothing else may.
var vqlName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func pluginQuery(name string) string {
	return fmt.Sprintf("SELECT * FROM %s(`**`=parse_json(data=Args))", name)
}

func functionQuery(name string) string {
	return fmt.Sprintf("SELECT %s(`**`=parse_json(data=Args)) AS Result FROM scope()", name)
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
}

func (self *callLogs) add(line string) {
	line = strings.TrimSpace(line)
	if line == "" || isQueryNoise(line) {
		return
	}
	self.mu.Lock()
	defer self.mu.Unlock()
	if len(self.lines) < maxLogLines {
		self.lines = append(self.lines, clip(line, maxLogBytes))
	}
}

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
			return errors.New(line)
		}
	}
	return nil
}

// Printf makes callLogs a VQL logger for localVQL.
func (self *callLogs) Printf(scope types.Scope, format string, v ...interface{}) {
	self.add(fmt.Sprintf(format, v...))
}

// ------------------------------------------------------ In process

// localVQL runs calls in this process as principal, in the org whose
// config is config_obj. The ACL manager checks every plugin and
// function as that user, as for a notebook or a server artifact.
type localVQL struct {
	config_obj *config_proto.Config
	principal  string
}

func NewLocalVQL(config_obj *config_proto.Config, principal string) VQLCaller {
	return localVQL{config_obj: config_obj, principal: principal}
}

func (self localVQL) run(ctx context.Context, name, query string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, *callLogs, error) {
	encoded, err := encodeArgs(name, args)
	if err != nil {
		return nil, nil, err
	}
	manager, err := services.GetRepositoryManager(self.config_obj)
	if err != nil {
		return nil, nil, err
	}
	logs := &callLogs{name: name}
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.config_obj,
		ACLManager: acl_managers.NewServerACLManager(self.config_obj, self.principal),
		Logger:     logs,
		Env:        ordereddict.NewDict().Set("Args", encoded),
	})
	defer scope.Close()

	vqls, err := vfilter.MultiParse(query)
	if err != nil {
		return nil, nil, err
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
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			decoded, err := utils.ParseJsonToDicts(data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			rows = append(rows, decoded...)
			if max_rows > 0 && len(rows) >= max_rows {
				return rows[:max_rows], logs, nil
			}
		}
	}
	return rows, logs, nil
}

func (self localVQL) Plugin(ctx context.Context, name string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	rows, logs, err := self.run(ctx, name, pluginQuery(name), args, max_rows)
	if err != nil {
		return nil, err
	}
	return rows, logs.err(len(rows) == 0)
}

func (self localVQL) Function(ctx context.Context, name string,
	args *ordereddict.Dict) (any, error) {
	rows, logs, err := self.run(ctx, name, functionQuery(name), args, 1)
	if err != nil {
		return nil, err
	}
	return functionResult(rows, logs)
}

func functionResult(rows []*ordereddict.Dict, logs *callLogs) (any, error) {
	var result any
	if len(rows) > 0 {
		result, _ = rows[0].Get("Result")
	}
	if err := logs.err(result == nil); err != nil {
		return nil, err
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

func NewRelayVQL(get_api func() api_proto.APIClient, org_id string,
	timeout uint64) VQLCaller {
	return relayVQL{get_api: get_api, org_id: org_id, timeout: timeout}
}

func (self relayVQL) run(ctx context.Context, name, query string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, *callLogs, error) {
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
		MaxWait: 1,
		Timeout: self.timeout,
	}
	if max_rows > 0 {
		request.MaxRow = uint64(max_rows) + 1
	}
	stream, err := self.get_api().Query(ctx, request)
	if err != nil {
		return nil, nil, err
	}

	logs := &callLogs{name: name}
	rows := []*ordereddict.Dict{}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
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

func (self relayVQL) Plugin(ctx context.Context, name string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	rows, logs, err := self.run(ctx, name, pluginQuery(name), args, max_rows)
	if err != nil {
		return nil, err
	}
	return rows, logs.err(len(rows) == 0)
}

func (self relayVQL) Function(ctx context.Context, name string,
	args *ordereddict.Dict) (any, error) {
	rows, logs, err := self.run(ctx, name, functionQuery(name), args, 1)
	if err != nil {
		return nil, err
	}
	return functionResult(rows, logs)
}
