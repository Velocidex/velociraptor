package hunt_manager_test

import (
	"context"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/hunt_dispatcher"
	"www.velocidex.com/golang/velociraptor/services/hunt_manager"
	"www.velocidex.com/golang/velociraptor/services/launcher"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting"

	_ "www.velocidex.com/golang/velociraptor/result_sets/timed"
)

const (
	FORCE_REFRESH = hunt_dispatcher.FORCE_REFRESH
)

type HuntTestSuite struct {
	test_utils.TestSuite

	client_id       string
	hunt_id         string
	expected        *flows_proto.ArtifactCollectorArgs
	storage_manager launcher.FlowStorageManager
}

func (self *HuntTestSuite) SetupTest() {
	self.ConfigObj = self.TestSuite.LoadConfig()
	self.ConfigObj.Services.FrontendServer = true
	self.ConfigObj.Services.HuntDispatcher = true
	self.ConfigObj.Services.HuntManager = true
	self.ConfigObj.Defaults.IndexedClientMetadata = []string{"department"}

	//hunt_dispatcher.DEBUG = true

	self.TestSuite.SetupTest()

	self.hunt_id += "A"
	self.expected.Creator = self.hunt_id
	self.expected.FlowId = utils.CreateFlowIdFromHuntId(self.hunt_id)

	// Write a client record.
	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: self.client_id,
		}})
	assert.NoError(self.T(), err)
}

func (self *HuntTestSuite) TestHuntManager() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		Creator:      "User",
		StartRequest: self.expected,
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))
	assert.NoError(t, err)

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id := hunt_obj.StartRequest.FlowId
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// The hunt index is updated.
		err = indexer.CheckSimpleIndex(self.ConfigObj, paths.HUNT_INDEX,
			self.client_id, []string{hunt_obj.HuntId})
		if err != nil {
			return false
		}
		_, err = self.storage_manager.LoadCollectionContext(self.Ctx,
			self.ConfigObj, self.client_id, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})

	// Check that a flow was launched.
	collection_context, err := self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.NoError(t, err)
	assert.Equal(t, collection_context.Request.Artifacts, self.expected.Artifacts)
}

func (self *HuntTestSuite) TestHuntWithLabelClientNoLabel() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Labels: &api_proto.HuntLabelCondition{
				Label: []string{"MyLabel"},
			},
		},
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	hunt_dispatcher.Refresh(self.Ctx, self.ConfigObj, FORCE_REFRESH)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Fqdn", "MyHost"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))
	assert.NoError(t, err)

	time.Sleep(time.Second)

	// No flow should be launched.
	flow_id := hunt_obj.StartRequest.FlowId
	_, err = self.storage_manager.LoadCollectionContext(self.Ctx,
		self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.Error(t, err)

	// Now add the label to the client. The hunt will now be
	// scheduled automatically.
	labeler := services.GetLabeler(self.ConfigObj)
	err = labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "MyLabel")
	assert.NoError(t, err)

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// The hunt index is updated since we now run on it.
		err := indexer.CheckSimpleIndex(self.ConfigObj, paths.HUNT_INDEX,
			self.client_id, []string{hunt_obj.HuntId})
		return err == nil
	})

	// The flow is now created.
	_, err = self.storage_manager.LoadCollectionContext(self.Ctx,
		self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.NoError(t, err)
}

func (self *HuntTestSuite) TestHuntWithLabelClientHasLabelDifferentCase() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Labels: &api_proto.HuntLabelCondition{
				Label: []string{"LABEL"}, // Upper case condition
			},
		},
	}

	labeler := services.GetLabeler(self.ConfigObj)
	err := labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "lAbEl")
	assert.NoError(t, err)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	flow_id := hunt_obj.StartRequest.FlowId

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Fqdn", "MyHost"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))
	assert.NoError(t, err)

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// The hunt index is updated since we have seen this client
		// already (even if we decided not to launch on it).
		err = indexer.CheckSimpleIndex(self.ConfigObj, paths.HUNT_INDEX,
			self.client_id, []string{hunt_obj.HuntId})
		if err != nil {
			return false
		}
		_, err := self.storage_manager.LoadCollectionContext(self.Ctx,
			self.ConfigObj, self.client_id, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})

	collection_context, err := self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.Equal(t, collection_context.Request.Artifacts, self.expected.Artifacts)
}

