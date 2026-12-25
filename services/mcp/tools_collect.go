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
	"sort"
	"strings"
	"time"

	"github.com/Velocidex/ordereddict"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
)

type CollectIn struct {
	ClientID    string            `json:"client_id" jsonschema:"The client to collect from."`
	Artifact    string            `json:"artifact" jsonschema:"The artifact's full name, for example Generic.Client.Info."`
	Parameters  map[string]string `json:"parameters,omitempty" jsonschema:"Artifact parameters by name (see get_artifact). Omit to use the defaults."`
	WaitSeconds int               `json:"wait_seconds,omitempty" jsonschema:"Wait up to this many seconds (at most 30) for the collection to finish before returning. 0 returns at once."`
	Force       bool              `json:"force,omitempty" jsonschema:"Collect an artifact meant for a different OS than the client. Set it only when the user explicitly asks for that artifact anyway: the user is asked to confirm before it runs."`
}

type CollectOut struct {
	Collection CollectionOut `json:"collection"`
	Limits     string        `json:"limits"`
	Note       string        `json:"note,omitempty"`
}

func (self *Server) addCollectTools(server *sdk.Server) {
	sdk.AddTool(server, &sdk.Tool{
		Name: "collect_artifact",
		Description: "Start collecting one artifact on one client. Returns the flow ID at once (or after wait_seconds); follow it with get_collection, then read rows with get_results. " +
			"Row, upload, time and CPU limits are set by the operator. Only client artifacts can be collected, not event or server artifacts. " +
			"Refuses an artifact meant for a different OS than the client; with force, the user is asked to confirm first.",
		Annotations: changes("Collect artifact", false),
	}, wrap(self, "collect_artifact", self.collectArtifact))

	sdk.AddTool(server, &sdk.Tool{
		Name:        "cancel_collection",
		Description: "Stop a running collection. Rows already collected are kept. Refuses a collection that has already finished.",
		Annotations: changes("Cancel collection", true),
	}, wrap(self, "cancel_collection", self.cancelCollection))
}

// artifactOS maps an artifact name prefix to the client OS it runs
// on, as reported in the client's os_info.system. Generic and other
// prefixes return "" (any OS).
func artifactOS(name string) string {
	switch {
	case strings.HasPrefix(name, "Windows."):
		return "windows"
	case strings.HasPrefix(name, "Linux."):
		return "linux"
	case strings.HasPrefix(name, "MacOS."):
		return "darwin"
	}
	return ""
}

func (self *Server) collectArtifact(ctx context.Context, in CollectIn) (
	CollectOut, error) {
	if in.ClientID == "" || in.Artifact == "" {
		return CollectOut{}, fmt.Errorf("client_id and artifact are required")
	}
	if strings.TrimSpace(in.ClientID) == serverClientID {
		return CollectOut{}, fmt.Errorf("collect_artifact collects from clients. %s",
			self.serverArtifactHint())
	}

	if err := self.checkArtifact(ctx, in.Artifact, in.Parameters); err != nil {
		return CollectOut{}, err
	}

	client, err := self.fetchClient(ctx, in.ClientID)
	if err != nil {
		return CollectOut{}, err
	}

	// Refuse an artifact for another OS: it would return no rows,
	// which reads like "nothing found". Forcing it needs a person's
	// confirmation, unless the operator allowed it without one.
	if want := artifactOS(in.Artifact); want != "" {
		have := strings.ToLower(client.GetOsInfo().GetSystem())
		if have != "" && have != want {
			if !in.Force {
				return CollectOut{}, fmt.Errorf(
					"%s is for %s but client %s runs %s; pick a %s or Generic. artifact. "+
						"Set force only if the user asks for this artifact anyway: they will be asked to confirm",
					in.Artifact, want, in.ClientID, have, osPrefix(have))
			}
			if !self.opts.ForceWithoutConfirmation {
				err := self.confirmForce(ctx, in, want, have)
				if err != nil {
					return CollectOut{}, err
				}
			}
		}
	}

	flow_id, err := self.collect(ctx, in.ClientID,
		self.collectArgs(in.Artifact, in.Parameters))
	if err != nil {
		return CollectOut{}, err
	}

	// A new collection is queued until the client picks it up.
	out := CollectOut{Limits: self.limits()}
	out.Collection = self.follow(ctx, in.ClientID, flow_id,
		in.Artifact, "queued", in.WaitSeconds)
	switch state := out.Collection.State; state {
	case "queued":
		out.Note = self.queuedNote(ctx, in.ClientID)
	case "running", "unresponsive":
		out.Note = "Still " + state + ". Check again with get_collection."
	}
	return out, nil
}

