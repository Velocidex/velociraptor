package client_info_test

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Velocidex/ordereddict"
	"google.golang.org/protobuf/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	"www.velocidex.com/golang/velociraptor/flows"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/client_info"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func (self *ClientInfoTestSuite) TestQueueMessages() {
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	message1 := &crypto_proto.VeloMessage{
		Source:    constants.VELOCIRAPTOR_SERVER_CLIENT_ID,
		SessionId: "1"}
	err = client_info_manager.QueueMessageForClient(
		context.Background(),
		self.client_id, message1,
		services.NOTIFY_CLIENT, utils.BackgroundWriter)
	assert.NoError(self.T(), err)

	manager := client_info_manager.(*client_info.ClientInfoManager)

	// Wait here until the tasks is visible.
	vtesting.WaitUntil(2*time.Second, self.T(), func() bool {
		tasks, err := manager.PeekClientTasks(context.Background(), self.client_id)
		assert.NoError(self.T(), err)
		return len(tasks) == 1 && proto.Equal(tasks[0], message1)
	})

	// We did not lease, so the tasks are not removed, but this
	// time we will lease.
	tasks, err := manager.GetClientTasks(context.Background(), self.client_id)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), len(tasks), 1)

	// No tasks available.
	tasks, err = manager.PeekClientTasks(context.Background(), self.client_id)
	assert.NoError(self.T(), err)
	assert.Equal(self.T(), len(tasks), 0)
}

func (self *ClientInfoTestSuite) TestFastQueueMessages() {
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	written := []*crypto_proto.VeloMessage{}

	for i := 0; i < 10; i++ {
		message := &crypto_proto.VeloMessage{
			Source:    constants.VELOCIRAPTOR_SERVER_CLIENT_ID,
			SessionId: fmt.Sprintf("%d", i)}
		err := client_info_manager.QueueMessageForClient(
			context.Background(),
			self.client_id, message,
			services.NOTIFY_CLIENT, utils.BackgroundWriter)
		assert.NoError(self.T(), err)

		written = append(written, message)
	}

	// Wait until all messages are visible
	vtesting.WaitUntilWithError(2*time.Second, self.T(), func() bool {
		tasks, err := client_info_manager.PeekClientTasks(
			context.Background(), self.client_id)
		assert.NoError(self.T(), err)
		return len(tasks) == 10
	}, func() string {
		tasks, err := client_info_manager.PeekClientTasks(
			context.Background(), self.client_id)
		assert.NoError(self.T(), err)
		return fmt.Sprintf("Len tasks: %v", len(tasks))
	})

	tasks, err := client_info_manager.GetClientTasks(
		context.Background(), self.client_id)
	assert.NoError(self.T(), err)

	// Does not have to return in sorted form.
	sort.Slice(tasks, func(i, j int) bool {
		return tasks[i].SessionId < tasks[j].SessionId
	})

	for i := 0; i < 10; i++ {
		assert.True(self.T(), proto.Equal(tasks[i], written[i]))
	}
}

