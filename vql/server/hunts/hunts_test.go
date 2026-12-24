package hunts

import (
	"fmt"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func (self *TestSuite) TestHuntFlowsLimit() {
	hunt_id := "H.LIMIT"

	// Write 5 flows into the hunt's clients table.
	file_store_factory := file_store.GetFileStore(self.ConfigObj)
	rs, err := result_sets.NewResultSetWriter(file_store_factory,
		paths.NewHuntPathManager(hunt_id).Clients(),
		nil, utils.SyncCompleter, result_sets.TruncateMode)
	assert.NoError(self.T(), err)
	for i := 0; i < 5; i++ {
		rs.Write(ordereddict.NewDict().
			Set("ClientId", fmt.Sprintf("C.%d", i)).
			Set("FlowId", fmt.Sprintf("F.%d", i)))
	}
	rs.Close()

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
		Env: ordereddict.NewDict(),
	}

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)
	scope := manager.BuildScope(builder)
	defer scope.Close()

	getFlowIds := func(args *ordereddict.Dict) []string {
		result := []string{}
		args.Set("hunt_id", hunt_id).Set("basic_info", true)
		for row := range (HuntFlowsPlugin{}).Call(self.Ctx, scope, args) {
			flow_id, _ := row.(*ordereddict.Dict).GetString("FlowId")
			result = append(result, flow_id)
		}
		return result
	}

	// No limit returns everything.
	assert.Equal(self.T(), []string{"F.0", "F.1", "F.2", "F.3", "F.4"},
		getFlowIds(ordereddict.NewDict()))

	// Limit is honored.
	assert.Equal(self.T(), []string{"F.0", "F.1"},
		getFlowIds(ordereddict.NewDict().Set("limit", 2)))

	// Limit works together with start_row for paging.
	assert.Equal(self.T(), []string{"F.2", "F.3"},
		getFlowIds(ordereddict.NewDict().
			Set("start_row", 2).Set("limit", 2)))

	// Limit larger than the table returns what is there.
	assert.Equal(self.T(), []string{"F.3", "F.4"},
		getFlowIds(ordereddict.NewDict().
			Set("start_row", 3).Set("limit", 10)))
}
