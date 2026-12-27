package server_monitoring_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/server_monitoring"

	_ "www.velocidex.com/golang/velociraptor/vql/functions"
)

// Golden queries run without background monitoring. Start the default table
// here with the real health query and an offline stand-in for the RSS poller.
func TestDefaultServerMonitoring(t *testing.T) {
	health, err := os.ReadFile("../../artifacts/definitions/Server/Monitor/Health.yaml")
	require.NoError(t, err)

	s := &test_utils.TestSuite{}
	s.SetT(t)
	s.ConfigObj = s.LoadConfig()
	s.ConfigObj.Services.MonitoringService = true
	s.LoadArtifactsIntoConfig([]string{string(health), `
name: Server.Monitoring.RSSFeeds
type: SERVER_EVENT
sources:
- query: SELECT * FROM clock(period=3600) WHERE FALSE
`})
	s.SetupTest()
	defer s.TearDownTest()

	table, err := services.GetServerEventManager(s.ConfigObj)
	require.NoError(t, err)
	require.Equal(t, []string{"Server.Monitor.Health", "Server.Monitoring.RSSFeeds"},
		table.Get().Artifacts)

	// The event manager registers each query synchronously before startup
	// returns. Missing artifact definitions would otherwise be silently skipped.
	queries := table.(*server_monitoring.EventTable).Tracer().Dump()
	require.Len(t, queries, 2, "%v", queries)
}
