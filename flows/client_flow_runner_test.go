package flows_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	"www.velocidex.com/golang/velociraptor/api"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	crypto_client "www.velocidex.com/golang/velociraptor/crypto/client"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	file_store_api "www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/flows"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/server"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/journal"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"

	_ "www.velocidex.com/golang/velociraptor/result_sets/simple"
	_ "www.velocidex.com/golang/velociraptor/result_sets/timed"
)

var (
	mock_definitions = []string{`
name: Windows.Remediation.QuarantineMonitor
type: CLIENT_EVENT
`, `
name: System.Hunt.Creation
type: SERVER_EVENT
`, `
name: Server.Internal.ClientPing
type: INTERNAL
`, `
name: Server.Internal.ClientInfoSnapshot
type: INTERNAL
`, `
name: System.Flow.Archive
type: SERVER
`, `
name: Server.Internal.Enrollment
type: INTERNAL
`, `
name: Generic.Client.Info
type: CLIENT
sources:
- name: BasicInformation
  query: SELECT * FROM info()
- name: Users
  precondition: SELECT OS From info() where OS = 'windows'
  query: SELECT * FROM info()
`, `
name: Server.Internal.Alerts
type: SERVER_EVENT
`, `
name: Server.Internal.ClientScheduled
type: INTERNAL
`, `
name: Custom.Server.Events
type: SERVER_EVENT
`}
)

type ServerTestSuite struct {
	test_utils.TestSuite
	server                *server.Server
	client_crypto         *crypto_client.ClientCryptoManager
	client_id             string
	investigator_username string
}

type MockAPIClientFactory struct {
	mock api_proto.APIClient
}

func (self MockAPIClientFactory) GetAPIClient(
	ctx context.Context,
	config_obj *config_proto.Config) (api_proto.APIClient, func() error, error) {
	return self.mock, func() error { return nil }, nil
}

type blockingDataStore struct {
	datastore.DataStore

	blocked_path   string
	write_started  chan struct{}
	write_done     chan struct{}
	continue_write chan struct{}
	block_once     sync.Once
}

func (self *blockingDataStore) SetSubjectWithCompletion(
	config_obj *config_proto.Config,
	urn file_store_api.DSPathSpec,
	message proto.Message,
	completion func()) error {

	if urn.AsClientPath() != self.blocked_path {
		return self.DataStore.SetSubjectWithCompletion(
			config_obj, urn, message, completion)
	}

	block_write := false
	self.block_once.Do(func() {
		block_write = true
		close(self.write_started)
	})
	if !block_write {
		return self.DataStore.SetSubjectWithCompletion(
			config_obj, urn, message, completion)
	}

	go func() {
		defer close(self.write_done)

		<-self.continue_write
		_ = self.DataStore.SetSubjectWithCompletion(
			config_obj, urn, message, completion)
	}()
	return nil
}

func (self *ServerTestSuite) SetupTest() {
	self.ConfigObj = self.LoadConfig()
	self.ConfigObj.Services.HuntDispatcher = true
	self.ConfigObj.Services.ClientMonitoring = true
	self.ConfigObj.Services.Interrogation = true
	self.ConfigObj.Client.Concurrency = 1

	self.LoadArtifactsIntoConfig(mock_definitions)

	var err error
	self.TestSuite.SetupTest()

	self.server, err = server.NewServer(self.Sm.Ctx, self.ConfigObj, self.Sm.Wg)
	require.NoError(self.T(), err)

	self.client_crypto, err = crypto_client.NewClientCryptoManager(self.Ctx,
		self.ConfigObj, []byte(self.ConfigObj.Writeback.PrivateKey))
	require.NoError(self.T(), err)

	_, err = self.client_crypto.AddCertificate(self.ConfigObj, []byte(
		self.ConfigObj.Frontend.Certificate))

	require.NoError(self.T(), err)

	self.client_id = self.client_crypto.ClientId()

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{ClientId: self.client_id},
	})
	assert.NoError(self.T(), err)

	user_manager := services.GetUserManager()
	self.investigator_username = "UserInvestigator"
	err = user_manager.SetUser(self.Sm.Ctx,
		&api_proto.VelociraptorUser{
			Name: self.investigator_username,
		})
	assert.NoError(self.T(), err)

	principal := utils.GetSuperuserName(self.ConfigObj)
	err = services.GrantRoles(self.ConfigObj, principal,
		self.investigator_username,
		[]string{"investigator"})
	assert.NoError(self.T(), err)
}

