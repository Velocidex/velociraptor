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
	"math"
	"strings"
	"testing"
	"time"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	artifact_paths "www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets"
	_ "www.velocidex.com/golang/velociraptor/result_sets/simple"
	_ "www.velocidex.com/golang/velociraptor/result_sets/timed"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/hunt_dispatcher"
	_ "www.velocidex.com/golang/velociraptor/services/lsp"
	"www.velocidex.com/golang/velociraptor/utils"
	_ "www.velocidex.com/golang/velociraptor/vql_plugins"
)

// LocalToolsTest runs the tools against a real server through the
// in-process backend: the VQL they send must be what the plugins and
// functions take, and what comes back must read as the tools expect.
type LocalToolsTest struct {
	test_utils.TestSuite
}

func (self *LocalToolsTest) SetupTest() {
	self.ConfigObj = self.LoadConfig()
	self.ConfigObj.Services.HuntDispatcher = true
	self.ConfigObj.Services.HuntManager = true
	self.ConfigObj.Services.IndexServer = true
	self.ConfigObj.Services.Label = true
	self.ConfigObj.Services.ClientInfo = true
	self.ConfigObj.Defaults.IndexedClientMetadata = []string{"department"}
	self.LoadArtifactsIntoConfig([]string{`
name: Test.Client.Pslist
description: Lists processes on the client.
type: CLIENT
parameters:
- name: ProcessRegex
  default: .
sources:
- query: SELECT * FROM scope()
`, `
name: Windows.Test.Only
description: A Windows artifact.
type: CLIENT
sources:
- query: SELECT * FROM scope()
`, `
name: Server.Audit.Logs
type: SERVER_EVENT
`})
	self.TestSuite.SetupTest()

	principal := utils.GetSuperuserName(self.ConfigObj)
	for user, role := range map[string]string{
		"admin": "administrator", "reader": "reader", "api_user": "api"} {
		require.NoError(self.T(), services.GrantRoles(self.ConfigObj, principal,
			user, []string{role}))
	}

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	require.NoError(self.T(), err)
	for id, host := range map[string]string{"C.1": "alpha", "C.2": "beta", "C.3": "gamma"} {
		require.NoError(self.T(), client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: id, Hostname: host, System: "linux",
				FirstSeenAt: 1700000000,
				Ping:        uint64(utils.GetTime().Now().UnixNano() / 1000),
			}}))
	}
	indexer, err := services.GetIndexer(self.ConfigObj)
	require.NoError(self.T(), err)
	require.NoError(self.T(), indexer.RebuildIndex(self.Ctx, self.ConfigObj))
}

func (self *LocalToolsTest) server(user string) *Server {
	return &Server{
		backend: LocalBackend(user, "root"),
		opts: Options{
			StartHuntWithoutConfirmation: true,
		}.withDefaults(),
	}
}

// writeRows gives a collection a result set of n rows.
func (self *LocalToolsTest) writeRows(client_id, flow_id, artifact string, n int) {
	self.writeRowsIn(self.ConfigObj, client_id, flow_id, artifact, n)
}

// writeRowsIn is writeRows in the org of config_obj.
func (self *LocalToolsTest) writeRowsIn(config_obj *config_proto.Config,
	client_id, flow_id, artifact string, n int) {
	path_manager := artifact_paths.NewArtifactPathManagerWithMode(config_obj,
		client_id, flow_id, artifact, artifact_modes.MODE_CLIENT)
	writer, err := result_sets.NewResultSetWriter(file_store.GetFileStore(config_obj),
		path_manager.Path(), nil, utils.SyncCompleter, result_sets.TruncateMode)
	require.NoError(self.T(), err)
	for i := 0; i < n; i++ {
		writer.Write(ordereddict.NewDict().Set("Row", i).Set("Name", "proc"))
	}
	writer.Close()
}