func (self *HuntTestSuite) TestHuntWithOverride() {
	t := self.T()

	// Hunt is paused so normally will not receive any clients.
	hunt_obj := &api_proto.Hunt{
		Creator:      "User",
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		State:        api_proto.Hunt_PAUSED,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Override", true),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))
	assert.NoError(t, err)

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id := hunt_obj.StartRequest.FlowId

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// The hunt index is updated since we have seen this client
		// already (even if we decided not to launch on it).
		err = indexer.CheckSimpleIndex(self.ConfigObj, paths.HUNT_INDEX,
			self.client_id, []string{hunt_obj.HuntId})
		if err != nil {
			return false
		}

		_, err := self.storage_manager.LoadCollectionContext(self.Ctx,
			self.ConfigObj, self.client_id, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})

	collection_context, err := self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.NoError(t, err)
	assert.Equal(t, collection_context.Request.Artifacts, self.expected.Artifacts)
}

func (self *HuntTestSuite) TestHuntWithLabelClientHasLabel() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Labels: &api_proto.HuntLabelCondition{
				Label: []string{"MyLabel"},
			},
		},
	}

	labeler := services.GetLabeler(self.ConfigObj)
	err := labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "MyLabel")
	assert.NoError(t, err)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Fqdn", "MyHost"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))
	assert.NoError(t, err)

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(t, err)

	flow_id := hunt_obj.StartRequest.FlowId
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// The hunt index is updated since we have seen this client
		// already (even if we decided not to launch on it).
		err = indexer.CheckSimpleIndex(self.ConfigObj, paths.HUNT_INDEX,
			self.client_id, []string{hunt_obj.HuntId})
		if err != nil {
			return false
		}

		_, err := self.storage_manager.LoadCollectionContext(
			self.Ctx, self.ConfigObj, self.client_id, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})

	collection_context, err := self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.NoError(t, err)
	assert.Equal(t, collection_context.Request.Artifacts, self.expected.Artifacts)
}

func (self *HuntTestSuite) TestHuntWithLabelClientHasExcludedLabel() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Labels: &api_proto.HuntLabelCondition{
				Label: []string{"MyLabel"},
			},
			// Exclude all clients belonging to this label.
			ExcludedLabels: &api_proto.HuntLabelCondition{
				Label: []string{"DoNotRunHunts"},
			},
		},
	}

	flow_id := hunt_obj.StartRequest.FlowId

	labeler := services.GetLabeler(self.ConfigObj)
	err := labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "MyLabel")
	assert.NoError(t, err)

	// Also set the excluded label - this trumps an include label.
	err = labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "DoNotRunHunts")
	assert.NoError(t, err)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Fqdn", "MyHost"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))

	assert.NoError(t, err)

	time.Sleep(time.Second)

	// No flow should be launched.
	_, err = self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.Error(t, err)
}

func (self *HuntTestSuite) TestHuntWithLabelClientHasOnlyExcludedLabel() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			ExcludedLabels: &api_proto.HuntLabelCondition{
				Label: []string{"DoNotRunHunts"},
			},
		},
	}

	flow_id := hunt_obj.StartRequest.FlowId

	labeler := services.GetLabeler(self.ConfigObj)
	err := labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "MyLabel")
	assert.NoError(t, err)

	// Also set the excluded label - this trumps an include label.
	err = labeler.SetClientLabel(
		context.Background(), self.ConfigObj, self.client_id, "DoNotRunHunts")
	assert.NoError(t, err)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id).
			Set("Fqdn", "MyHost"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))

	assert.NoError(t, err)

	time.Sleep(time.Second)

	// No flow should be launched.
	_, err = self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, self.client_id, flow_id,
		services.GetFlowOptions{})
	assert.Error(t, err)
}