// Check that flows go through their respective states
func (self *ServerTestSuite) TestFlowStates() {
	var flow_ids []string

	time_origin := int64(100)

	closer := utils.MockTime(utils.NewMockClock(time.Unix(time_origin, 0)))
	defer closer()

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Create 5 flows to the client.
	for i := 0; i < 5; i++ {
		flow_id, err := self.createArtifactCollection()
		require.NoError(self.T(), err)

		flow_ids = append(flow_ids, flow_id)

		flow_details, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, flow_id)
		assert.NoError(self.T(), err)

		// Our initial state is RUNNING
		assert.Equal(self.T(), flow_details.Context.State,
			flows_proto.ArtifactCollectorContext_RUNNING)
	}

	_ = flow_ids

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Should be one flow request scheduled.
	messages, err := client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// We should have 5 messages waiting for the client - one for each flow.
	assert.Equal(self.T(), len(messages), 5)

	// Now draine some messages to the client - concurrency is set to
	// 1 so we will pull 3 messages from the queue.
	tasks, err := client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// For backwards compatibility tasks are expanded so we only care
	// about the flow requests in current version.
	requests := getFlowRequests(tasks)
	assert.Equal(self.T(), len(requests), 3)

	// Two tasks remain in the queue.
	tasks_remaining, err := client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), len(tasks_remaining), 2)

	// We do not send any more tasks to the client until these ones
	// are done
	tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), len(tasks), 0)

	// The client info record shows which flows are currently in
	// flight.
	var client_info *services.ClientInfo
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		client_info, err = client_info_manager.Get(self.Ctx, self.client_id)
		assert.NoError(self.T(), err)

		return len(client_info.InFlightFlows) > 0
	})

	// Each flow is set to be in flight now
	assert.Equal(self.T(), len(client_info.InFlightFlows), 3)

	for in_flight := range client_info.InFlightFlows {
		flow_details, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, in_flight)
		assert.NoError(self.T(), err)

		// The flow is in the WAITING state now until the client sends
		// any status updates
		assert.Equal(self.T(), flow_details.Context.State,
			flows_proto.ArtifactCollectorContext_WAITING)

		// Emulate a response from the flow - just some progress
		// report - this acks that we are running the query now.
		runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
		assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
			&crypto_proto.VeloMessage{
				Source:    self.client_id,
				SessionId: in_flight,
				RequestId: constants.ProcessVQLResponses,
				FlowStats: &crypto_proto.FlowStats{
					QueryStatus: []*crypto_proto.VeloStatus{
						{
							Status: crypto_proto.VeloStatus_PROGRESS,
						},
					},
				},
			}))

		runner.Close(self.Ctx)

		flow_details, err = launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, in_flight)
		assert.NoError(self.T(), err)

		// The flow is in the IN_PROGRESS state now.
		assert.Equal(self.T(), flow_details.Context.State,
			flows_proto.ArtifactCollectorContext_IN_PROGRESS)

		// Advance time by 10 minutes to emulate client going away for
		// a while.
		time_origin += 600
		clock := utils.NewMockClock(time.Unix(time_origin, 0))
		closer := utils.MockTime(clock)
		defer closer()

		// The flow is in the UNRESPONSIVE state now.
		vtesting.WaitUntil(1*time.Second, self.T(), func() bool {
			flow_details, err = launcher.GetFlowDetails(
				self.Ctx, self.ConfigObj, services.GetFlowOptions{},
				self.client_id, in_flight)
			assert.NoError(self.T(), err)

			// Move time forward on each iteration
			time_origin += 60
			clock.Set(time.Unix(time_origin, 0))

			return flow_details.Context.State == flows_proto.ArtifactCollectorContext_UNRESPONSIVE
		})
		assert.Equal(self.T(), flow_details.Context.State,
			flows_proto.ArtifactCollectorContext_UNRESPONSIVE)

		// Lets complete the flow.
		runner = flows.NewFlowRunner(self.Ctx, self.ConfigObj)
		assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
			&crypto_proto.VeloMessage{
				Source:    self.client_id,
				SessionId: in_flight,
				RequestId: constants.ProcessVQLResponses,
				FlowStats: &crypto_proto.FlowStats{
					QueryStatus: []*crypto_proto.VeloStatus{
						{
							Status: crypto_proto.VeloStatus_OK,
						},
					},
					FlowComplete: true,
				},
			}))

		runner.Close(self.Ctx)

		flow_details, err = launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, in_flight)
		assert.NoError(self.T(), err)

		// The flow is in the FINISHED state now.
		assert.Equal(self.T(), flow_details.Context.State,
			flows_proto.ArtifactCollectorContext_FINISHED)
	}

	// The client record should not have any in flight flows now.
	vtesting.WaitUntilWithError(15*time.Second, self.T(), func() bool {
		client_info, err := client_info_manager.Get(self.Ctx, self.client_id)
		assert.NoError(self.T(), err)

		return len(client_info.InFlightFlows) == 0
	}, func() string {
		client_info, _ := client_info_manager.Get(self.Ctx, self.client_id)
		return json.MustMarshalString(client_info)
	})

	// Lets get the next batch of flows off the queue. This is now
	// possible because the in_flight flows have been cleared.
	tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)

	// For backwards compatibility tasks are expanded so we only care
	// about the flow requests in current version.
	requests = getFlowRequests(tasks)
	assert.Equal(self.T(), len(requests), 2)

	// Now lets simulate the client crashing... Advance time by 10 minutes
	time_origin += 600

	clock := utils.NewMockClock(time.Unix(time_origin, 0))
	closer = utils.MockTime(clock)
	defer closer()

	vtesting.WaitUntilWithError(15*time.Second, self.T(), func() bool {
		// Get the next set of tasks for the client.
		tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
		assert.NoError(self.T(), err)

		time_origin += 60
		clock.Set(time.Unix(time_origin, 0))

		return len(tasks) == 1
	}, func() string {
		client_info, _ := client_info_manager.Get(self.Ctx, self.client_id)
		return json.MustMarshalString(client_info)
	})

	// The server will send the client a flow stats request - please
	// tell me about these flows. If the client really crashed it will
	// know nothing about these flows and send an automated
	// termination for them.
	assert.Equal(self.T(), len(tasks), 1)
	assert.Equal(self.T(), len(tasks[0].FlowStatsRequest.FlowId), 2)
}

func (self *ServerTestSuite) TestEnrollment() {
	// Enrollment occurs when the client sends an unauthenticated
	// CSR message.
	csr_message, err := self.client_crypto.GetCSR()
	require.NoError(self.T(), err)

	wg := &sync.WaitGroup{}
	messages := []*ordereddict.Dict{}

	wg.Add(1)
	services.GetPublishedEvents(
		self.ConfigObj,
		artifacts.ENROLLMENT_QUEUE.Queue(),
		wg, 1, &messages)

	err = self.server.ProcessSingleUnauthenticatedMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			CSR: &crypto_proto.Certificate{Pem: csr_message}})
	assert.NoError(self.T(), err)

	db, err := datastore.GetDB(self.ConfigObj)
	require.NoError(self.T(), err)

	pub_key := &crypto_proto.PublicKey{}
	err = db.GetSubject(
		self.ConfigObj,
		paths.NewClientPathManager(self.client_id).Key(),
		pub_key)

	assert.NoError(self.T(), err)

	assert.Regexp(self.T(), "RSA PUBLIC KEY", string(pub_key.Pem))

	wg.Wait()

	// Check that Server.Internal.Enrollment is scheduled for this
	// client. The enrollment service will respond to this
	// message.
	client_id, pres := messages[0].GetString("ClientId")
	assert.True(self.T(), pres)
	assert.Equal(self.T(), client_id, self.client_id)
}

func (self *ServerTestSuite) TestClientEventTable() {
	t := self.T()

	ctrl := gomock.NewController(self.T())
	defer ctrl.Finish()

	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	defer runner.Close(self.Ctx)

	// Set a new event monitoring table
	client_event_manager, err := services.ClientEventManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = client_event_manager.SetClientMonitoringState(self.Ctx,
		self.ConfigObj, self.investigator_username,
		&flows_proto.ClientEventTable{
			Artifacts: &flows_proto.ArtifactCollectorArgs{
				Artifacts: []string{"Generic.Client.Stats"},
			},
		})
	require.NoError(t, err)

	// The version of the currently installed table.
	version := client_event_manager.GetClientMonitoringState().Version

	// Wait a bit.
	time.Sleep(time.Second)

	// Send a message from client to trigger check
	err = runner.ProcessSingleMessage(self.Ctx, &crypto_proto.VeloMessage{
		Source:         self.client_id,
		SessionId:      "F.1233",
		ForemanCheckin: &actions_proto.ForemanCheckin{},
	})
	assert.NoError(self.T(), err)

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	var tasks []*crypto_proto.VeloMessage
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		tasks, err = client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		assert.NoError(t, err)
		return len(tasks) == 1
	})

	// This should send an UpdateEventTable message.
	assert.Equal(t, tasks[0].SessionId, "F.Monitoring")
	assert.NotNil(t, tasks[0].UpdateEventTable)

	// The client version is more advanced than the server version
	// therefore no new updates required.
	assert.True(t, tasks[0].UpdateEventTable.Version > version)
}