func (self *LocalToolsTest) TestReadTools() {
	t := self.T()
	ctx := self.Ctx
	s := self.server("admin")

	found, err := s.findClients(ctx, FindClientsIn{Limit: 2})
	require.NoError(t, err)
	assert.Len(t, found.Clients, 2)
	assert.Equal(t, uint64(2), found.NextStartRow)
	assert.Nil(t, found.Total)

	found, err = s.findClients(ctx, FindClientsIn{Limit: 2, StartRow: 2})
	require.NoError(t, err)
	assert.Len(t, found.Clients, 1)
	assert.Equal(t, uint64(0), found.NextStartRow)
	require.NotNil(t, found.Total)
	assert.Equal(t, int64(3), *found.Total)

	found, err = s.findClients(ctx, FindClientsIn{Query: "host:beta"})
	require.NoError(t, err)
	require.Len(t, found.Clients, 1)
	assert.Equal(t, "C.2", found.Clients[0].ClientID)

	client, err := s.getClient(ctx, ClientIn{ClientID: "C.1"})
	require.NoError(t, err)
	assert.Equal(t, "alpha", client.Hostname)
	assert.Equal(t, "linux", client.OS)
	assert.Equal(t, "2023-11-14T22:13:20Z", client.FirstSeen)

	_, err = s.getClient(ctx, ClientIn{ClientID: "C.404"})
	assert.ErrorContains(t, err, "no client C.404")

	artifacts, err := s.listArtifacts(ctx, ListArtifactsIn{Search: "Test.Client"})
	require.NoError(t, err)
	require.Len(t, artifacts.Artifacts, 1)
	assert.Equal(t, "Test.Client.Pslist", artifacts.Artifacts[0].Name)
	assert.Equal(t, "Lists processes on the client.", artifacts.Artifacts[0].Description)

	// Every word must match, in the name or the description, and an
	// artifact with no sources is left out.
	for search, expected := range map[string]int{
		"pslist lists": 1, "pslist nothing": 0, "Test.Client.Pslist (": 0,
		`x" OR TRUE`: 0} {
		artifacts, err = s.listArtifacts(ctx, ListArtifactsIn{Search: search})
		require.NoError(t, err)
		assert.Len(t, artifacts.Artifacts, expected, search)
	}
	artifacts, err = s.listArtifacts(ctx, ListArtifactsIn{
		Search: "Server.Audit.Logs", Type: "server_event"})
	require.NoError(t, err)
	assert.Empty(t, artifacts.Artifacts)

	artifact, err := s.getArtifact(ctx, ArtifactIn{Name: "Test.Client.Pslist"})
	require.NoError(t, err)
	require.Len(t, artifact.Parameters, 1)
	assert.Equal(t, "ProcessRegex", artifact.Parameters[0].Name)

	_, err = s.getArtifact(ctx, ArtifactIn{Name: "No.Such.Artifact"})
	assert.ErrorContains(t, err, `no artifact named "No.Such.Artifact"`)
}

func (self *LocalToolsTest) TestCollectAndResults() {
	t := self.T()
	ctx := self.Ctx
	s := self.server("admin")

	collected, err := s.collectArtifact(ctx, CollectIn{ClientID: "C.1",
		Artifact: "Test.Client.Pslist", Parameters: map[string]string{"ProcessRegex": "x"}})
	require.NoError(t, err)
	flow_id := collected.Collection.FlowID
	require.NotEmpty(t, flow_id)
	assert.Equal(t, "queued", collected.Collection.State)

	// The request carries the parameters and the operator's limits.
	f, err := s.fetchFlow(ctx, "C.1", flow_id)
	require.NoError(t, err)
	request := f.GetRequest()
	assert.Equal(t, []string{"Test.Client.Pslist"}, request.GetArtifacts())
	assert.Equal(t, "admin", request.GetCreator())
	assert.Equal(t, s.opts.CollectMaxRows, request.GetMaxRows())
	assert.Equal(t, s.opts.CollectMaxUploadBytes, request.GetMaxUploadBytes())
	assert.Equal(t, s.opts.CollectTimeout, request.GetTimeout())
	assert.Equal(t, s.opts.CollectCPULimit, request.GetCpuLimit())
	env := request.GetSpecs()[0].GetParameters().GetEnv()
	require.Len(t, env, 1)
	assert.Equal(t, "ProcessRegex", env[0].Key)
	assert.Equal(t, "x", env[0].Value)

	// A value that looks like a timestamp stays the string it was:
	// parse_json would make it a time, which the collector drops.
	stamped, err := s.collectArtifact(ctx, CollectIn{ClientID: "C.3",
		Artifact:   "Test.Client.Pslist",
		Parameters: map[string]string{"ProcessRegex": "2024-06-01T00:00:00Z"}})
	require.NoError(t, err)
	f, err = s.fetchFlow(ctx, "C.3", stamped.Collection.FlowID)
	require.NoError(t, err)
	env = f.GetRequest().GetSpecs()[0].GetParameters().GetEnv()
	require.Len(t, env, 1)
	assert.Equal(t, "2024-06-01T00:00:00Z", env[0].Value)

	// The OS check stops a Windows artifact on a Linux client.
	_, err = s.collectArtifact(ctx, CollectIn{ClientID: "C.1", Artifact: "Windows.Test.Only"})
	assert.ErrorContains(t, err, "is for windows but client C.1 runs linux")

	listed, err := s.listCollections(ctx, ListCollectionsIn{ClientID: "C.1"})
	require.NoError(t, err)
	require.Len(t, listed.Collections, 1)
	assert.Equal(t, flow_id, listed.Collections[0].FlowID)
	require.NotNil(t, listed.Total)
	assert.Equal(t, int64(1), *listed.Total)

	self.writeRows("C.1", flow_id, "Test.Client.Pslist", 5)
	results, err := s.getResults(ctx, ResultsIn{ClientID: "C.1", FlowID: flow_id,
		Artifact: "Test.Client.Pslist", Rows: 2})
	require.NoError(t, err)
	assert.Len(t, results.Rows, 2)
	assert.Equal(t, []string{"Row", "Name"}, results.Columns)
	assert.Equal(t, uint64(2), results.NextStartRow)
	assert.Nil(t, results.TotalRows)

	results, err = s.getResults(ctx, ResultsIn{ClientID: "C.1", FlowID: flow_id,
		Artifact: "Test.Client.Pslist", Rows: 2, StartRow: 4})
	require.NoError(t, err)
	require.Len(t, results.Rows, 1)
	assert.EqualValues(t, 4, results.Rows[0]["Row"])
	assert.Equal(t, uint64(0), results.NextStartRow)
	require.NotNil(t, results.TotalRows)
	assert.Equal(t, int64(5), *results.TotalRows)

	// Rows stay readable after their artifact is deleted or renamed:
	// they are read by path, not through the artifact's definition.
	self.writeRows("C.1", flow_id, "Deleted.Artifact", 5)
	results, err = s.getResults(ctx, ResultsIn{ClientID: "C.1", FlowID: flow_id,
		Artifact: "Deleted.Artifact", Rows: 2, StartRow: 2})
	require.NoError(t, err)
	require.Len(t, results.Rows, 2)
	assert.EqualValues(t, 2, results.Rows[0]["Row"])

	cancelled, err := s.cancelCollection(ctx, CollectionIn{ClientID: "C.1", FlowID: flow_id})
	require.NoError(t, err)
	assert.Equal(t, "error", cancelled.State)
}

