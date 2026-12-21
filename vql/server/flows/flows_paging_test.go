package flows_test

import (
	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/server/flows"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// flows() pages with start_row and count, newest first when asked,
// as the GUI's flow list does.
func (self *FilestoreTestSuite) TestFlowsPaging() {
	t := self.T()
	self.CreateClient("C.1234")
	for _, id := range []string{"F.1", "F.2", "F.3", "F.4", "F.5"} {
		self.CreateFlow("C.1234", id)
	}

	assert.NoError(t, services.GrantRoles(self.ConfigObj, "reader", []string{"reader"}))
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(t, err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NewServerACLManager(self.ConfigObj, "reader"),
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
	})
	defer scope.Close()

	ids := func(args *ordereddict.Dict) []string {
		result := []string{}
		for row := range (flows.FlowsPlugin{}).Call(self.Ctx, scope,
			args.Set("client_id", "C.1234").Set("summary", true)) {
			id, _ := row.(*ordereddict.Dict).GetString("session_id")
			result = append(result, id)
		}
		return result
	}

	assert.Equal(t, []string{"F.1", "F.2", "F.3", "F.4", "F.5"},
		ids(ordereddict.NewDict()))
	assert.Equal(t, []string{"F.5", "F.4", "F.3", "F.2", "F.1"},
		ids(ordereddict.NewDict().Set("newest_first", true)))
	assert.Equal(t, []string{"F.4", "F.3"},
		ids(ordereddict.NewDict().Set("newest_first", true).
			Set("start_row", 1).Set("count", 2)))
	assert.Equal(t, []string{"F.5"},
		ids(ordereddict.NewDict().Set("start_row", 4).Set("count", 10)))
	assert.Equal(t, []string{},
		ids(ordereddict.NewDict().Set("start_row", 5)))
}

// GetFlows leaves out a collection it can't load, such as a deleted
// one that is still in the index. flows() counts start_row in index
// rows, so it neither loops nor ends early past one. A caller that
// pages by the flows it was sent goes back one row for each one left
// out, and sees the flow after it again (list_collections does).
func (self *FilestoreTestSuite) TestFlowsPagingPastAMissingFlow() {
	t := self.T()
	self.CreateClient("C.1234")
	for _, id := range []string{"F.1", "F.2", "F.3", "F.4", "F.5"} {
		self.CreateFlow("C.1234", id)
	}
	db, err := datastore.GetDB(self.ConfigObj)
	assert.NoError(t, err)
	assert.NoError(t, db.DeleteSubject(self.ConfigObj,
		paths.NewFlowPathManager("C.1234", "F.3").Path()))

	assert.NoError(t, services.GrantRoles(self.ConfigObj, "reader", []string{"reader"}))
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(t, err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NewServerACLManager(self.ConfigObj, "reader"),
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
	})
	defer scope.Close()

	page := func(start, count int) []string {
		result := []string{}
		for row := range (flows.FlowsPlugin{}).Call(self.Ctx, scope,
			ordereddict.NewDict().Set("client_id", "C.1234").
				Set("start_row", start).Set("count", count)) {
			id, _ := row.(*ordereddict.Dict).GetString("session_id")
			result = append(result, id)
		}
		return result
	}

	// Three flows from the start: F.3 is skipped and F.4 read next.
	assert.Equal(t, []string{"F.1", "F.2", "F.4"}, page(0, 3))
	assert.Equal(t, []string{"F.4", "F.5"}, page(2, 2))
	assert.Equal(t, []string{"F.1", "F.2", "F.4", "F.5"}, page(0, 0))
}