// Create a new hunt. Client sends a ForemanCheckin message with
// LastHuntTimestamp = 0 and will receive the UpdateForeman message.
func (self *ServerTestSuite) TestForeman() {
	t := self.T()
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	defer runner.Close(self.Ctx)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	// The hunt will launch the Generic.Client.Info on the client.
	expected := api.MakeCollectorRequest(
		self.client_id, "Generic.Client.Info")
	expected.MaxUploadBytes = 1073741824

	new_hunt, err := hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj,
		acl_managers.NullACLManager{},
		&api_proto.Hunt{
			Creator:      "Admin",
			State:        api_proto.Hunt_RUNNING,
			StartRequest: expected,
		})
	assert.NoError(t, err)

	// Check for hunt object in the data store.
	hunt, pres := hunt_dispatcher.GetHunt(self.Ctx,
		services.GetHuntOptions{Request: true}, new_hunt.HuntId)
	require.True(self.T(), pres)

	assert.NotNil(t, hunt.StartRequest.CompiledCollectorArgs)

	hunt.StartRequest.FlowId = ""
	hunt.StartRequest.CompiledCollectorArgs = nil
	expected.CompiledCollectorArgs = nil
	hunt.StartRequest.Creator = ""

	assert.Equal(t, hunt.StartRequest, expected)

	// Send a message from client to trigger check
	err = runner.ProcessSingleMessage(self.Ctx, &crypto_proto.VeloMessage{
		Source:         self.client_id,
		SessionId:      "F.1233",
		ForemanCheckin: &actions_proto.ForemanCheckin{},
	})
	assert.NoError(t, err)

	// Server should schedule the new hunt on the client.
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	var tasks []*crypto_proto.VeloMessage
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		tasks, err = client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		assert.NoError(t, err)
		return len(tasks) == 1
	})

	// Task should be UpdateEventTable message.
	assert.Equal(t, tasks[0].SessionId, "F.Monitoring")
	require.NotNil(t, tasks[0].UpdateEventTable)

	// The client_info_manager will remember the last hunt timestamp
	stats, err := client_info_manager.GetStats(self.Ctx, self.client_id)
	assert.NoError(t, err)

	assert.Equal(t, stats.LastHuntTimestamp, hunt.StartTime)
}

func (self *ServerTestSuite) RequiredFilestoreContains(
	filename file_store_api.FSPathSpec, regex string) {

	file_store_factory := test_utils.GetMemoryFileStore(self.T(), self.ConfigObj)

	db, err := datastore.GetDB(self.ConfigObj)
	assert.NoError(self.T(), err)

	value, pres := file_store_factory.Get(datastore.AsFilestoreFilename(
		db, self.ConfigObj, filename))
	if !pres {
		self.T().FailNow()
	}

	require.Regexp(self.T(), regexp.MustCompile(regex), string(value))
}

// Receiving a response from the server to the monitoring flow will
// write the rows into a jsonl file in the client's monitoring area.
func (self *ServerTestSuite) TestMonitoring() {
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err := runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
			VQLResponse: &actions_proto.VQLResponse{
				Columns: []string{
					"ClientId", "Timestamp", "Fqdn", "HuntId"},

				// Ignore the client id that the client sends to us -
				// we always tag the row with the proper client id.
				JSONLResponse: "{\"ClientId\": \"Fake\", \"HuntId\": \"H.123\"}\n",
				TotalRows:     1,
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Stats",
				},
			},
		})
	assert.NoError(self.T(), err)

	runner.Close(self.Ctx)

	path_manager := artifacts.NewArtifactPathManagerWithMode(
		self.ConfigObj, self.client_id, constants.MONITORING_WELL_KNOWN_FLOW,
		"Generic.Client.Stats", artifact_modes.MODE_CLIENT_EVENT)

	file_store_factory := file_store.GetFileStore(self.ConfigObj)
	rs_reader, err := result_sets.NewResultSetReader(
		file_store_factory, path_manager.Path())
	assert.NoError(self.T(), err)
	defer rs_reader.Close()

	rows := 0
	for row := range rs_reader.Rows(self.Ctx) {
		client_id, _ := row.GetString("ClientId")
		assert.Equal(self.T(), self.client_id, client_id)
		rows++
	}
	assert.Equal(self.T(), 1, rows)
}

// The periodic Server.Internal.ClientInfo update sets the client
// version in the client record.
func (self *ServerTestSuite) TestClientInfoUpdatesVersion() {
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err := runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
			VQLResponse: &actions_proto.VQLResponse{
				// Same field names the client sends (http_comms/comms.go).
				JSONLResponse: `{"hostname": "host1", "client_version": "0.78.0", "build_time": "2026-12-01T00:00:00Z", "build_url": "https://example.com/build/1"}` + "\n",
				TotalRows:     1,
				Query: &actions_proto.VQLRequest{
					Name: "Server.Internal.ClientInfo",
				},
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	client_info, err := client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), "host1", client_info.Hostname)
	assert.Equal(self.T(), "0.78.0", client_info.ClientVersion)
	assert.Equal(self.T(), "2026-12-01T00:00:00Z", client_info.BuildTime)
	assert.Equal(self.T(), "https://example.com/build/1", client_info.BuildUrl)
}

