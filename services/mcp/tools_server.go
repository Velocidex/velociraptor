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
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"www.velocidex.com/golang/velociraptor/constants"
)

// Server artifacts are collected like client artifacts, with this
// client ID; their rows are read the same way (GUI: Server
// Artifacts).
const serverClientID = constants.VELOCIRAPTOR_SERVER_CLIENT_ID

type CollectServerIn struct {
	Artifact    string            `json:"artifact" jsonschema:"The server artifact's full name, for example Server.Utils.ListUsers (list_artifacts with type server)."`
	Parameters  map[string]string `json:"parameters,omitempty" jsonschema:"Artifact parameters by name (see get_artifact). Omit to use the defaults."`
	WaitSeconds int               `json:"wait_seconds,omitempty" jsonschema:"Wait up to this many seconds (at most 30) for the collection to finish before returning. 0 returns at once."`
}

func (self *Server) addServerTools(server *sdk.Server) {
	sdk.AddTool(server, &sdk.Tool{
		Name: "collect_server_artifact",
		Description: "Run one server artifact on the Velociraptor server, with optional parameters, as a stored collection " +
			"(as the GUI's Server Artifacts screen does). Returns the flow ID at once (or after wait_seconds); follow it with " +
			"get_collection and read its rows with get_results, both with client_id server. " +
			"It runs with this connection's permissions: the server checks COLLECT_SERVER and the artifact's required permissions. " +
			"Some server artifacts change the server, for example deleting clients or flows: read the artifact with get_artifact first, " +
			"and run one that changes anything only when the user asks for it. Row, upload, time and CPU limits are set by the operator.",
		// Destructive: some server artifacts delete or change server
		// data, so clients that ask before destructive tools ask here.
		Annotations: changes("Collect server artifact", true),
	}, wrap(self, "collect_server_artifact", self.collectServerArtifact))
}

func (self *Server) collectServerArtifact(ctx context.Context, in CollectServerIn) (
	CollectOut, error) {
	name := strings.TrimSpace(in.Artifact)
	if name == "" {
		return CollectOut{}, fmt.Errorf("artifact is required")
	}
	artifact, err := self.fetchArtifact(ctx, name)
	if err != nil {
		return CollectOut{}, err
	}
	switch kind := strings.ToLower(artifact.GetType()); kind {
	case "server":
	case "server_event":
		return CollectOut{}, fmt.Errorf("%s is a server_event artifact: a monitoring query that runs "+
			"continuously on the server once a person adds it to server monitoring in the GUI. "+
			"It can't be collected; pick a server artifact (list_artifacts with type server)", name)
	default:
		if kind == "" {
			kind = "client"
		}
		return CollectOut{}, fmt.Errorf("%s is a %s artifact, not a server artifact: "+
			"collect_server_artifact only runs server artifacts (list_artifacts with type server)",
			name, kind)
	}
	if err := checkParameters(artifact, in.Parameters); err != nil {
		return CollectOut{}, err
	}

	request := self.collectorArgs(name, in.Parameters)
	request.ClientId = serverClientID
	resp, err := self.api().CollectArtifact(ctx, request)
	if err != nil {
		return CollectOut{}, err
	}

	// Server collections start at once: there is no client to wait
	// for.
	out := CollectOut{Limits: self.limits()}
	out.Collection = self.follow(ctx, serverClientID, resp.GetFlowId(),
		name, "running", in.WaitSeconds)
	switch out.Collection.State {
	case "running":
		out.Note = "Still running. Check again with get_collection, client_id server."
	case "finished":
		out.Note = "Read the rows with get_results: client_id server, this flow_id, and an entry of artifacts_with_results."
	}
	return out, nil
}

// serverArtifactHint says how to run a server artifact with the tools
// this connection has. name is the server artifact, or "" when the
// artifact is not known to be one.
func (self *Server) serverArtifactHint(name string) string {
	if name == "" {
		name = "<name>"
	}
	switch {
	case self.opts.Tiers[TierServer]:
		return "Run a server artifact on the server with collect_server_artifact."
	case self.opts.Tiers[TierQuery]:
		return fmt.Sprintf("Run a server artifact on the server with run_vql: SELECT * FROM Artifact.%s()", name)
	}
	return "Running server artifacts needs the server tier (--enable server), which this connection does not have."
}