func (self *LocalToolsTest) TestHuntTools() {
	t := self.T()
	ctx := self.Ctx
	s := self.server("admin")

	hunt_dispatcher.SetHuntIdForTests("H.1")
	created, err := s.createHunt(ctx, CreateHuntIn{
		Artifacts:   []string{"Test.Client.Pslist"},
		Description: "find processes",
		Labels:      []string{"nobody_has_this"},
		ClientLimit: 7,
	})
	require.NoError(t, err)
	assert.Equal(t, uint64(0), created.EstimatedClients)
	assert.Equal(t, "H.1", created.Hunt.HuntID)

	h, err := s.fetchHunt(ctx, "H.1")
	require.NoError(t, err)
	assert.Equal(t, uint64(7), h.GetClientLimit())
	assert.Equal(t, []string{huntTag}, h.GetTags())
	assert.Equal(t, []string{"nobody_has_this"}, h.GetCondition().GetLabels().GetLabel())
	assert.Equal(t, "find processes", h.GetHuntDescription())
	assert.Equal(t, s.opts.CollectMaxRows, h.GetStartRequest().GetMaxRows())

	// The label matches no client; with no condition, all three match.
	estimate, err := s.estimate(ctx, h.GetCondition())
	require.NoError(t, err)
	assert.Equal(t, uint64(0), estimate)
	h.Condition = nil
	estimate, err = s.estimate(ctx, h.GetCondition())
	require.NoError(t, err)
	assert.Equal(t, uint64(3), estimate)

	listed, err := s.listHunts(ctx, ListHuntsIn{})
	require.NoError(t, err)
	require.Len(t, listed.Hunts, 1)
	assert.Equal(t, int64(1), listed.Total)

	started, err := s.startHunt(ctx, HuntIn{HuntID: "H.1"})
	require.NoError(t, err)
	assert.Equal(t, "running", started.State)

	stopped, err := s.stopHunt(ctx, HuntIn{HuntID: "H.1"})
	require.NoError(t, err)
	assert.Equal(t, "stopped", stopped.State)

	flows, err := s.getHuntFlows(ctx, HuntFlowsIn{HuntID: "H.1"})
	require.NoError(t, err)
	assert.Contains(t, flows.Note, "No clients have run this hunt yet")

	results, err := s.getHuntResults(ctx, HuntResultsIn{HuntID: "H.1",
		Artifact: "Test.Client.Pslist"})
	require.NoError(t, err)
	assert.Contains(t, results.Note, "No rows yet")

	_, err = s.fetchHunt(ctx, "H.404")
	assert.ErrorContains(t, err, "no hunt H.404")
}

func (self *LocalToolsTest) TestCollectionPages() {
	t := self.T()
	for _, id := range []string{"F.1", "F.3", "F.2"} {
		self.CreateFlow("C.1", id)
	}
	s := self.server("reader")
	page := func(start uint64) (ids []string, next uint64) {
		out, err := s.listCollections(self.Ctx, ListCollectionsIn{
			ClientID: "C.1", Limit: 2, StartRow: start})
		require.NoError(t, err)
		for _, c := range out.Collections {
			ids = append(ids, c.FlowID)
		}
		return ids, out.NextStartRow
	}

	ids, next := page(0)
	assert.Equal(t, []string{"F.3", "F.2"}, ids)
	assert.Equal(t, uint64(2), next)
	ids, next = page(next)
	assert.Equal(t, []string{"F.1"}, ids)
	assert.Equal(t, uint64(0), next)
	ids, _ = page(9)
	assert.Empty(t, ids)

	// A start_row past int64 must not reach a slice index.
	for _, start := range []uint64{maxRowScan + 1, 1 << 63, math.MaxUint64} {
		_, err := s.listCollections(self.Ctx, ListCollectionsIn{
			ClientID: "C.1", StartRow: start})
		assert.ErrorContains(t, err, "start_row")
		_, err = s.getHuntResults(self.Ctx, HuntResultsIn{
			HuntID: "H.1", Artifact: "A", StartRow: start})
		assert.ErrorContains(t, err, "start_row")
		_, err = s.findClients(self.Ctx, FindClientsIn{StartRow: start})
		assert.Error(t, err)
		assert.NotPanics(t, func() {
			_, _ = s.getResults(self.Ctx, ResultsIn{
				ClientID: "C.1", FlowID: "F.1", Artifact: "A", StartRow: start})
			_, _ = s.getHuntFlows(self.Ctx, HuntFlowsIn{HuntID: "H.1", StartRow: start})
		})
	}

	// A collection with no stored rows says so.
	res, err := s.getResults(self.Ctx, ResultsIn{
		ClientID: "C.1", FlowID: "F.1", Artifact: "A"})
	require.NoError(t, err)
	assert.Contains(t, res.Note, "No rows")

	_, err = s.getCollection(self.Ctx, CollectionIn{ClientID: "C.1"})
	assert.ErrorContains(t, err, "flow_id")

	// A deleted flow still in the index doesn't repeat the others.
	db, err := datastore.GetDB(self.ConfigObj)
	require.NoError(t, err)
	require.NoError(t, db.DeleteSubject(self.ConfigObj,
		paths.NewFlowPathManager("C.1", "F.1").Path()))
	out, err := s.listCollections(self.Ctx, ListCollectionsIn{ClientID: "C.1"})
	require.NoError(t, err)
	assert.Len(t, out.Collections, 2)
}