// Sending the message to a well known flow is rejected depending on
// the flow.
func (self *ServerTestSuite) TestMonitoringWellKnownFlow() {
	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(self.T(), err)

	rows := vtesting.RowCollector{}
	sub_ctx, cancel := context.WithCancel(self.Ctx)
	defer cancel()

	// Collect all completions
	err = journal.WatchQueueWithCB(sub_ctx, self.ConfigObj, self.Wg,
		services.JournalOptions{
			ArtifactName: "System.Flow.Completion",
			ArtifactType: artifact_modes.MODE_CLIENT_EVENT,
		}, "TestWatcher",
		func(ctx context.Context, config_obj *config_proto.Config,
			row *ordereddict.Dict) error {
			rows.Push(row)
			return nil
		})
	require.NoError(self.T(), err)

	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	msg := &crypto_proto.VeloMessage{
		Source:    self.client_id,
		SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
		VQLResponse: &actions_proto.VQLResponse{
			Columns: []string{
				"ClientId", "Timestamp", "Fqdn", "HuntId"},

			JSONLResponse: "{\"ClientId\": \"Fake\", \"HuntId\": \"H.123\"}\n",
			TotalRows:     1,
			Query: &actions_proto.VQLRequest{
				Name: "System.Flow.Completion",
			},
		},
	}

	// Send a fake completion disguised as a monitoring message
	err = runner.ProcessSingleMessage(self.Ctx, msg)

	// Although System.Flow.Completion is a MODE_CLIENT_EVENT
	// Artifact, only trusted users are allowed to write to it. The
	// message will be rejected.
	assert.Error(self.T(), err)
	assert.ErrorContains(self.T(), err,
		"ignored on queue System.Flow.Completion")

	// Send a real completion
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{Status: crypto_proto.VeloStatus_OK, QueryId: 1},
					{Status: crypto_proto.VeloStatus_OK, QueryId: 2},
				},
				FlowComplete: true,
			},
		})

	runner.Close(self.Ctx)

	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		return len(rows.Get()) == 1
	})

	assert.Equal(self.T(), 1, len(rows.Get()))
}

// Receiving a response from the server to the monitoring flow will
// write the rows into a jsonl file in the client's monitoring area.
func (self *ServerTestSuite) TestMonitoringAlerts() {
	closer := utils.MockTime(utils.NewMockClock(time.Unix(1602103388, 0)))
	defer closer()

	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err := runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
			LogMessage: &crypto_proto.LogMessage{
				Id:           1,
				NumberOfRows: 1,
				Jsonl:        `{"client_time": 10, "level":"ALERT","message": "{\"field1\": \"test\"}"}`,
				Artifact:     "Generic.Client.Stats",
				Level:        logging.ALERT,
			},
		})
	assert.NoError(self.T(), err)

	runner.Close(self.Ctx)

	golden := ordereddict.NewDict()
	fs := test_utils.GetMemoryFileStore(self.T(), self.ConfigObj)
	for _, path := range []string{
		"/server_artifacts/Server.Internal.Alerts/2020-10-07.json",
		"/server_artifacts/EventTest.Alert/2020-10-07.json",
	} {
		value, pres := fs.Get(path)
		if pres {
			golden.Set(path, strings.Split(string(value), "\n"))
		}
	}
	goldie.AssertJson(self.T(), "TestMonitoringAlerts", golden)
}

// Monitoring queries which upload data.
func (self *ServerTestSuite) TestMonitoringWithUpload() {
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err := runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
			RequestId: constants.TransferWellKnownFlowId,
			FileBuffer: &actions_proto.FileBuffer{
				Pathspec: &actions_proto.PathSpec{
					Path:       "/etc/passwd",
					Components: []string{"etc", "passwd"},
				},
				Data: []byte("Hello"),
				Size: 10000,
			},
		})
	assert.NoError(self.T(), err)

	runner.Close(self.Ctx)

	path_manager := paths.NewFlowPathManager(
		self.client_id, "F.Monitoring").GetUploadsFile(
		"file", "/etc/passwd", []string{"etc", "passwd"})
	self.RequiredFilestoreContains(path_manager.Path(), "Hello")
}

// Make sure that client monitoring messages are not routed to server
// monitoring queues
func (self *ServerTestSuite) TestMonitoringSendingToServerArtifact() {

	wg := &sync.WaitGroup{}
	messages := []*ordereddict.Dict{}

	// Simulate a server event artifact.
	opts := services.JournalOptions{
		ArtifactName: "Custom.Server.Events",
		ArtifactType: artifact_modes.MODE_SERVER_EVENT,
	}

	// Get the first event from the queue
	wg.Add(1)
	services.GetPublishedEvents(
		self.ConfigObj, opts.Queue(), wg, 1, &messages)

	// Have the client send a client monitoring packet for this server
	// event. Client monitoring **always** writes the data in the
	// client's client monitoring area regardless of the actual
	// artifact named.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err := runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: constants.MONITORING_WELL_KNOWN_FLOW,
			VQLResponse: &actions_proto.VQLResponse{
				Columns: []string{
					"ClientId", "Data"},
				JSONLResponse: "{\"ClientId\": \"Fake\", \"Data\": \"FakeData\"}\n",
				TotalRows:     1,
				Query: &actions_proto.VQLRequest{
					Name: "Custom.Server.Events",
				},
			},
		})
	assert.NoError(self.T(), err)

	runner.Close(self.Ctx)

	// Now send one message to the server event artifact
	// directly. This should be collected by the GetPublishedEvents()
	// call above.
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{
			ordereddict.NewDict().Set("Sentinel", 1)},
		opts.WithSuperUser().WithFrom("User"))
	assert.NoError(self.T(), err)

	wg.Wait()

	// We only received the Sentinel row - meaning the inject client
	// monitoring result was not broadcast to the listener.
	assert.Equal(self.T(), 1, len(messages))
	assert.Contains(self.T(), json.MustMarshalString(messages), "Sentinel")

	// The data should still be written on disk as if the artifact is
	// a client event artifact. This is because client monitoring is
	// always treated as CLIENT_EVENT type artifact.
	path_manager := artifacts.NewArtifactPathManagerWithMode(
		self.ConfigObj, self.client_id, "", "Custom.Server.Events",
		artifact_modes.MODE_CLIENT_EVENT)

	self.RequiredFilestoreContains(
		path_manager.Path(), "FakeData")

}

// Test that log messages are written to the flow
func (self *ServerTestSuite) TestLog() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate log messages from client to flow delivered in
	// separate POST.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			LogMessage: &crypto_proto.LogMessage{
				Jsonl: "{\"message\":\"Foobar\"}\n",
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			LogMessage: &crypto_proto.LogMessage{
				Jsonl: "{\"message\":\"ZooBar\"}\n",
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	path_spec := paths.NewFlowPathManager(self.client_id, flow_id).Log()
	self.RequiredFilestoreContains(path_spec, "Foobar")
	self.RequiredFilestoreContains(path_spec, "ZooBar")
}

