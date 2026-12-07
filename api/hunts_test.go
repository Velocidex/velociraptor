package api_test

import (
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/suite"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	"www.velocidex.com/golang/velociraptor/api"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/users"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

type HuntsAPITest struct {
	test_utils.TestSuite
	prev_user_manager services.UserManager
}

func (self *HuntsAPITest) SetupTest() {
	self.ConfigObj = self.TestSuite.LoadConfig()
	self.ConfigObj.Services.HuntDispatcher = true
	self.ConfigObj.Services.HuntManager = true
	// Disable periodic background refresh so index flush behavior is deterministic.
	self.ConfigObj.Defaults.HuntDispatcherRefreshSec = -1
	self.ConfigObj.Defaults.IndexedClientMetadata = []string{"department"}

	self.LoadArtifactsIntoConfig([]string{
		"name: Server.Audit.Logs\ntype: SERVER_EVENT\n",
		"name: Server.Internal.HuntUpdate\ntype: INTERNAL\n",
	})

	self.TestSuite.SetupTest()

	self.prev_user_manager = services.GetUserManager()
	users.RegisterTestUserManager(
		self.ConfigObj, utils.GetSuperuserName(self.ConfigObj))
}

func (self *HuntsAPITest) TearDownTest() {
	services.RegisterUserManager(self.prev_user_manager)
	self.TestSuite.TearDownTest()
}

func (self *HuntsAPITest) TestGetHuntTableAndCreateHunt() {
	server := &api.ApiServer{}

	// Fresh org with no hunts/index.json returns an empty table with
	// inline NOT_FOUND error instead of a gRPC error.
	resp, err := server.GetHuntTable(self.Ctx, &api_proto.GetTableRequest{
		Rows: 100,
	})
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(resp.Columns) > 0)
	assert.Equal(self.T(), 0, len(resp.Rows))
	assert.Equal(self.T(), api_proto.ErrorCode_NOT_FOUND, resp.GetError().GetCode())

	// Creating the first hunt makes it immediately visible in GetHuntTable.
	start1, err := server.CreateHunt(self.Ctx, &api_proto.Hunt{
		HuntDescription: "Hunt 1",
		Expires:         uint64(time.Now().Add(time.Hour).UnixMicro()),
		StartRequest: &flows_proto.ArtifactCollectorArgs{
			Artifacts: []string{"Generic.Client.Info"},
		},
	})
	assert.NoError(self.T(), err)
	assert.True(self.T(), start1.FlowId != "")

	resp, err = server.GetHuntTable(self.Ctx, &api_proto.GetTableRequest{
		Rows: 100,
	})
	assert.NoError(self.T(), err)
	assert.Nil(self.T(), resp.GetError())
	assert.Equal(self.T(), int64(1), resp.TotalRows)
	assert.Equal(self.T(), 1, len(resp.Rows))

	// Creating another hunt inside the FlushIndex debounce window is
	// also visible immediately in GetHuntTable.
	start2, err := server.CreateHunt(self.Ctx, &api_proto.Hunt{
		HuntDescription: "Hunt 2",
		Expires:         uint64(time.Now().Add(time.Hour).UnixMicro()),
		StartRequest: &flows_proto.ArtifactCollectorArgs{
			Artifacts: []string{"Generic.Client.Info"},
		},
	})
	assert.NoError(self.T(), err)
	assert.True(self.T(), start2.FlowId != "")

	resp, err = server.GetHuntTable(self.Ctx, &api_proto.GetTableRequest{
		Rows: 100,
	})
	assert.NoError(self.T(), err)
	assert.Nil(self.T(), resp.GetError())
	assert.Equal(self.T(), int64(2), resp.TotalRows)
	assert.Equal(self.T(), 2, len(resp.Rows))

	// A new hunt with no clients.json returns an inline NOT_FOUND error
	// from GetHuntFlows instead of a gRPC error.
	flows_resp, err := server.GetHuntFlows(self.Ctx, &api_proto.GetTableRequest{
		HuntId: start1.FlowId,
		Rows:   100,
	})
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(flows_resp.Columns) > 0)
	assert.Equal(self.T(), 0, len(flows_resp.Rows))
	assert.Equal(self.T(), api_proto.ErrorCode_NOT_FOUND, flows_resp.GetError().GetCode())
}

