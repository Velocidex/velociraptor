package golang_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	_ "www.velocidex.com/golang/velociraptor/vql/golang"
	"www.velocidex.com/golang/vfilter"
)

// The fan-out golden checks delivery to two subscribers. Check the independent
// delay option with a virtual clock, without relying on when a reader starts.
func TestGeneratorDelay(t *testing.T) {
	s := &test_utils.TestSuite{}
	s.SetT(t)
	s.SetupTest()
	defer s.TearDownTest()

	manager, err := services.GetRepositoryManager(s.ConfigObj)
	require.NoError(t, err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     s.ConfigObj,
		ACLManager: acl_managers.NullACLManager{},
	})
	defer scope.Close()

	vql, err := vfilter.MultiParse(`
LET G <= generate(name="delay", query={ SELECT 42 AS Value FROM scope() }, delay=50)
SELECT Value FROM G`)
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var values []int64
		for _, q := range vql {
			for row := range q.Eval(t.Context(), scope) {
				require.Equal(t, 50*time.Millisecond, time.Since(start))
				v, ok := vfilter.RowToDict(t.Context(), scope, row).GetInt64("Value")
				require.True(t, ok)
				values = append(values, v)
			}
		}
		require.Equal(t, []int64{42}, values)
	})
}