func (self *ServerTestSuite) TestScheduleCollection() {
	t := self.T()
	request := &flows_proto.ArtifactCollectorArgs{
		ClientId:  self.client_id,
		Creator:   utils.GetSuperuserName(self.ConfigObj),
		Artifacts: []string{"Generic.Client.Info"},
	}

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	repository, err := manager.GetGlobalRepository(self.ConfigObj)
	require.NoError(t, err)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx,
		self.ConfigObj,
		acl_managers.NullACLManager{},
		repository,
		request, nil)
	assert.NoError(t, err)

	// Launching the artifact will schedule one query on the client.
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	var tasks []*crypto_proto.VeloMessage
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		tasks, err = client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		assert.NoError(t, err)
		return len(tasks) == 1
	})

	// The request sends a single FlowRequest task with two queries
	assert.Equal(t, len(tasks[0].FlowRequest.VQLClientActions), 2)

	collection_context, err := launcher.GetFlowDetails(
		self.Ctx, self.ConfigObj, services.GetFlowOptions{
			Request: true,
		},
		self.client_id, flow_id)
	assert.NoError(self.T(), err)

	assert.Equal(t, collection_context.Context.Request, request)
}

// Schedule a flow in the database and return its flow id
func (self *ServerTestSuite) createArtifactCollection() (string, error) {
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	repository, err := manager.GetGlobalRepository(self.ConfigObj)
	require.NoError(self.T(), err)

	// Schedule a flow in the database.
	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx,
		self.ConfigObj,
		acl_managers.NullACLManager{},
		repository,
		&flows_proto.ArtifactCollectorArgs{
			ClientId:  self.client_id,
			Creator:   utils.GetSuperuserName(self.ConfigObj),
			Artifacts: []string{"Generic.Client.Info"},
		}, nil)

	return flow_id, err
}

// Test that uploaded buffers are written to the file store.
func (self *ServerTestSuite) TestUploadBuffer() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.TransferWellKnownFlowId,
			FileBuffer: &actions_proto.FileBuffer{
				Pathspec: &actions_proto.PathSpec{
					Path:     "/tmp/foobar",
					Accessor: "file",
				},
				Offset: 0,
				Data:   []byte("hello world"),
				Size:   11,
				Eof:    true,
			},
		})
	assert.NoError(self.T(), err)

	runner.Close(self.Ctx)

	flow_path_manager := paths.NewFlowPathManager(self.client_id, flow_id)
	self.RequiredFilestoreContains(
		flow_path_manager.GetUploadsFile(
			"file", "/tmp/foobar", []string{"tmp", "foobar"}).Path(),
		"hello world")

	self.RequiredFilestoreContains(
		flow_path_manager.UploadMetadata(), flow_id)
}

// Test VQLResponse are written correctly.
func (self *ServerTestSuite) TestVQLResponse() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns: []string{"ClientId", "Column1"},
				JSONLResponse: fmt.Sprintf(
					"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id),
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Info/BasicInformation",
				},
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	flow_path_manager := artifacts.NewArtifactPathManagerWithMode(
		self.ConfigObj, self.client_id, flow_id,
		"Generic.Client.Info/BasicInformation",
		artifact_modes.MODE_CLIENT)

	self.RequiredFilestoreContains(flow_path_manager.Path(), self.client_id)
}

// Test Invalid VQLResponse.
func (self *ServerTestSuite) TestVQLResponseInvalid() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns: []string{"ClientId", "Column1"},
				JSONLResponse: fmt.Sprintf(
					"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id),
				Query: &actions_proto.VQLRequest{
					Name: "some invalid [artifact] name",
				},
			},
		})
	assert.Error(self.T(), err)
	assert.ErrorContains(self.T(), err, "Invalid artifact name")
}

// Test VQLResponse are written correctly.
func (self *ServerTestSuite) TestCompressedVQLResponse() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	jsonl_response := fmt.Sprintf(
		"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id)

	compressed_jsonl, err := utils.Compress([]byte(jsonl_response))
	assert.NoError(self.T(), err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns:                []string{"ClientId", "Column1"},
				CompressedJsonResponse: compressed_jsonl,
				UncompressedSize:       uint64(len(jsonl_response)),
				TotalRows:              1,
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Info",
				},
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	flow_path_manager := artifacts.NewArtifactPathManagerWithMode(
		self.ConfigObj, self.client_id, flow_id, "Generic.Client.Info",
		artifact_modes.MODE_CLIENT)

	self.RequiredFilestoreContains(flow_path_manager.Path(), self.client_id)
}

// Test VQLResponse are written correctly.
func (self *ServerTestSuite) TestInvalidCompressedVQLResponse() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	jsonl_response := fmt.Sprintf(
		"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id)

	compressed_jsonl, err := utils.Compress([]byte(jsonl_response))
	assert.NoError(self.T(), err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns:                []string{"ClientId", "Column1"},
				CompressedJsonResponse: compressed_jsonl,
				UncompressedSize:       0xFFF,
				TotalRows:              1,
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Info",
				},
				ByteOffset: 0xFFFFFFFFFFFFFF00,
			},
		})

	// Rejects unreasonably large ByteOffset.
	assert.Error(self.T(), err)
	assert.ErrorContains(self.T(), err, "MemoryError")
	runner.Close(self.Ctx)
}

// Test VQLResponse are written correctly.
func (self *ServerTestSuite) TestInvalidVQLResponse() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	jsonl_response := fmt.Sprintf(
		"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id)

	compressed_jsonl, err := utils.Compress([]byte(jsonl_response))
	assert.NoError(self.T(), err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns:                []string{"ClientId", "Column1"},
				CompressedJsonResponse: compressed_jsonl,
				UncompressedSize:       uint64(len(jsonl_response)),

				// Set a ridiculous number of rows.
				TotalRows: 100000000,
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Info",
				},
			},
		})

	// Should be rejected
	assert.Error(self.T(), err)
	assert.True(self.T(), errors.Is(err, utils.MemoryError))
	runner.Close(self.Ctx)
}

// Test that VQLResponse can only be written to client artifacts
func (self *ServerTestSuite) TestVQLResponseInvalidArtifactType() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	err = runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			VQLResponse: &actions_proto.VQLResponse{
				Columns: []string{"ClientId", "Column1"},
				JSONLResponse: fmt.Sprintf(
					"{\"ClientId\": \"%s\", \"Column1\": \"Foo\"}\n", self.client_id),
				Query: &actions_proto.VQLRequest{
					Name: "Generic.Client.Stats",
				},
			},
		})
	assert.NoError(self.T(), err)
	runner.Close(self.Ctx)

	// Event though Generic.Client.Stats is normally a CLIENT_EVENT
	// artifact, because responses were sent through the VQLResponse
	// mechanism, the server will write it as a client artifact.
	file_store_factory := test_utils.GetMemoryFileStore(self.T(), self.ConfigObj)
	value, _ := file_store_factory.Get(
		"/clients/" + self.client_id + "/artifacts/Generic.Client.Stats/" + flow_id + ".json")

	assert.Contains(self.T(), string(value), "Column1")
}