// follow reads a new collection's real state at once, then waits up
// to wait_seconds (at most 30) for it to finish. state is what to
// report if the collection can't be read yet.
func (self *Server) follow(ctx context.Context, client_id, flow_id,
	artifact, state string, wait_seconds int) CollectionOut {
	out := CollectionOut{
		ClientID:             client_id,
		FlowID:               flow_id,
		State:                state,
		Artifacts:            []string{artifact},
		ArtifactsWithResults: []string{},
	}
	wait := clamp(wait_seconds, 0, 30)
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		f, err := self.fetchFlow(ctx, client_id, flow_id)
		if err == nil {
			out = summarizeFlow(f)
			if !isActive(out.State) {
				return out
			}
		}
		if !time.Now().Before(deadline) {
			return out
		}
		select {
		case <-ctx.Done():
			return out
		case <-time.After(time.Second):
		}
	}
}

// checkArtifact makes sure the artifact exists, is one a client can
// collect, and has every named parameter, so a typo fails here rather
// than silently using a default.
func (self *Server) checkArtifact(ctx context.Context, name string,
	parameters map[string]string) error {
	artifact, err := self.fetchArtifact(ctx, name)
	if err != nil {
		return err
	}
	if err := self.checkClientArtifact(artifact); err != nil {
		return err
	}
	return checkParameters(artifact, parameters)
}

// checkParameters makes sure the artifact has every named parameter. It
// rewrites each bool to Y or N: collect_client() and hunt() take
// any word they don't know, yes among them, as off.
func checkParameters(artifact *artifacts_proto.Artifact,
	parameters map[string]string) error {
	types := map[string]string{}
	for _, p := range artifact.GetParameters() {
		types[p.GetName()] = p.GetType()
	}
	for p, value := range parameters {
		kind, known := types[p]
		if !known {
			return fmt.Errorf("artifact %s has no parameter %q (see get_artifact)",
				artifact.GetName(), p)
		}
		if kind != "bool" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "y", "yes", "true", "ok", "on", "1":
			parameters[p] = "Y"
		case "n", "no", "false", "off", "0", "":
			parameters[p] = "N"
		default:
			return fmt.Errorf("artifact %s: parameter %s is a bool: give Y or N, not %q",
				artifact.GetName(), p, value)
		}
	}
	return nil
}

// checkClientArtifact refuses an artifact that is not a client
// artifact. The server schedules any type, but an event artifact
// collected once runs its monitoring query until the collection's
// timeout, and a server artifact works on the server's own data
// (clients, hunts, users), which a client doesn't have.
func (self *Server) checkClientArtifact(artifact *artifacts_proto.Artifact) error {
	name := artifact.GetName()
	kind := strings.ToLower(artifact.GetType())
	switch kind {
	case "", "client":
		return nil
	case "client_event":
		return fmt.Errorf("%s is a client_event artifact: a monitoring query that runs "+
			"continuously on clients once a person adds it to client monitoring in the GUI. "+
			"It can't be collected or hunted; pick a client artifact (list_artifacts)", name)
	case "server", "server_event":
		run := ""
		if kind == "server" {
			run = " " + self.serverArtifactHint()
		}
		return fmt.Errorf("%s is a %s artifact: it works on the Velociraptor server's own data "+
			"(its clients, hunts and users), so collecting it from a client or hunting it returns "+
			"nothing useful; pick a client artifact (list_artifacts).%s",
			name, kind, run)
	}
	return fmt.Errorf("%s is a %s artifact, not a client artifact; it can't be collected or hunted",
		name, kind)
}

// collectArgs is the request for one artifact with its parameters,
// carrying the operator's limits.
func (self *Server) collectArgs(artifact string,
	parameters map[string]string) *ordereddict.Dict {
	return self.collectArgsFor([]string{artifact},
		map[string]map[string]string{artifact: parameters})
}

// collectArgsFor is the request for several artifacts, each with its
// own parameters, carrying the operator's limits: the arguments
// collect_client() and hunt() share.
func (self *Server) collectArgsFor(artifacts []string,
	parameters map[string]map[string]string) *ordereddict.Dict {
	spec := ordereddict.NewDict()
	for _, artifact := range artifacts {
		names := make([]string, 0, len(parameters[artifact]))
		for name := range parameters[artifact] {
			names = append(names, name)
		}
		sort.Strings(names)
		params := ordereddict.NewDict()
		for _, name := range names {
			params.Set(name, parameters[artifact][name])
		}
		spec.Set(artifact, params)
	}

	opts := self.opts
	return args().
		Set("artifacts", artifacts).
		Set("spec", spec).
		Set("max_rows", opts.CollectMaxRows).
		Set("max_bytes", opts.CollectMaxUploadBytes).
		Set("timeout", opts.CollectTimeout).
		Set("cpu_limit", opts.CollectCPULimit)
}