func (self *HuntTestSuite) TestHuntClientOSCondition() {
	t := self.T()

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Os: &api_proto.HuntOsCondition{
				Os: api_proto.HuntOsCondition_WINDOWS,
			},
		},
	}
	flow_id := hunt_obj.StartRequest.FlowId

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	// Create a windows and linux client
	client_id_1 := "C.12321"
	client_id_2 := "C.12322"

	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: client_id_1,
			System:   "windows",
		},
	})
	assert.NoError(t, err)

	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: client_id_2,
			System:   "linux",
		},
	})
	assert.NoError(t, err)

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Simulate a System.Hunt.Participation event
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	err = journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{
			ordereddict.NewDict().
				Set("HuntId", self.hunt_id).
				Set("ClientId", client_id_1).
				Set("Fqdn", "MyHost1"),
			ordereddict.NewDict().
				Set("HuntId", self.hunt_id).
				Set("ClientId", client_id_2).
				Set("Fqdn", "MyHost2"),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.hunt_id))

	assert.NoError(t, err)

	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		// Flow should be launched on client id because it is a Windows client.
		_, err = self.storage_manager.LoadCollectionContext(
			self.Ctx, self.ConfigObj, client_id_1, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})

	// No flow should be launched on client_id_2 because it is a Linux client.
	_, err = self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, client_id_2, flow_id,
		services.GetFlowOptions{})
	assert.Error(t, err)
}

// When interrogating for the first time, the initial client record
// has no OS populated so might not trigger an OS condition hunt. This
// test ensures that after interrogating the client gets another
// change to run the hunt.
func (self *HuntTestSuite) TestHuntClientOSConditionInterrogation() {
	t := self.T()

	// Create initial client with no OS set.
	self.client_id = "C.12326"

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: self.client_id,
		},
	})
	assert.NoError(t, err)

	// The hunt will launch the Generic.Client.Info on the client.
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Os: &api_proto.HuntOsCondition{
				Os: api_proto.HuntOsCondition_WINDOWS,
			},
		},
	}

	acl_manager := acl_managers.NullACLManager{}
	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	new_hunt, err := hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_manager, hunt_obj)
	assert.NoError(t, err)

	self.hunt_id = new_hunt.HuntId

	// Force the hunt manager to process a participation row
	err = hunt_manager.HuntManagerForTests.ProcessParticipationWithError(
		self.Ctx, self.ConfigObj,
		ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", self.client_id))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not match OS condition")

	// Write a new OS to it
	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: self.client_id,
			System:   "windows",
		},
	})
	assert.NoError(t, err)

	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(self.T(), err)

	assert.NoError(self.T(), journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("ClientId", self.client_id),
		},
		artifacts.INTERROGATION_QUEUE.
			WithSuperUser().WithFrom(self.client_id)))

	// Ensure the hunt is collected on the client.
	mdb := test_utils.GetMemoryDataStore(self.T(), self.ConfigObj)
	flow_id := hunt_obj.StartRequest.FlowId
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		task := &crypto_proto.VeloMessage{}
		path_manager := paths.NewFlowPathManager(self.client_id, flow_id)
		err := mdb.GetSubject(self.ConfigObj,
			path_manager.Task(), task)
		return err != nil
	})
}

// Sends a participation row straight to the hunt manager and returns
// the reason the client was rejected, if it was.
func (self *HuntTestSuite) participate(client_id string) error {
	return hunt_manager.HuntManagerForTests.ProcessParticipationWithError(
		self.Ctx, self.ConfigObj,
		ordereddict.NewDict().
			Set("HuntId", self.hunt_id).
			Set("ClientId", client_id))
}

func (self *HuntTestSuite) waitForFlow(client_id, flow_id string) {
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		_, err := self.storage_manager.LoadCollectionContext(
			self.Ctx, self.ConfigObj, client_id, flow_id,
			services.GetFlowOptions{})
		return err == nil
	})
}