// When VQLResponse messages are retransmitted we need to detect and
// remove them.
func (self *ServerTestSuite) TestVQLResponseRetransmission() {
	t := self.T()

	closer := utils.SetFlowIdForTests("F.1234")
	defer closer()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)

	msg := &crypto_proto.VeloMessage{
		Source:    self.client_id,
		SessionId: flow_id,
		RequestId: constants.ProcessVQLResponses,
		VQLResponse: &actions_proto.VQLResponse{
			Columns:       []string{"Row"},
			JSONLResponse: "{\"Row\": 1}\n",
			Query: &actions_proto.VQLRequest{
				Name: "Generic.Client.Info",
			},
			// The first row in this result set.
			TotalRows:     1,
			QueryStartRow: 0,
			Part:          0,
		},
	}

	// First message is ok.
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx, msg))

	// Retransmit the first message 10 times - each will be rejected
	for i := 0; i < 10; i++ {
		err := runner.ProcessSingleMessage(self.Ctx, msg)
		assert.ErrorContains(self.T(), err, "RetransmissionError")
	}

	msg = &crypto_proto.VeloMessage{
		Source:    self.client_id,
		SessionId: flow_id,
		RequestId: constants.ProcessVQLResponses,
		VQLResponse: &actions_proto.VQLResponse{
			Columns:       []string{"Row"},
			JSONLResponse: "{\"Row\": 2}\n",
			Query: &actions_proto.VQLRequest{
				Name: "Generic.Client.Info",
			},
			// The first row in this result set.
			TotalRows:     1,
			QueryStartRow: 1,
			Part:          1,
		},
	}

	// First message is ok.
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx, msg))

	// Retransmit the second message 10 times - each will be rejected
	for i := 0; i < 10; i++ {
		assert.ErrorContains(self.T(),
			runner.ProcessSingleMessage(self.Ctx, msg),
			"RetransmissionError")
	}

	runner.Close(self.Ctx)

	file_store_factory := test_utils.GetMemoryFileStore(self.T(), self.ConfigObj)
	value, _ := file_store_factory.Get(
		"/clients/" + self.client_id + "/artifacts/Generic.Client.Info/F.1234.json")

	goldie.Assert(self.T(), "TestVQLResponseRetransmission", value)
}

// Errors from the client kill the flow.
func (self *ServerTestSuite) TestErrorMessage() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{
						Status:       crypto_proto.VeloStatus_GENERIC_ERROR,
						ErrorMessage: "Error generated.",
						Backtrace:    "I am a backtrace",
					},
				},
			},
		}))
	runner.Close(self.Ctx)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	details, err := launcher.GetFlowDetails(
		self.Ctx, self.ConfigObj, services.GetFlowOptions{},
		self.client_id, flow_id)
	require.NoError(t, err)

	require.Regexp(self.T(), regexp.MustCompile("Error generated"),
		details.Context.Status)

	require.Equal(self.T(), flows_proto.ArtifactCollectorContext_ERROR,
		details.Context.State)
}

// Successful status should terminate the flow.
func (self *ServerTestSuite) TestCompletions() {
	t := self.T()

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Emulate a response from this flow.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)

	// Generic.Client.Info sends two requests, send status for one
	// message is complete but the other is still running.
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{Status: crypto_proto.VeloStatus_OK, QueryId: 1},
					{Status: crypto_proto.VeloStatus_PROGRESS, QueryId: 2},
				},
			},
		}))
	defer runner.Close(self.Ctx)

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		details, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, flow_id)
		require.NoError(t, err)

		// Flow not complete yet - still an outstanding request.
		return flows_proto.ArtifactCollectorContext_IN_PROGRESS ==
			details.Context.State
	})

	// Now complete both queries
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{Status: crypto_proto.VeloStatus_OK, QueryId: 1},
					{Status: crypto_proto.VeloStatus_OK, QueryId: 2},
				},
			},
		}))
	defer runner.Close(self.Ctx)

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// Flow should be complete now that second response arrived.
		details, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, flow_id)
		require.NoError(t, err)

		return flows_proto.ArtifactCollectorContext_FINISHED ==
			details.Context.State
	})
}

// Test flow cancellation
func (self *ServerTestSuite) TestCancellation() {
	ctrl := gomock.NewController(self.T())
	defer ctrl.Finish()

	t := self.T()

	db, err := datastore.GetDB(self.ConfigObj)
	require.NoError(t, err)

	// Schedule a flow in the database.
	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// One task is scheduled for the client.
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		tasks, err := client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		assert.NoError(t, err)

		// Generic.Client.Info has two source preconditions in parallel
		return len(tasks) == 1 &&
			len(tasks[0].FlowRequest.VQLClientActions) == 2
	})

	// Cancelling the flow will notify the client immediately.
	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(t, err)

	response, err := launcher.CancelFlow(self.Ctx,
		self.ConfigObj, self.client_id, flow_id, "username")
	require.NoError(t, err)
	require.Equal(t, response.FlowId, flow_id)

	// Cancelling a flow simply schedules a cancel message for the
	// client and removes all pending tasks.
	var tasks []*crypto_proto.VeloMessage
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		tasks, err = client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		assert.NoError(t, err)
		return len(tasks) == 1
	})

	// Client will cancel all in flight queries from this session
	// id.
	require.Equal(t, tasks[0].SessionId, flow_id)
	require.NotNil(t, tasks[0].Cancel)

	// The flow must be marked as cancelled with an error.
	collection_context := &flows_proto.ArtifactCollectorContext{}
	path_manager := paths.NewFlowPathManager(self.client_id, flow_id)
	err = db.GetSubject(self.ConfigObj, path_manager.Path(), collection_context)
	require.NoError(t, err)

	require.Regexp(t, regexp.MustCompile("Cancelled by username"),
		collection_context.Status)

	require.Equal(self.T(), flows_proto.ArtifactCollectorContext_ERROR,
		collection_context.State)
}

