package users

import (
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/suite"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

type UserTest struct {
	test_utils.TestSuite
}

// An API client given roles with "acl grant" has a policy but no user
// record: user() still tells it its own permissions, and only its own.
func (self *UserTest) TestOwnPolicyWithoutRecord() {
	t := self.T()
	principal := utils.GetSuperuserName(self.ConfigObj)
	assert.NoError(t, services.GrantRoles(self.ConfigObj, principal,
		"api_user", []string{"api"}))

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(t, err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NewServerACLManager(self.ConfigObj, "api_user"),
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
	})
	defer scope.Close()

	result := UserFunction{}.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("user", "api_user"))
	details, ok := result.(*ordereddict.Dict)
	assert.True(t, ok, "user() returned %v", result)
	policy, _ := details.Get("effective_policy")
	p, ok := policy.(*ordereddict.Dict)
	assert.True(t, ok)
	any_query, _ := p.Get("any_query")
	assert.Equal(t, true, any_query)
	_, pres := p.Get("collect_client")
	assert.False(t, pres)

	assert.Equal(t, vfilter.Null{}, UserFunction{}.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("user", "someone_else")))
}

func TestUser(t *testing.T) {
	suite.Run(t, &UserTest{})
}