// A hunt with an OS and a label condition only runs on clients that
// match both.
func (self *HuntTestSuite) TestHuntOSAndLabelCondition() {
	t := self.T()

	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Labels: &api_proto.HuntLabelCondition{
				Label: []string{"MyLabel"},
			},
			Os: &api_proto.HuntOsCondition{
				Os: api_proto.HuntOsCondition_WINDOWS,
			},
		},
	}
	flow_id := hunt_obj.StartRequest.FlowId

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	windows_with_label := "C.12331"
	linux_with_label := "C.12332"
	windows_no_label := "C.12333"

	for client_id, system := range map[string]string{
		windows_with_label: "windows",
		linux_with_label:   "linux",
		windows_no_label:   "windows",
	} {
		err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: client_id,
				System:   system,
			},
		})
		assert.NoError(t, err)
	}

	labeler := services.GetLabeler(self.ConfigObj)
	for _, client_id := range []string{windows_with_label, linux_with_label} {
		err = labeler.SetClientLabel(
			self.Ctx, self.ConfigObj, client_id, "MyLabel")
		assert.NoError(t, err)
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(t, err)

	err = self.participate(linux_with_label)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not match OS condition")

	err = self.participate(windows_no_label)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "hunt label does not match")

	// The label events above can also schedule this client, so only
	// check that the flow is there in the end.
	_ = self.participate(windows_with_label)
	self.waitForFlow(windows_with_label, flow_id)

	for _, client_id := range []string{linux_with_label, windows_no_label} {
		_, err = self.storage_manager.LoadCollectionContext(
			self.Ctx, self.ConfigObj, client_id, flow_id,
			services.GetFlowOptions{})
		assert.Error(t, err)
	}
}

func (self *HuntTestSuite) TestHuntHostnameCondition() {
	t := self.T()

	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			HostnameRegex: "^dc[0-9]+",
		},
	}
	flow_id := hunt_obj.StartRequest.FlowId

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	domain_controller := "C.12341"
	web_server := "C.12342"
	not_interrogated := "C.12343"

	for client_id, hostname := range map[string]string{
		domain_controller: "DC01",
		web_server:        "web01",
		not_interrogated:  "",
	} {
		err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: client_id,
				Hostname: hostname,
			},
		})
		assert.NoError(t, err)
	}

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(t, err)

	for _, client_id := range []string{web_server, not_interrogated} {
		err = self.participate(client_id)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "does not match hostname condition")
	}

	// The hostname is matched without regard to case.
	err = self.participate(domain_controller)
	assert.NoError(t, err)
	self.waitForFlow(domain_controller, flow_id)

	// The hunt manager checks the hunt again when the interrogation
	// reports a hostname.
	err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
		ClientInfo: &actions_proto.ClientInfo{
			ClientId: not_interrogated,
			Hostname: "dc02",
			Fqdn:     "dc02.example.com",
		},
	})
	assert.NoError(t, err)

	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(t, err)

	assert.NoError(t, journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("ClientId", not_interrogated),
		},
		artifacts.INTERROGATION_QUEUE.
			WithSuperUser().WithFrom(not_interrogated)))

	self.waitForFlow(not_interrogated, flow_id)

	_, err = self.storage_manager.LoadCollectionContext(
		self.Ctx, self.ConfigObj, web_server, flow_id,
		services.GetFlowOptions{})
	assert.Error(t, err)
}

