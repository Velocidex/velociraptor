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
package lsp

import (
	"context"

	"github.com/Velocidex/ordereddict"
	"go.lsp.dev/protocol"
	"www.velocidex.com/golang/velociraptor/acls"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type VQLCheckFunctionArgs struct {
	Query string `vfilter:"required,field=query,doc=The VQL to check"`
}

// VQLCheckFunction checks VQL without running it, with the same
// verifier the notebook editor uses: syntax errors, unknown plugins,
// functions and artifacts, and bad or missing arguments. It gives one
// row per problem, and an empty list for a query that is fine.
type VQLCheckFunction struct{}

func (self VQLCheckFunction) Call(ctx context.Context,
	scope vfilter.Scope, args *ordereddict.Dict) vfilter.Any {

	err := vql_subsystem.CheckAccess(scope, acls.READ_RESULTS)
	if err != nil {
		scope.Log("vql_check: %v", err)
		return vfilter.Null{}
	}

	arg := &VQLCheckFunctionArgs{}
	err = arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("vql_check: %v", err)
		return vfilter.Null{}
	}

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		scope.Log("vql_check: Command can only run on the server")
		return vfilter.Null{}
	}

	document, err := NewDocument(ctx, config_obj, validateURI, arg.Query)
	if err != nil {
		scope.Log("vql_check: %v", err)
		return vfilter.Null{}
	}

	result := []*ordereddict.Dict{}
	for _, d := range document.Diagnostics() {
		result = append(result, ordereddict.NewDict().
			Set("Line", d.Range.Start.Line+1).
			Set("Column", d.Range.Start.Character+1).
			Set("Severity", severityName(d.Severity)).
			Set("Message", diagnosticText(d.Message)))
	}
	return result
}

// diagnosticText gives the message of a diagnostic as plain text: LSP allows
// a string or markup.
func diagnosticText(message protocol.InlayHintTooltip) string {
	switch m := message.(type) {
	case protocol.String:
		return string(m)
	case *protocol.MarkupContent:
		if m != nil {
			return m.Value
		}
	}
	return ""
}

// severityName names an LSP severity. The verifier sets only errors
// and warnings; unset counts as an error.
func severityName(s protocol.DiagnosticSeverity) string {
	switch s {
	case protocol.DiagnosticSeverityWarning:
		return "warning"
	case protocol.DiagnosticSeverityInformation:
		return "info"
	case protocol.DiagnosticSeverityHint:
		return "hint"
	}
	return "error"
}

func (self VQLCheckFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "vql_check",
		Doc:      "Check VQL without running it: syntax, unknown plugins, functions and artifacts, and their arguments.",
		ArgType:  type_map.AddType(scope, &VQLCheckFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.READ_RESULTS).Build(),
	}
}

func init() {
	vql_subsystem.RegisterFunction(&VQLCheckFunction{})
}