func (self *ClientInfoTestSuite) TestInFlightMessages() {
	closer := utils.MockTime(utils.NewMockClock(time.Unix(10, 0)))
	defer closer()

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	var flow_ids []string
	acl_manager := acl_managers.NullACLManager{}
	manager, _ := services.GetRepositoryManager(self.ConfigObj)
	repository, _ := manager.GetGlobalRepository(self.ConfigObj)

	for i := 0; i < 10; i++ {
		closer := utils.SetFlowIdForTests(fmt.Sprintf("F.%d", i))

		flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx,
			self.ConfigObj, acl_manager,
			repository, &flows_proto.ArtifactCollectorArgs{
				Creator:   "admin",
				ClientId:  self.client_id,
				Artifacts: []string{"Client.Test"},
			}, utils.SyncCompleter)
		assert.NoError(self.T(), err)

		flow_ids = append(flow_ids, flow_id)

		closer()
	}

	_ = flow_ids

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	tasks, err := client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// 4 tasks are queued
	assert.Equal(self.T(), len(tasks), 4)

	tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// Tasks are still in flight, so we can not get any new tasks yet.
	assert.Equal(self.T(), len(tasks), 0)

	client_info, err := client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// Should contain only 4 flow ids in the in_flight_flows set.
	golden := ordereddict.NewDict().
		Set("InFlightFlows", client_info)

	// Pass some time
	closer = utils.MockTime(utils.NewMockClock(time.Unix(100, 0)))
	defer closer()

	// Tasks are still in flight, so we do not send any flows, instead
	// we send a task status request to see how those other tasks are
	// going.
	tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	sort.Strings(tasks[0].FlowStatsRequest.FlowId)

	assert.Equal(self.T(), len(tasks), 1)

	// Should contains a status check request for all in-flight flows.
	golden.Set("StatusChecks", tasks)

	// Now complete the flows
	runner := flows.NewFlowRunner(self.Ctx, self.ConfigObj)
	for flow_id := range client_info.InFlightFlows {
		runner.ProcessSingleMessage(self.Ctx,
			&crypto_proto.VeloMessage{
				Source:    self.client_id,
				SessionId: flow_id,
				FlowStats: &crypto_proto.FlowStats{
					FlowComplete: true,
					QueryStatus: []*crypto_proto.VeloStatus{{
						Status: crypto_proto.VeloStatus_OK,
					}},
				}})
	}
	runner.Close(self.Ctx)

	vtesting.WaitUntil(2*time.Second, self.T(), func() bool {
		client_info, err = client_info_manager.Get(self.Ctx, self.client_id)
		assert.NoError(self.T(), err)
		return len(client_info.InFlightFlows) == 0
	})

	// Completing the flows removes the flows from the in flight set.
	assert.Equal(self.T(), len(client_info.InFlightFlows), 0)

	// Should contain no in flight flows but still contain the
	// has_tasks flag.
	golden.Set("AfterCompletion", client_info)

	// Now read some more tasks
	tasks, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	// Should contain
	assert.Equal(self.T(), len(tasks), 4)

	client_info, err = client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	golden.Set("SecondSetOfTasks", client_info)

	goldie.Assert(self.T(), "TestInFlightMessages", self.cleanFixture(
		json.MustMarshalIndent(golden)))
}

// GetClientTasks() marks the flows it hands out as in flight, then
// announces them on Server.Internal.ClientScheduled for the other
// nodes. The announcement is processed asynchronously, and the node
// that sent it receives it too. If a flow completed before then,
// applying our own announcement used to add the completed flow back,
// and it stayed in flight.
func (self *ClientInfoTestSuite) TestOwnInFlightAnnouncementIsIgnored() {
	closer := utils.MockTime(utils.NewMockClock(time.Unix(10, 0)))
	defer closer()

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	manager, _ := services.GetRepositoryManager(self.ConfigObj)
	repository, _ := manager.GetGlobalRepository(self.ConfigObj)

	flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx,
		self.ConfigObj, acl_managers.NullACLManager{},
		repository, &flows_proto.ArtifactCollectorArgs{
			Creator:   "admin",
			ClientId:  self.client_id,
			Artifacts: []string{"Client.Test"},
		}, utils.SyncCompleter)
	assert.NoError(self.T(), err)

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Capture the announcement GetClientTasks() sends.
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(self.T(), err)

	announcements, cancel := journal.Watch(self.Ctx,
		artifacts.CLIENT_INFO_SCHEDULED, "TestOwnInFlightAnnouncement")
	defer cancel()

	_, err = client_info_manager.GetClientTasks(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)

	record, err := client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	_, pres := record.InFlightFlows[flow_id]
	assert.True(self.T(), pres, "flow should be in flight")

	var announcement *ordereddict.Dict
	select {
	case announcement = <-announcements:
	case <-time.After(5 * time.Second):
		self.T().Fatalf("GetClientTasks() sent no in-flight announcement")
	}

	// The flow completes before the announcement is processed.
	client_info_service := client_info_manager.(*client_info.ClientInfoManager)
	assert.NoError(self.T(), client_info_service.ProcessFlowCompletion(
		self.Ctx, self.ConfigObj, ordereddict.NewDict().
			Set("ClientId", self.client_id).
			Set("FlowId", flow_id)))

	assert.NoError(self.T(), client_info_service.ProcessInFlightNotifications(
		self.Ctx, self.ConfigObj, announcement))

	// The completed flow must not be back in flight.
	record, err = client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	_, pres = record.InFlightFlows[flow_id]
	assert.False(self.T(), pres, "completed flow is back in flight")

	// Announcements from other nodes are still applied.
	assert.NoError(self.T(), client_info_service.ProcessInFlightNotifications(
		self.Ctx, self.ConfigObj, ordereddict.NewDict().
			Set("ClientId", self.client_id).
			Set("InFlight", []string{flow_id}).
			Set("From", int64(1))))

	record, err = client_info_manager.Get(self.Ctx, self.client_id)
	assert.NoError(self.T(), err)
	_, pres = record.InFlightFlows[flow_id]
	assert.True(self.T(), pres, "another node's announcement was not applied")
}