// Pages of a hunt's collections add up when some were deleted.
func (self *LocalToolsTest) TestHuntFlowPages() {
	t := self.T()
	s := self.server("reader")
	hunt_dispatcher.SetHuntIdForTests("H.1")
	_, err := self.server("admin").createHunt(self.Ctx, CreateHuntIn{
		Artifacts: []string{"Test.Client.Pslist"}, Description: "d"})
	require.NoError(t, err)

	writer, err := result_sets.NewResultSetWriter(
		file_store.GetFileStore(self.ConfigObj),
		paths.NewHuntPathManager("H.1").Clients(),
		nil, utils.SyncCompleter, result_sets.TruncateMode)
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("F.%d", i)
		writer.Write(ordereddict.NewDict().Set("ClientId", "C.1").Set("FlowId", id))
		// The first two are gone.
		if i > 1 {
			self.CreateFlow("C.1", id)
		}
	}
	// So is this one's client.
	writer.Write(ordereddict.NewDict().Set("ClientId", "C.404").Set("FlowId", "F.5"))
	writer.Close()

	seen := []any{}
	states := []any{}
	start := uint64(0)
	for {
		out, err := s.getHuntFlows(self.Ctx, HuntFlowsIn{
			HuntID: "H.1", Rows: 2, StartRow: start})
		require.NoError(t, err)
		for _, row := range out.Rows {
			seen = append(seen, row["FlowId"])
			states = append(states, row["State"])
		}
		if out.NextStartRow == 0 {
			break
		}
		start = out.NextStartRow
	}
	assert.Equal(t, []any{"F.0", "F.1", "F.2", "F.3", "F.4", "F.5"}, seen)
	assert.Equal(t, []any{"deleted", "deleted", "queued", "queued", "queued", "deleted"}, states)
}

// Two conditions on one metadata key both reach the estimate.
func (self *LocalToolsTest) TestEstimateRepeatedMetadataKey() {
	t := self.T()
	manager, err := services.GetClientInfoManager(self.ConfigObj)
	require.NoError(t, err)
	for client_id, site := range map[string]string{"C.1": "eu-prod", "C.2": "us-prod"} {
		require.NoError(t, manager.SetMetadata(self.Ctx, client_id,
			ordereddict.NewDict().Set("department", site), "admin"))
	}
	s := self.server("reader")
	count, err := s.estimate(self.Ctx, &api_proto.HuntCondition{
		Metadata: []*api_proto.HuntMetadataCondition{
			{Key: "department", Regex: "prod$"}}})
	require.NoError(t, err)
	assert.Equal(t, uint64(2), count)
	count, err = s.estimate(self.Ctx, &api_proto.HuntCondition{
		Metadata: []*api_proto.HuntMetadataCondition{
			{Key: "department", Regex: "^eu"}, {Key: "department", Regex: "prod$"}}})
	require.NoError(t, err)
	assert.Equal(t, uint64(1), count)
}