// The estimate applies all the conditions of the hunt together.
func (self *HuntsAPITest) TestEstimateHunt() {
	t := self.T()

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)

	labeler := services.GetLabeler(self.ConfigObj)

	for _, client := range []struct {
		client_id, system, hostname string
		labels                      []string
		department                  string
	}{
		{"C.1001", "windows", "dc01", []string{"Servers"}, "Finance"},
		{"C.1002", "windows", "web01", []string{"Servers"}, ""},
		{"C.1003", "linux", "dc02", []string{"Servers", "Quarantine"}, ""},
		{"C.1004", "windows", "dc03", nil, "Sales"},

		// A client that was not interrogated yet.
		{"C.1005", "", "", nil, ""},
	} {
		err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: client.client_id,
				System:   client.system,
				Hostname: client.hostname,
			}})
		assert.NoError(t, err)

		for _, label := range client.labels {
			err = labeler.SetClientLabel(
				self.Ctx, self.ConfigObj, client.client_id, label)
			assert.NoError(t, err)
		}

		if client.department != "" {
			err = client_info_manager.SetMetadata(self.Ctx, client.client_id,
				ordereddict.NewDict().Set("department", client.department),
				"admin")
			assert.NoError(t, err)
		}
	}

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(t, err)

	err = indexer.RebuildIndex(self.Ctx, self.ConfigObj)
	assert.NoError(t, err)

	windows := &api_proto.HuntOsCondition{
		Os: api_proto.HuntOsCondition_WINDOWS,
	}
	servers := &api_proto.HuntLabelCondition{Label: []string{"Servers"}}
	quarantine := &api_proto.HuntLabelCondition{Label: []string{"Quarantine"}}
	department := func(regex string) []*api_proto.HuntMetadataCondition {
		return []*api_proto.HuntMetadataCondition{{
			Key: "department", Regex: regex,
		}}
	}

	server := &api.ApiServer{}
	for _, test_case := range []struct {
		name      string
		condition *api_proto.HuntCondition
		expected  uint64
	}{
		{"no condition", nil, 5},
		{"empty condition", &api_proto.HuntCondition{}, 5},
		{"os", &api_proto.HuntCondition{Os: windows}, 3},
		{"label", &api_proto.HuntCondition{Labels: servers}, 3},
		{"os and label", &api_proto.HuntCondition{
			Os: windows, Labels: servers}, 2},
		{"label and excluded label", &api_proto.HuntCondition{
			Labels: servers, ExcludedLabels: quarantine}, 2},
		{"hostname", &api_proto.HuntCondition{
			HostnameRegex: "^DC"}, 3},
		{"hostname and os", &api_proto.HuntCondition{
			HostnameRegex: "^dc", Os: windows}, 2},
		{"hostname and excluded label", &api_proto.HuntCondition{
			HostnameRegex: "^dc", ExcludedLabels: quarantine}, 2},
		{"metadata", &api_proto.HuntCondition{
			Metadata: department("^finance$")}, 1},
		{"metadata not set", &api_proto.HuntCondition{
			Metadata: department("^$")}, 3},
		{"metadata and label", &api_proto.HuntCondition{
			Metadata: department("^$"), Labels: servers}, 2},
		{"everything", &api_proto.HuntCondition{
			Os:             windows,
			Labels:         servers,
			ExcludedLabels: quarantine,
			HostnameRegex:  "^dc",
			Metadata:       department("finance|sales"),
		}, 1},
	} {
		stats, err := server.EstimateHunt(self.Ctx,
			&api_proto.HuntEstimateRequest{
				Condition: test_case.condition,
			})
		assert.NoError(t, err, test_case.name)
		assert.Equal(t, test_case.expected,
			stats.TotalClientsScheduled, test_case.name)
	}

	for _, condition := range []*api_proto.HuntCondition{
		{HostnameRegex: "dc["},

		// The key is not in Defaults.IndexedClientMetadata.
		{Metadata: []*api_proto.HuntMetadataCondition{{
			Key: "site", Regex: "london",
		}}},
	} {
		_, err = server.EstimateHunt(self.Ctx,
			&api_proto.HuntEstimateRequest{Condition: condition})
		assert.Error(t, err)
	}
}

func TestHuntsAPI(t *testing.T) {
	suite.Run(t, &HuntsAPITest{})
}