// collect starts a collection with collect_client() and returns its
// flow ID.
func (self *Server) collect(ctx context.Context, client_id string,
	request *ordereddict.Dict) (string, error) {
	result, err := self.vql().Function(ctx, "collect_client",
		request.Set("client_id", client_id))
	if err != nil {
		return "", err
	}
	resp := &flows_proto.ArtifactCollectorResponse{}
	if err := decodeProto(result, resp); err != nil {
		return "", fmt.Errorf("collect_client: %w", err)
	}
	if resp.GetFlowId() == "" {
		return "", fmt.Errorf("collect_client returned no flow ID")
	}
	return resp.GetFlowId(), nil
}

// limits describes the operator's limits for the model.
func (self *Server) limits() string {
	opts := self.opts
	return fmt.Sprintf("max %d rows, %d upload bytes, %d s, %.0f%% CPU",
		opts.CollectMaxRows, opts.CollectMaxUploadBytes,
		opts.CollectTimeout, opts.CollectCPULimit)
}

func osPrefix(system string) string {
	switch system {
	case "windows":
		return "Windows."
	case "linux":
		return "Linux."
	case "darwin":
		return "MacOS."
	}
	return "Generic."
}

func (self *Server) cancelCollection(ctx context.Context, in CollectionIn) (
	CollectionOut, error) {
	// cancel_flow() on a finished collection marks it as an error, which
	// would rewrite a good result, so check the state first. A
	// collection that finishes between this check and the cancel is
	// still marked as an error: the launcher doesn't check the state
	// itself (launcher.CancelFlow), so only the server can close that
	// gap.
	f, err := self.fetchFlow(ctx, in.ClientID, in.FlowID)
	if err != nil {
		return CollectionOut{}, err
	}
	if state := collectionState(f); !isActive(state) {
		return CollectionOut{}, fmt.Errorf(
			"collection %s is already %s; there is nothing to cancel",
			in.FlowID, state)
	}
	_, err = self.vql().Function(ctx, "cancel_flow", args().
		Set("client_id", in.ClientID).
		Set("flow_id", in.FlowID))
	if err != nil {
		return CollectionOut{}, err
	}
	f, err = self.fetchFlow(ctx, in.ClientID, in.FlowID)
	if err != nil {
		return CollectionOut{}, err
	}
	return summarizeFlow(f), nil
}

// The ID of confirmForce's question in a tool call's input requests.
const confirmForceID = "confirm_force"

// confirmForce asks the user to confirm collecting an artifact meant
// for another OS.
func (self *Server) confirmForce(ctx context.Context, in CollectIn,
	want, have string) error {
	return self.confirm(ctx, question{
		id: confirmForceID,
		message: fmt.Sprintf("Collect %s on client %s? It is written for %s, "+
			"but this client runs %s, so it will most likely return nothing.",
			in.Artifact, in.ClientID, want, have),
		title:       "Collect anyway",
		description: "Run this artifact on a client it was not written for.",
		declined: fmt.Sprintf("the user did not confirm collecting %s on a %s client",
			in.Artifact, have),
		cannot_ask: fmt.Sprintf("force needs the user's confirmation, but this AI client "+
			"cannot ask for it; run %s from the Velociraptor GUI instead", in.Artifact),
	})
}

// question is a yes or no question for the user.
type question struct {
	// The question's ID in a tool call's input requests.
	id string

	message, title, description string

	// The errors when the user says no, and when the client cannot
	// ask at all.
	declined, cannot_ask string
}

// confirm asks the user a yes or no question through the AI client.
// The question goes back as an input request (multi round-trip,
// SEP-2322): the client asks the user and calls the tool again with
// the answer. For clients on older protocol versions the SDK asks
// through elicitation and calls the tool again itself. It is an error
// if the client cannot ask, or the user does not say yes.
func (self *Server) confirm(ctx context.Context, q question) error {
	if answer, ok := inputResponsesFrom(ctx)[q.id]; ok {
		res, ok := answer.(*sdk.ElicitResult)
		if !ok || res.Action != "accept" || res.Content["confirm"] != true {
			return errors.New(q.declined)
		}
		return nil
	}

	if !canElicit(sessionFrom(ctx)) {
		return errors.New(q.cannot_ask)
	}

	return &needsInput{requests: sdk.InputRequestMap{
		q.id: &sdk.ElicitParams{
			Mode:    "form",
			Message: q.message,
			RequestedSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"confirm": map[string]any{
						"type":        "boolean",
						"title":       q.title,
						"description": q.description,
					},
				},
				"required": []string{"confirm"},
			},
		},
	}}
}

func canElicit(session *sdk.ServerSession) bool {
	if session == nil {
		return false
	}
	params := session.InitializeParams()
	if params == nil || params.Capabilities == nil || params.Capabilities.Elicitation == nil {
		return false
	}
	e := params.Capabilities.Elicitation
	// confirm() only sends Mode "form". Clients that advertise URL-only
	// elicitation (Form == nil && URL != nil) cannot answer form prompts.
	return e.Form != nil || e.URL == nil
}