func (self *LocalToolsTest) TestVQLTools() {
	t := self.T()
	ctx := self.Ctx

	valid, err := self.server("api_user").validateVQL(ctx, ValidateVQLIn{
		Query: "SELECT * FROM no_such_plugin()"})
	require.NoError(t, err)
	assert.False(t, valid.Valid)
	require.Len(t, valid.Diagnostics, 1)
	assert.Equal(t, "Unknown plugin no_such_plugin()", valid.Diagnostics[0].Message)
	assert.Equal(t, 1, valid.Diagnostics[0].Line)
	assert.Equal(t, 15, valid.Diagnostics[0].Column)

	// A syntax error says where it is too.
	valid, err = self.server("api_user").validateVQL(ctx, ValidateVQLIn{
		Query: "SELECT *\nFROM FROM info()"})
	require.NoError(t, err)
	assert.False(t, valid.Valid)
	require.Len(t, valid.Diagnostics, 1)
	assert.Equal(t, 2, valid.Diagnostics[0].Line)

	valid, err = self.server("api_user").validateVQL(ctx, ValidateVQLIn{
		Query: "SELECT * FROM info()"})
	require.NoError(t, err)
	assert.True(t, valid.Valid)
	assert.Empty(t, valid.Diagnostics)

	// A check that ran out of time doesn't pass the query.
	past, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	_, err = self.server("api_user").validateVQL(past, ValidateVQLIn{
		Query: "SELECT * FROM no_such_plugin()"})
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	// The api role may run queries.
	s := self.server("api_user")
	logging.ClearMemoryLogs()
	out, err := s.runVQL(ctx, RunVQLIn{Query: "SELECT 1 AS A, Foo FROM scope()",
		Env: map[string]string{"Foo": "bar"}})
	require.NoError(t, err)
	// The server's log names each query the MCP runs, and what for.
	assert.Regexp(t, `"msg":"MCP query".*"purpose":"run_vql","query":"SELECT 1 AS A`,
		strings.Join(logging.GetMemoryLogs(), "\n"))
	require.Len(t, out.Results.Rows, 1)
	assert.Equal(t, "bar", out.Results.Rows[0]["Foo"])
	// The query runs under the CPU limit its reply states, as on the
	// API's Query endpoint.
	assert.Contains(t, strings.Join(out.Logs, "\n"),
		fmt.Sprintf("Will throttle query to %.0f percent", s.opts.CollectCPULimit))

	// A refused call is reported apart.
	out, err = s.runVQL(ctx, RunVQLIn{
		Query: "SELECT collect_client(client_id='C.1', artifacts='Test.Client.Pslist') FROM scope()"})
	require.NoError(t, err)
	assert.NotEmpty(t, out.Denied)

	// Nor may a user without ANY_QUERY, as on the API's Query
	// endpoint: the reader role has less than the api role, so the
	// query user check passes, but the query is refused.
	_, err = self.server("reader").runVQL(ctx, RunVQLIn{Query: "SELECT 1 FROM scope()"})
	assert.ErrorContains(t, err, "requires permission ANY_QUERY to run queries")

	// A refusal after more log lines than run_vql keeps is still
	// reported.
	noisy, err := self.server("api_user").runVQL(ctx, RunVQLIn{Query: `
LET _ <= SELECT log(message="noise %v", args=_value, dedup=-1) FROM range(end=1100)
SELECT collect_client(client_id="C.1", artifacts="Test.Client.Pslist") AS Flow FROM scope()`})
	require.NoError(t, err)
	require.Len(t, noisy.Denied, 1)
	assert.Contains(t, noisy.Denied[0], "COLLECT_CLIENT")
	assert.Contains(t, noisy.Logs[len(noisy.Logs)-1], "more log lines not shown")

	// A user with more than the api role may not.
	_, err = self.server("admin").runVQL(ctx, RunVQLIn{Query: "SELECT 1 FROM scope()"})
	assert.ErrorContains(t, err, "has more than the api role")
}

// A plain word finds clients by label as well as by hostname.
func (self *LocalToolsTest) TestFindClientsByLabel() {
	t := self.T()
	labeler := services.GetLabeler(self.ConfigObj)
	for client_id, label := range map[string]string{
		"C.1": "production", "C.2": "alpha", "C.3": "Do NOT Touch"} {
		require.NoError(t, labeler.SetClientLabel(
			self.Ctx, self.ConfigObj, client_id, label))
	}
	for query, expected := range map[string][]string{
		"production":                 {"C.1"},
		"prod*":                      {"C.1"},
		"beta":                       {"C.2"},
		"alpha":                      {"C.1", "C.2"},
		"Do NOT Touch":               {"C.3"},
		"label:production":           {"C.1"},
		"host:production":            {},
		"C.3":                        {"C.3"},
		"all":                        {"C.1", "C.2", "C.3"},
		"alpha AND label:production": {"C.1"},
		"NOT label:production":       {"C.2", "C.3"},
		"beta OR host:gamma":         {"C.2", "C.3"},
	} {
		found, err := self.server("admin").findClients(self.Ctx, FindClientsIn{Query: query})
		require.NoError(t, err, query)
		ids := []string{}
		for _, c := range found.Clients {
			ids = append(ids, c.ClientID)
		}
		assert.ElementsMatch(t, expected, ids, query)
	}

	// none is a plain word too, not the search for unlabeled clients.
	require.NoError(t, labeler.RemoveClientLabel(
		self.Ctx, self.ConfigObj, "C.3", "Do NOT Touch"))
	require.NoError(t, labeler.SetClientLabel(
		self.Ctx, self.ConfigObj, "C.1", "nonesuch"))
	for query, expected := range map[string]string{"none": "C.1", "label:none": "C.3"} {
		found, err := self.server("admin").findClients(self.Ctx, FindClientsIn{Query: query})
		require.NoError(t, err, query)
		require.Len(t, found.Clients, 1, query)
		assert.Equal(t, expected, found.Clients[0].ClientID, query)
	}
}

