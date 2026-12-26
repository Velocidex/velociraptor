package client_monitoring_test

import (
	"time"

	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/services"
)

func (self *ClientMonitoringTestSuite) TestAuditRecordsSavedTable() {
	t := self.T()
	db := test_utils.GetMemoryDataStore(t, self.ConfigObj)
	manager, err := services.ClientEventManager(self.ConfigObj)
	require.NoError(t, err)
	journal, err := services.GetJournal(self.ConfigObj)
	require.NoError(t, err)
	events, cancel := journal.Watch(self.Ctx, artifacts.AUDIT_LOGS, t.Name())
	defer cancel()

	// Two distinct updates expose logging the previous table.
	for _, name := range []string{"TestArtifact", "SomethingElse"} {
		err := manager.SetClientMonitoringState(
			self.Ctx, self.ConfigObj, self.investigator_username,
			&flows_proto.ClientEventTable{
				Artifacts: &flows_proto.ArtifactCollectorArgs{Artifacts: []string{name}},
			})
		require.NoError(t, err)
		state := &flows_proto.ClientEventTable{}
		require.NoError(t, db.GetSubject(self.ConfigObj, paths.ClientMonitoringFlowURN, state))
		require.NotZero(t, state.GetVersion())
		require.Equal(t, []string{name}, state.GetArtifacts().GetArtifacts())

		deadline := time.After(5 * time.Second)
	waitForAudit:
		for {
			select {
			case row, ok := <-events:
				require.True(t, ok, "audit subscription closed")
				op, _ := row.GetString("operation")
				if op != "SetClientMonitoringState" {
					continue
				}
				user, _ := row.GetString("principal")
				require.Equal(t, self.investigator_username, user)
				var logged struct {
					User  string                        `json:"user"`
					State *flows_proto.ClientEventTable `json:"state"`
				}
				details, ok := row.Get("details")
				require.True(t, ok)
				require.NoError(t, json.Unmarshal(
					json.MustMarshalIndent(details), &logged))
				require.Equal(t, user, logged.User)
				require.NotNil(t, logged.State)
				require.Equal(t, state.GetVersion(), logged.State.GetVersion())
				require.Equal(t, []string{name},
					logged.State.GetArtifacts().GetArtifacts())
				break waitForAudit
			case <-deadline:
				t.Fatalf("missing audit event for %s", name)
			}
		}
	}
}