func (self *HuntTestSuite) TestHuntMetadataCondition() {
	t := self.T()

	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
		Condition: &api_proto.HuntCondition{
			Metadata: []*api_proto.HuntMetadataCondition{{
				Key:   "department",
				Regex: "^finance$",
			}},
		},
	}
	flow_id := hunt_obj.StartRequest.FlowId

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	_, err = hunt_dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(t, err)

	// The client has no metadata yet.
	err = self.participate(self.client_id)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not match metadata condition")

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	err = client_info_manager.SetMetadata(self.Ctx, self.client_id,
		ordereddict.NewDict().Set("department", "Sales"), "admin")
	assert.NoError(t, err)

	err = self.participate(self.client_id)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "does not match metadata condition")

	// Changing the metadata makes the hunt manager check the hunt
	// again without a new participation row.
	err = client_info_manager.SetMetadata(self.Ctx, self.client_id,
		ordereddict.NewDict().Set("department", "Finance"), "admin")
	assert.NoError(t, err)

	self.waitForFlow(self.client_id, flow_id)
}

func (self *HuntTestSuite) TestHuntInvalidCondition() {
	t := self.T()

	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)

	for _, condition := range []*api_proto.HuntCondition{{
		HostnameRegex: "dc[",
	}, {
		Metadata: []*api_proto.HuntMetadataCondition{{
			Key:   "department",
			Regex: "(",
		}},
	}, {
		Metadata: []*api_proto.HuntMetadataCondition{{
			Regex: "finance",
		}},
	}, {
		// Only indexed keys are allowed.
		Metadata: []*api_proto.HuntMetadataCondition{{
			Key:   "site",
			Regex: "london",
		}},
	}} {
		_, err = hunt_dispatcher.CreateHunt(
			self.Ctx, self.ConfigObj, acl_managers.NullACLManager{},
			&api_proto.Hunt{
				HuntId:       self.hunt_id,
				StartRequest: self.expected,
				Creator:      "User",
				State:        api_proto.Hunt_RUNNING,
				Condition:    condition,
			})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "condition")
	}
}

// Hunt stats are only updated by the hunt manager by sending the
// manager mutations.
func (self *HuntTestSuite) TestHuntManagerMutations() {
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
	}

	dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(self.T(), err)

	_, err = dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Schedule a new hunt on this client if we receive a
	// participation event.
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(self.T(), err)

	assert.NoError(self.T(), journal.PushRowsToArtifact(
		self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", hunt_obj.HuntId).
			Set("ClientId", self.client_id),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.client_id)))

	// This will schedule a hunt on this client.
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		h, pres := dispatcher.GetHunt(self.Ctx,
			services.GetHuntOptions{}, hunt_obj.HuntId)
		if !pres {
			return false
		}
		return h.Stats.TotalClientsScheduled == 1
	})

	// However client has not completed yet.
	h, _ := dispatcher.GetHunt(self.Ctx,
		services.GetHuntOptions{}, hunt_obj.HuntId)
	assert.Equal(self.T(), h.Stats.TotalClientsWithResults, uint64(0))

	// For client to have completed we send a
	// System.Flow.Completion event, the hunt manager should
	// increment the total clients completed.
	flow_obj := &flows_proto.ArtifactCollectorContext{
		Request: proto.Clone(
			hunt_obj.StartRequest).(*flows_proto.ArtifactCollectorArgs),
		// No actual results but the collection is done. See #1743.
		ArtifactsWithResults: nil,
		State:                flows_proto.ArtifactCollectorContext_FINISHED,
	}

	flow_id := hunt_obj.StartRequest.FlowId
	assert.NoError(self.T(), journal.PushRowsToArtifact(
		self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("Timestamp", time.Now().UTC().Unix()).
			Set("Flow", flow_obj).
			Set("FlowId", flow_id).
			Set("ClientId", self.client_id),
		},
		artifacts.FLOW_COMPLETION.
			WithSuperUser().WithFrom(self.client_id).
			WithClientId(self.client_id)))

	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		h, pres := dispatcher.GetHunt(self.Ctx,
			services.GetHuntOptions{}, hunt_obj.HuntId)
		if !pres {
			return false
		}
		return h.Stats.TotalClientsWithResults == 1
	})

	// To stop the hunt, we send a hunt mutation that sets the
	// state of the hunt to stopped.
	assert.NoError(self.T(), journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", hunt_obj.HuntId).
			Set("mutation", &api_proto.HuntMutation{
				HuntId: hunt_obj.HuntId,
				State:  api_proto.Hunt_STOPPED,
			}),
		},
		artifacts.HUNT_MODIFICATIONS.
			WithSuperUser().WithFrom(hunt_obj.HuntId)))

	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		h, pres := dispatcher.GetHunt(self.Ctx,
			services.GetHuntOptions{}, hunt_obj.HuntId)
		if !pres {
			return false
		}
		return h.State == api_proto.Hunt_STOPPED
	})

	h, _ = dispatcher.GetHunt(self.Ctx,
		services.GetHuntOptions{}, hunt_obj.HuntId)
	assert.Equal(self.T(), h.State, api_proto.Hunt_STOPPED)
	assert.True(self.T(), h.Stats.Stopped)
}