// A bool parameter means the same however it is written.
func (self *LocalToolsTest) TestBoolParameters() {
	t := self.T()
	self.LoadArtifacts(`
name: Test.Bool
parameters:
- name: Flag
  type: bool
  default: Y
- name: Word
sources:
- query: SELECT * FROM scope()
`)
	s := self.server("admin")
	collect := func(value string) (string, error) {
		out, err := s.collectArtifact(self.Ctx, CollectIn{
			ClientID: "C.1", Artifact: "Test.Bool",
			Parameters: map[string]string{"Flag": value, "Word": "yes"}})
		if err != nil {
			return "", err
		}
		f, err := s.fetchFlow(self.Ctx, "C.1", out.Collection.FlowID)
		require.NoError(t, err)
		got := map[string]string{}
		for _, env := range f.GetRequest().GetSpecs()[0].GetParameters().GetEnv() {
			got[env.Key] = env.Value
		}
		// Only a bool is rewritten.
		assert.Equal(t, "yes", got["Word"])
		return got["Flag"], nil
	}
	for value, expected := range map[string]string{
		"Y": "Y", "yes": "Y", "ok": "Y", "TRUE": "Y", "N": "", "false": "", "": "",
	} {
		got, err := collect(value)
		require.NoError(t, err, value)
		assert.Equal(t, expected, got, value)
	}
	_, err := collect("maybe")
	assert.ErrorContains(t, err, "Flag is a bool")
}

// failedPlugin is a server where one plugin fails and logs line.
type failedPlugin struct {
	VQLCaller
	name, line string
}

func (self failedPlugin) Plugin(ctx context.Context, name string,
	args *ordereddict.Dict, max_rows int) ([]*ordereddict.Dict, error) {
	if name == self.name {
		return nil, &LoggedError{Line: self.line}
	}
	return self.VQLCaller.Plugin(ctx, name, args, max_rows)
}

// Failing to read the rows is an error, not an empty answer.
func (self *LocalToolsTest) TestFailedReadIsNotEmpty() {
	t := self.T()
	s := self.server("admin")
	started, err := s.collectArtifact(self.Ctx, CollectIn{
		ClientID: "C.1", Artifact: "Test.Client.Pslist"})
	require.NoError(t, err)

	flow_id := started.Collection.FlowID
	fail := func(name string) *Server {
		broken := self.server("admin")
		broken.backend = func(org string) VQLCaller {
			return failedPlugin{VQLCaller: s.backend(org),
				name: name, line: name + ": input/output error"}
		}
		return broken
	}
	in := ResultsIn{ClientID: "C.1", FlowID: flow_id, Artifact: "Test.Client.Pslist"}
	_, err = fail("flow_results").getResults(self.Ctx, in)
	assert.ErrorContains(t, err, "input/output error")

	// Nor does it mean the collection, hunt or artifact doesn't exist.
	_, err = fail("flows").fetchFlow(self.Ctx, "C.1", flow_id)
	assert.ErrorContains(t, err, "input/output error")
	_, err = fail("hunts").fetchHunt(self.Ctx, "H.1")
	assert.ErrorContains(t, err, "input/output error")
	_, err = fail("artifact_definitions").fetchArtifact(self.Ctx, "Test.Client.Pslist")
	assert.ErrorContains(t, err, "input/output error")

	// These really don't exist.
	_, err = s.fetchFlow(self.Ctx, "C.404", flow_id)
	assert.ErrorIs(t, err, errNoCollection)
	_, err = s.fetchFlow(self.Ctx, "C.1", "F.404")
	assert.ErrorIs(t, err, errNoCollection)
	_, err = s.fetchArtifact(self.Ctx, "No.Such.Artifact")
	assert.ErrorContains(t, err, "no artifact named")

	// What the server logs when it has no file for a result set.
	_, err = s.vql().Plugin(self.Ctx, "flow_results", args().Set("client_id", "C.1").
		Set("flow_id", flow_id).Set("artifact", "Test.Client.Pslist"), 1)
	assert.True(t, isNoResultSet(err), "%v", err)
	_, err = s.getResults(self.Ctx, in)
	assert.NoError(t, err)

	// A collection that returned rows should have the file.
	db, err := datastore.GetDB(self.ConfigObj)
	require.NoError(t, err)
	require.NoError(t, db.SetSubject(self.ConfigObj,
		paths.NewFlowPathManager("C.1", "F.LOST").Path(),
		&flows_proto.ArtifactCollectorContext{
			ClientId: "C.1", SessionId: "F.LOST",
			State:   flows_proto.ArtifactCollectorContext_FINISHED,
			Request: &flows_proto.ArtifactCollectorArgs{ClientId: "C.1"},
			QueryStats: []*crypto_proto.VeloStatus{{
				Status:            crypto_proto.VeloStatus_OK,
				ResultRows:        3,
				NamesWithResponse: []string{"Test.Client.Pslist"}}}}))
	in.FlowID = "F.LOST"
	_, err = s.getResults(self.Ctx, in)
	assert.ErrorContains(t, err, "again in a few seconds")
	self.writeRows("C.1", "F.LOST", "Test.Client.Pslist", 2)
	res, err := s.getResults(self.Ctx, in)
	require.NoError(t, err)
	assert.Len(t, res.Rows, 2)
	assert.Contains(t, res.Note, "returned 3 rows")
	self.writeRows("C.1", "F.LOST", "Test.Client.Pslist", 3)
	res, err = s.getResults(self.Ctx, in)
	require.NoError(t, err)
	assert.Empty(t, res.Note)
}