// reportStats sends a client status for the flow, as the client
// would, and waits until the server reports the wanted state.
func (self *ServerTestSuite) reportStats(flow_id string,
	want flows_proto.ArtifactCollectorContext_State,
	stats ...*crypto_proto.VeloStatus) {
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	defer runner.Close(self.Ctx)

	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{QueryStatus: stats},
		}))

	launcher, err := services.GetLauncher(self.ConfigObj)
	require.NoError(self.T(), err)
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		details, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			self.client_id, flow_id)
		require.NoError(self.T(), err)
		return details.Context.State == want
	})
}

// cancelAndCheck cancels the flow and checks that the client is
// still sent a cancel message for it; it returns the flow's details
// afterwards.
func (self *ServerTestSuite) cancelAndCheck(flow_id string) *api_proto.FlowDetails {
	t := self.T()
	launcher, err := services.GetLauncher(self.ConfigObj)
	require.NoError(t, err)

	response, err := launcher.CancelFlow(self.Ctx,
		self.ConfigObj, self.client_id, flow_id, "username")
	require.NoError(t, err)
	require.Equal(t, flow_id, response.FlowId)

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	require.NoError(t, err)
	vtesting.WaitUntil(time.Second, t, func() bool {
		tasks, err := client_info_manager.PeekClientTasks(self.Ctx, self.client_id)
		require.NoError(t, err)
		return len(tasks) == 1 && tasks[0].SessionId == flow_id &&
			tasks[0].Cancel != nil
	})

	details, err := launcher.GetFlowDetails(
		self.Ctx, self.ConfigObj, services.GetFlowOptions{},
		self.client_id, flow_id)
	require.NoError(t, err)
	return details
}

// Cancelling a flow that has finished must not turn its complete
// result into an error. This is also what happens when the client
// finishes the flow just before the cancel arrives: the state is
// worked out from the client's latest stats, so the flow already
// reads as finished.
func (self *ServerTestSuite) TestCancellingAFinishedFlowKeepsItsResult() {
	flow_id, err := self.createArtifactCollection()
	require.NoError(self.T(), err)

	self.reportStats(flow_id, flows_proto.ArtifactCollectorContext_FINISHED,
		&crypto_proto.VeloStatus{Status: crypto_proto.VeloStatus_OK, QueryId: 1},
		&crypto_proto.VeloStatus{Status: crypto_proto.VeloStatus_OK, QueryId: 2})

	details := self.cancelAndCheck(flow_id)
	assert.Equal(self.T(), flows_proto.ArtifactCollectorContext_FINISHED,
		details.Context.State)
	assert.NotContains(self.T(), details.Context.Status, "Cancelled")
}

// A flow is marked as an error as soon as one query fails, while its
// other queries may still be running on the client. Cancelling it
// must still work: it is marked cancelled, and the client is told to
// stop the rest.
func (self *ServerTestSuite) TestCancellingAPartlyFailedFlow() {
	flow_id, err := self.createArtifactCollection()
	require.NoError(self.T(), err)

	// If the flow still has some flows outstanding, then we mark it
	// as cancelled because the cancellation applies to the other
	// queries.
	self.reportStats(flow_id, flows_proto.ArtifactCollectorContext_ERROR,
		&crypto_proto.VeloStatus{Status: crypto_proto.VeloStatus_GENERIC_ERROR,
			ErrorMessage: "Error generated", QueryId: 1},
		&crypto_proto.VeloStatus{Status: crypto_proto.VeloStatus_PROGRESS, QueryId: 2})

	details := self.cancelAndCheck(flow_id)
	assert.Equal(self.T(), flows_proto.ArtifactCollectorContext_ERROR,
		details.Context.State)
	assert.Equal(self.T(), "Cancelled by username: Error generated",
		details.Context.Status)

	// Cancelling again does not modify the status
	details = self.cancelAndCheck(flow_id)
	assert.Equal(self.T(), flows_proto.ArtifactCollectorContext_ERROR,
		details.Context.State)
	assert.Equal(self.T(), "Cancelled by username: Error generated",
		details.Context.Status)

	// Clear any outstanding tasks for the client.
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	_, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// Create a second flow but this time it is complete - all queries
	// have a final result (ERROR and OK)
	flow_id2, err := self.createArtifactCollection()
	require.NoError(self.T(), err)

	// If the flow is complete, then cancelling it has no effect -
	// although a cancel message is still sent.
	self.reportStats(flow_id2, flows_proto.ArtifactCollectorContext_ERROR,
		&crypto_proto.VeloStatus{
			Status:       crypto_proto.VeloStatus_GENERIC_ERROR,
			ErrorMessage: "Error generated", QueryId: 1},
		&crypto_proto.VeloStatus{
			Status: crypto_proto.VeloStatus_OK, QueryId: 2})

	// The original error is unchanged
	details = self.cancelAndCheck(flow_id2)
	assert.Equal(self.T(), flows_proto.ArtifactCollectorContext_ERROR,
		details.Context.State)
	assert.Equal(self.T(), "Error generated", details.Context.Status)
}

// Test an unknown flow. What happens when the server receives a
// message to an unknown flow.

// This message is received in response to the in flight keep
// alive. If the client crashes, the server will send a status request
// for the in flight flow. But the client does not know about this
// flow id. The server will terminate the flow.
func (self *ServerTestSuite) TestUnknownFlow() {
	t := self.T()

	closer := utils.SetFlowIdForTests("F.SomeFlow")
	defer closer()

	// Create a new collection flow
	flow_id, err := self.createArtifactCollection()
	require.NoError(self.T(), err)
	assert.Equal(self.T(), "F.SomeFlow", flow_id)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(t, err)

	collection_context, err := launcher.GetFlowDetails(self.Ctx, self.ConfigObj,
		services.GetFlowOptions{}, self.client_id, flow_id)
	assert.NoError(t, err)

	assert.Equal(self.T(), collection_context.Context.State,
		flows_proto.ArtifactCollectorContext_RUNNING)

	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	defer runner.Close(self.Ctx)

	// Send a message to a random non-existent flow from client.
	assert.NoError(t, runner.ProcessSingleMessage(
		self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{
						Status:       crypto_proto.VeloStatus_UNKNOWN_FLOW,
						ErrorMessage: "Unknown flow",
					},
				},
			},
		}))

	collection_context, err = launcher.GetFlowDetails(self.Ctx, self.ConfigObj,
		services.GetFlowOptions{}, self.client_id, flow_id)
	assert.NoError(t, err)

	assert.Equal(self.T(), collection_context.Context.State,
		flows_proto.ArtifactCollectorContext_ERROR)

	assert.Equal(self.T(), collection_context.Context.Status,
		"Unknown flow")

	assert.Equal(self.T(), len(collection_context.Context.QueryStats), 1)
}