// Make sure the hunt manager updates total error count
func (self *HuntTestSuite) TestHuntManagerErrors() {
	hunt_obj := &api_proto.Hunt{
		HuntId:       self.hunt_id,
		StartRequest: self.expected,
		Creator:      "User",
		State:        api_proto.Hunt_RUNNING,
		Stats:        &api_proto.HuntStats{},
		Expires:      uint64(time.Now().Add(7*24*time.Hour).UTC().UnixNano() / 1000),
	}

	dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(self.T(), err)

	_, err = dispatcher.CreateHunt(
		self.Ctx, self.ConfigObj, acl_managers.NullACLManager{}, hunt_obj)
	assert.NoError(self.T(), err)

	// Schedule a new hunt on this client if we receive a
	// participation event.
	journal, err := services.GetJournal(self.ConfigObj)
	assert.NoError(self.T(), err)

	assert.NoError(self.T(), journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("HuntId", hunt_obj.HuntId).
			Set("ClientId", self.client_id),
		},
		artifacts.HUNT_PARTICIPATION.
			WithSuperUser().WithFrom(self.client_id)))

	// This will schedule a hunt on this client.
	vtesting.WaitUntil(time.Second, self.T(), func() bool {
		h, pres := dispatcher.GetHunt(self.Ctx,
			services.GetHuntOptions{}, hunt_obj.HuntId)
		if !pres {
			return false
		}
		return h.Stats.TotalClientsScheduled == 1
	})

	// Send an error response - collection failed.
	flow_obj := &flows_proto.ArtifactCollectorContext{
		Request:              proto.Clone(hunt_obj.StartRequest).(*flows_proto.ArtifactCollectorArgs),
		ArtifactsWithResults: hunt_obj.StartRequest.Artifacts,
		State:                flows_proto.ArtifactCollectorContext_ERROR,
	}

	flow_id := hunt_obj.StartRequest.FlowId
	assert.NoError(self.T(), journal.PushRowsToArtifact(self.Ctx, self.ConfigObj,
		[]*ordereddict.Dict{ordereddict.NewDict().
			Set("Timestamp", time.Now().UTC().Unix()).
			Set("Flow", flow_obj).
			Set("FlowId", flow_id).
			Set("ClientId", self.client_id),
		},
		artifacts.FLOW_COMPLETION.
			WithSuperUser().WithFrom(self.client_id).
			WithClientId(self.client_id)))

	// Both TotalClientsWithResults and TotalClientsWithErrors should
	// increase.
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		h, _ := dispatcher.GetHunt(self.Ctx,
			services.GetHuntOptions{}, hunt_obj.HuntId)
		return h.Stats.TotalClientsWithResults == 1 &&
			h.Stats.TotalClientsWithErrors == 1
	})
}

func TestHuntTestSuite(t *testing.T) {
	suite.Run(t, &HuntTestSuite{
		client_id: "C.234",
		hunt_id:   "H.1",
		expected: &flows_proto.ArtifactCollectorArgs{
			Creator:   "H.1",
			ClientId:  "C.234",
			Artifacts: []string{"Generic.Client.Info"},
		},
	})
}