// The user's own permissions apply: a reader can read but not collect.
func (self *LocalToolsTest) TestPermissions() {
	t := self.T()
	s := self.server("reader")
	_, err := s.getClient(self.Ctx, ClientIn{ClientID: "C.1"})
	require.NoError(t, err)

	_, err = s.collectArtifact(self.Ctx, CollectIn{ClientID: "C.1",
		Artifact: "Test.Client.Pslist"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVQLDenied), err.Error())

	_, err = s.createHunt(self.Ctx, CreateHuntIn{
		Artifacts: []string{"Test.Client.Pslist"}, Description: "x"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVQLDenied), err.Error())
}

// A user with only collect_basic can collect an artifact marked basic,
// with parameters too, and no other.
func (self *LocalToolsTest) TestCollectBasic() {
	t := self.T()
	self.LoadArtifacts(`
name: Test.NotBasic
sources:
- query: SELECT * FROM scope()
`)
	principal := utils.GetSuperuserName(self.ConfigObj)
	require.NoError(t, services.SetPolicy(self.ConfigObj, principal, "basic",
		&acl_proto.ApiClientACL{Roles: []string{"reader"}, CollectBasic: true}))
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	require.NoError(t, err)
	require.NoError(t, manager.SetArtifactMetadata(self.Ctx, self.ConfigObj,
		"admin", "Test.Client.Pslist", &artifacts_proto.ArtifactMetadata{Basic: true}))

	in := CollectIn{ClientID: "C.1", Artifact: "Test.Client.Pslist",
		Parameters: map[string]string{"ProcessRegex": "bash"}}
	_, err = self.server("basic").collectArtifact(self.Ctx, in)
	require.NoError(t, err)

	// Marked basic, but the user has no permission to collect.
	_, err = self.server("reader").collectArtifact(self.Ctx, in)
	assert.True(t, errors.Is(err, ErrVQLDenied), "%v", err)

	// Not marked basic.
	_, err = self.server("basic").collectArtifact(self.Ctx, CollectIn{
		ClientID: "C.1", Artifact: "Test.NotBasic"})
	assert.True(t, errors.Is(err, ErrVQLDenied), "%v", err)
}

// get_policy asks the server, in VQL, about the user the connection
// runs as. These users have roles but no user record, as an API
// client made with config api_client has.
func (self *LocalToolsTest) TestPolicy() {
	t := self.T()
	p, err := self.server("reader").getPolicy(self.Ctx, PolicyIn{})
	require.NoError(t, err)
	assert.Equal(t, "reader", p.User)
	assert.Equal(t, "root", p.Org)
	assert.Equal(t, []string{"reader"}, p.Roles)
	assert.Contains(t, p.Permissions, "READ_RESULTS")
	assert.NotContains(t, p.Permissions, "COLLECT_CLIENT")
	assert.NotContains(t, p.Note, "Could not ask")

	p, err = self.server("api_user").getPolicy(self.Ctx, PolicyIn{})
	require.NoError(t, err)
	assert.Equal(t, []string{"api"}, p.Roles)
	assert.Contains(t, p.Permissions, "ANY_QUERY")
}

// Each tool works in the org its connection is in, as /mcp/<org id>
// gives it: the org's own clients, collections and hunts, and the
// user's permissions in that org, not in the root org.
func (self *LocalToolsTest) TestToolsInAnotherOrg() {
	t := self.T()
	ctx := self.Ctx
	org_manager, err := services.GetOrgManager()
	require.NoError(t, err)
	_, err = org_manager.CreateNewOrg("ToolsOrg", "OTOOLS", services.RandomNonce)
	require.NoError(t, err)
	org_config, err := org_manager.GetOrgConfig("OTOOLS")
	require.NoError(t, err)

	// One client of its own; the root org's three are not in it.
	client_info_manager, err := services.GetClientInfoManager(org_config)
	require.NoError(t, err)
	require.NoError(t, client_info_manager.Set(ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: "C.9", Hostname: "delta", System: "linux",
			Ping: uint64(utils.GetTime().Now().UnixNano() / 1000),
		}}))
	indexer, err := services.GetIndexer(org_config)
	require.NoError(t, err)
	require.NoError(t, indexer.RebuildIndex(ctx, org_config))

	principal := utils.GetSuperuserName(self.ConfigObj)
	// admin administers both orgs; reader is a member of root only.
	require.NoError(t, services.GrantRoles(org_config, principal,
		"admin", []string{"administrator"}))
	in_org := func(user string) *Server {
		s := self.server(user)
		s.backend = LocalBackend(user, "OTOOLS")
		return s
	}
	s := in_org("admin")

	found, err := s.findClients(ctx, FindClientsIn{})
	require.NoError(t, err)
	require.Len(t, found.Clients, 1)
	assert.Equal(t, "C.9", found.Clients[0].ClientID)

	policy, err := s.getPolicy(ctx, PolicyIn{})
	require.NoError(t, err)
	assert.Equal(t, "OTOOLS", policy.Org)
	assert.Equal(t, []string{"administrator"}, policy.Roles)

	collected, err := s.collectArtifact(ctx, CollectIn{ClientID: "C.9",
		Artifact: "Test.Client.Pslist"})
	require.NoError(t, err)
	flow_id := collected.Collection.FlowID
	listed, err := s.listCollections(ctx, ListCollectionsIn{ClientID: "C.9"})
	require.NoError(t, err)
	require.Len(t, listed.Collections, 1)
	assert.Equal(t, flow_id, listed.Collections[0].FlowID)

	self.writeRowsIn(org_config, "C.9", flow_id, "Test.Client.Pslist", 3)
	results, err := s.getResults(ctx, ResultsIn{ClientID: "C.9", FlowID: flow_id,
		Artifact: "Test.Client.Pslist"})
	require.NoError(t, err)
	assert.Len(t, results.Rows, 3)

	hunt_dispatcher.SetHuntIdForTests("H.9")
	created, err := s.createHunt(ctx, CreateHuntIn{
		Artifacts: []string{"Test.Client.Pslist"}, Description: "in the org"})
	require.NoError(t, err)
	assert.Equal(t, uint64(1), created.EstimatedClients)
	hunts, err := s.listHunts(ctx, ListHuntsIn{})
	require.NoError(t, err)
	require.Len(t, hunts.Hunts, 1)
	assert.Equal(t, "H.9", hunts.Hunts[0].HuntID)

	// None of it is in the root org.
	root := self.server("admin")
	found, err = root.findClients(ctx, FindClientsIn{Query: "C.9"})
	require.NoError(t, err)
	assert.Empty(t, found.Clients)
	hunts, err = root.listHunts(ctx, ListHuntsIn{})
	require.NoError(t, err)
	assert.Empty(t, hunts.Hunts)

	// A user with no role in the org gets nothing there, whatever it
	// may do in the root org.
	_, err = in_org("reader").findClients(ctx, FindClientsIn{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVQLDenied), err.Error())
}

