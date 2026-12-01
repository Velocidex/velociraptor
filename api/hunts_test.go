package api_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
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

func TestHuntsAPI(t *testing.T) {
	suite.Run(t, &HuntsAPITest{})
}
