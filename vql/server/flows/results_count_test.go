package flows_test

import (
	"runtime"
	"strings"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	artifact_paths "www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/server/flows"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// flow_results() with count stops reading the result set when it
// returns, though the query that called it goes on.
func (self *FilestoreTestSuite) TestFlowResultsCountStopsReading() {
	t := self.T()
	path_manager := artifact_paths.NewArtifactPathManagerWithMode(
		self.ConfigObj, "C.1234", "F.1", "Test.Rows", artifact_modes.MODE_CLIENT)
	rs_writer, err := result_sets.NewResultSetWriter(
		file_store.GetFileStore(self.ConfigObj), path_manager.Path(),
		nil, utils.SyncCompleter, result_sets.TruncateMode)
	assert.NoError(t, err)
	for i := 0; i < 100; i++ {
		rs_writer.Write(ordereddict.NewDict().Set("Row", i))
	}
	rs_writer.Close()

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

	for i := 0; i < 20; i++ {
		rows := 0
		for range (flows.FlowResultsPlugin{}).Call(self.Ctx, scope,
			ordereddict.NewDict().Set("client_id", "C.1234").
				Set("flow_id", "F.1").Set("artifact", "Test.Rows").
				Set("start_row", 10).Set("count", 2)) {
			rows++
		}
		assert.Equal(t, 2, rows)
	}

	// self.Ctx is still live: a reader left waiting to send its next
	// row would still be here. Count only the readers, as the test
	// services start goroutines of their own.
	vtesting.WaitUntil(2*time.Second, t, func() bool {
		return readers() == 0
	})
}

func readers() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Count(string(buf[:n]),
				"simple.(*ResultSetReaderImpl).Rows.func")
		}
		buf = make([]byte, 2*len(buf))
	}
}