func TestLocalTools(t *testing.T) {
	suite.Run(t, &LocalToolsTest{})
}

// Collections, cancels and hunt changes made through the tools leave
// the same audit records as the GUI's, under the caller's name.
func (self *LocalToolsTest) TestAuditRecords() {
	t := self.T()
	ctx := self.Ctx
	s := self.server("admin")

	journal, err := services.GetJournal(self.ConfigObj)
	require.NoError(t, err)
	events, cancel := journal.Watch(ctx, artifacts.AUDIT_LOGS, "test")
	defer cancel()

	collected, err := s.collectArtifact(ctx, CollectIn{ClientID: "C.2",
		Artifact: "Test.Client.Pslist"})
	require.NoError(t, err)
	_, err = s.cancelCollection(ctx, CollectionIn{ClientID: "C.2",
		FlowID: collected.Collection.FlowID})
	require.NoError(t, err)
	created, err := s.createHunt(ctx, CreateHuntIn{
		Artifacts: []string{"Test.Client.Pslist"}, Description: "audit"})
	require.NoError(t, err)
	_, err = s.startHunt(ctx, HuntIn{HuntID: created.Hunt.HuntID})
	require.NoError(t, err)

	want := map[string]bool{"ScheduleFlow": true, "CancelFlow": true,
		"CreateHunt": true, "ModifyHunt": true}
	deadline := time.After(10 * time.Second)
	for len(want) > 0 {
		select {
		case row := <-events:
			operation, _ := row.GetString("operation")
			principal, _ := row.GetString("principal")
			if want[operation] {
				assert.Equal(t, "admin", principal, operation)
				delete(want, operation)
			}
		case <-deadline:
			t.Fatalf("no audit record for %v", want)
		}
	}
}

// The query user check moves into each other org as query(org_id=...)
// would, and finds what the user may do there.
func (self *LocalToolsTest) TestQueryUserInAnotherOrg() {
	t := self.T()
	org_manager, err := services.GetOrgManager()
	require.NoError(t, err)
	_, err = org_manager.CreateNewOrg("SideOrg", "OSIDE", services.RandomNonce)
	require.NoError(t, err)
	side_config, err := org_manager.GetOrgConfig("OSIDE")
	require.NoError(t, err)

	// READ_RESULTS lets a query move there; COLLECT_CLIENT is more
	// than the api role allows. No ANY_QUERY there.
	principal := utils.GetSuperuserName(self.ConfigObj)
	require.NoError(t, services.SetPolicy(side_config, principal, "api_user",
		&acl_proto.ApiClientACL{ReadResults: true, CollectClient: true}))

	logging.ClearMemoryLogs()
	_, err = CheckQueryUserFor(self.Ctx, LocalBackend("api_user", ""), false, CLISettings, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "collect_client in org SideOrg (OSIDE)")
	// The check's own query is logged as the check, not as run_vql.
	assert.Contains(t, strings.Join(logging.GetMemoryLogs(), "\n"),
		`"purpose":"checking the query tier's user"`)

	// Without READ_RESULTS there, no query can move there.
	require.NoError(t, services.SetPolicy(side_config, principal, "api_user",
		&acl_proto.ApiClientACL{CollectClient: true}))
	_, err = CheckQueryUserFor(self.Ctx,
		LocalBackend("api_user", ""), false, CLISettings, nil)
	assert.NoError(t, err)
}