func (self *ServerTestSuite) TestFlowCompletionWaitsForFinalStatsWrite() {
	t := self.T()

	flow_id, err := self.createArtifactCollection()
	require.NoError(t, err)

	// Drain task so flow becomes in flight
	client_info_manager, err := services.GetClientInfoManager(
		self.ConfigObj)
	require.NoError(t, err)

	tasks, err := client_info_manager.GetClientTasks(
		self.Ctx, self.client_id)
	require.NoError(t, err)
	require.NotEmpty(t, tasks)

	vtesting.WaitUntil(time.Second, t, func() bool {
		client_record, err := client_info_manager.Get(
			self.Ctx, self.client_id)
		assert.NoError(t, err)
		if err != nil {
			return false
		}

		_, pres := client_record.InFlightFlows[flow_id]
		return pres
	})

	// Watch for completion event associated with the flow
	completions := ordereddict.NewDict()
	err = journal.WatchQueueWithCB(self.Ctx, self.ConfigObj, self.Wg,
		artifacts.FLOW_COMPLETION, "",
		func(ctx context.Context, config_obj *config_proto.Config,
			row *ordereddict.Dict) error {
			completed_flow_id, _ := row.GetString("FlowId")
			if completed_flow_id == flow_id {
				key := fmt.Sprintf("%d", completions.Len())
				completions.Set(key, row)
			}
			return nil
		})
	require.NoError(t, err)

	// Delay final stats write
	old_db, err := datastore.GetDB(self.ConfigObj)
	require.NoError(t, err)

	blocked_db := &blockingDataStore{
		DataStore: old_db,
		blocked_path: paths.NewFlowPathManager(
			self.client_id, flow_id).Stats().AsClientPath(),
		write_started:  make(chan struct{}),
		write_done:     make(chan struct{}),
		continue_write: make(chan struct{}),
	}

	datastore.OverrideDatastoreImplementation(blocked_db)
	defer datastore.OverrideDatastoreImplementation(old_db)

	var release_once sync.Once
	release := func() {
		release_once.Do(func() {
			close(blocked_db.continue_write)
		})
	}

	// Release and drain blocked write before suite teardown
	defer func() {
		release()

		select {
		case <-blocked_db.write_started:
			select {
			case <-blocked_db.write_done:
			case <-time.After(5 * time.Second):
			}
		default:
		}
	}()

	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	require.NoError(t, runner.ProcessSingleMessage(
		self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{
						Status: crypto_proto.VeloStatus_OK,
						NamesWithResponse: []string{
							"BasicInformation",
						},
					},
				},
				FlowComplete: true,
			},
		}))
	runner.Close(self.Ctx)

	select {
	case <-blocked_db.write_started:
	default:
		t.Fatal("final stats write never reached the datastore")
	}

	// Completion should be blocked until stats write is complete
	time.Sleep(time.Second / 2)
	require.Equal(t, 0, completions.Len())

	release()
	vtesting.WaitUntil(5*time.Second, t, func() bool {
		return completions.Len() == 1
	})
	require.Equal(t, 1, completions.Len())

	// Downstream consumers should be able to read the final stats
	stored_stats := &flows_proto.ArtifactCollectorContext{}
	err = old_db.GetSubject(
		self.ConfigObj,
		paths.NewFlowPathManager(self.client_id, flow_id).Stats(),
		stored_stats)
	require.NoError(t, err)
	require.Len(t, stored_stats.QueryStats, 1)
	require.Equal(t,
		[]string{"BasicInformation"},
		stored_stats.QueryStats[0].NamesWithResponse)
}

// Test an unknown flow. What happens when the server receives a
// message to an unknown flow.
func (self *ServerTestSuite) TestMultipleFlowComplete() {
	time_origin := int64(100)

	closer := utils.MockTime(utils.NewMockClock(time.Unix(time_origin, 0)))
	defer closer()

	completions := ordereddict.NewDict()

	err := journal.WatchQueueWithCB(self.Ctx, self.ConfigObj, self.Wg,
		artifacts.FLOW_COMPLETION, "",
		func(ctx context.Context, config_obj *config_proto.Config,
			row *ordereddict.Dict) error {
			key := fmt.Sprintf("%d", completions.Len())
			completions.Set(key, row)
			return nil
		})
	assert.NoError(self.T(), err)

	flow_id, err := self.createArtifactCollection()
	require.NoError(self.T(), err)

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Now draine some messages to the client - this will trigger the
	// flow to be in flight.
	tasks, err := client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(tasks) > 0)

	// Check the client record
	client_record, err := client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// Make sure the flow is now in flight.
	_, pres := client_record.InFlightFlows[flow_id]
	assert.True(self.T(), pres)

	// Emulate a response from the flow - This flow is completed.
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
		&crypto_proto.VeloMessage{
			Source:    self.client_id,
			SessionId: flow_id,
			RequestId: constants.ProcessVQLResponses,
			FlowStats: &crypto_proto.FlowStats{
				QueryStatus: []*crypto_proto.VeloStatus{
					{
						Status: crypto_proto.VeloStatus_OK,
					},
				},
				FlowComplete: true,
			},
		}))
	runner.Close(self.Ctx)

	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		return completions.Len() > 0
	})

	// Now send more responses to this flow. For example, if the
	// client crashed. This should not send a second Completions
	// event!
	for i := 0; i < 10; i++ {
		runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
		assert.NoError(self.T(), runner.ProcessSingleMessage(self.Ctx,
			&crypto_proto.VeloMessage{
				Source:    self.client_id,
				SessionId: flow_id,
				RequestId: constants.STATS_SINK,
				FlowStats: &crypto_proto.FlowStats{
					FlowComplete: true,
					QueryStatus: []*crypto_proto.VeloStatus{
						{
							Status:       crypto_proto.VeloStatus_GENERIC_ERROR,
							ErrorMessage: "Flow not known - maybe the client crashed?",
						},
					},
				},
			}))
		runner.Close(self.Ctx)
	}
	time.Sleep(time.Second / 2)

	// No more completion events are sent.
	if completions.Len() != 1 {
		json.Dump(completions)
	}
	assert.Equal(self.T(), completions.Len(), 1)
}

func getFlowRequests(messages []*crypto_proto.VeloMessage) (res []*crypto_proto.VeloMessage) {
	for _, m := range messages {
		if m.FlowRequest != nil {
			res = append(res, m)
		}
	}
	return res
}

func TestServerTestSuite(t *testing.T) {
	suite.Run(t, new(ServerTestSuite))
}
