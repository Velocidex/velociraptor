package server_test

import (
	"testing"

	"github.com/Velocidex/ordereddict"
	tassert "github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/server"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

type ArtifactSearchTest struct {
	test_utils.TestSuite
}

// artifact_definitions() searches as the GUI does, by type, up to a
// count, and briefly when asked.
func (self *ArtifactSearchTest) TestSearch() {
	t := self.T()
	repository := self.LoadArtifacts(`
name: Test.Client.Pslist
description: Lists processes.
type: CLIENT
sources:
- query: SELECT * FROM info()
`, `
name: Test.Client.Netstat
description: Lists network connections.
type: CLIENT
sources:
- query: SELECT * FROM info()
`, `
name: Test.Server.Processes
description: Server side process report.
type: SERVER
sources:
- query: SELECT * FROM info()
`)

	assert.NoError(t, services.GrantRoles(self.ConfigObj, "reader", []string{"reader"}))
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(t, err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NewServerACLManager(self.ConfigObj, "reader"),
		Repository: repository,
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
	})
	defer scope.Close()

	find := func(args *ordereddict.Dict) []*ordereddict.Dict {
		result := []*ordereddict.Dict{}
		for row := range (server.ArtifactsPlugin{}).Call(self.Ctx, scope, args) {
			d := row.(*ordereddict.Dict)
			name, _ := d.GetString("name")
			if len(name) > 5 && name[:5] == "Test." {
				result = append(result, d)
			}
		}
		return result
	}
	names := func(rows []*ordereddict.Dict) []string {
		result := []string{}
		for _, d := range rows {
			name, _ := d.GetString("name")
			result = append(result, name)
		}
		return result
	}

	assert.Equal(t, []string{"Test.Client.Netstat", "Test.Client.Pslist", "Test.Server.Processes"},
		names(find(ordereddict.NewDict())))

	// Words match names and descriptions.
	assert.Equal(t, []string{"Test.Client.Pslist", "Test.Server.Processes"},
		names(find(ordereddict.NewDict().Set("search", "process"))))

	assert.Equal(t, []string{"Test.Client.Pslist"},
		names(find(ordereddict.NewDict().Set("search", "process").Set("type", "client"))))

	assert.Equal(t, 1, len(find(ordereddict.NewDict().Set("search", "Test.").Set("count", 1))))

	brief := find(ordereddict.NewDict().Set("search", "Test.Client.Pslist").Set("brief", true))
	assert.Equal(t, 1, len(brief))
	description, _ := brief[0].GetString("description")
	assert.Equal(t, "Lists processes.", description)
	sources, _ := brief[0].Get("sources")
	tassert.Empty(t, sources)
}

func TestArtifactSearch(t *testing.T) {
	suite.Run(t, &ArtifactSearchTest{})
}
