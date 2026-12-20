package lsp_test

import (
	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/lsp"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

// vql_check() gives what Validate gives, one row per problem, with
// 1-based positions.
func (self *LSPTestSuite) TestVQLCheck() {
	t := self.T()
	assert.NoError(t, services.GrantRoles(self.ConfigObj, "reader", []string{"reader"}))

	scope := self.scopeAs("reader")
	defer scope.Close()
	function := lsp.VQLCheckFunction{}

	fine := function.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("query", "SELECT * FROM scope()"))
	assert.Equal(t, []*ordereddict.Dict{}, fine)

	found, ok := function.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("query", "SELECT * FROM scopeXXX()")).([]*ordereddict.Dict)
	assert.True(t, ok)
	assert.Equal(t, 1, len(found))
	line, _ := found[0].Get("Line")
	severity, _ := found[0].GetString("Severity")
	message, _ := found[0].GetString("Message")
	assert.Equal(t, uint32(1), line)
	assert.Equal(t, "error", severity)
	assert.Contains(t, message, "scopeXXX")

	// A user who can't read results gets nothing.
	nobody := self.scopeAs("nobody")
	defer nobody.Close()
	assert.Equal(t, vfilter.Null{}, function.Call(self.Ctx, nobody,
		ordereddict.NewDict().Set("query", "SELECT * FROM scope()")))
}

func (self *LSPTestSuite) scopeAs(user string) vfilter.Scope {
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)
	return manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NewServerACLManager(self.ConfigObj, user),
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
	})
}
