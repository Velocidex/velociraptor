package server_monitoring

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/artifacts"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/logging"
	artifact_paths "www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets/timed"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/vfilter/types"
)

type serverLogger struct {
	config_obj   *config_proto.Config
	path_manager api.PathManager
	artifact     string
	ctx          context.Context
	principal    string
}

func (self *serverLogger) Printf(scope types.Scope, format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	if !utils.ShouldLog(scope, msg) {
		return
	}

	level, msg := logging.SplitIntoLevelAndLog(msg)

	writer, err := timed.NewTimedResultSetWriter(
		self.config_obj, self.path_manager, nil,
		utils.BackgroundWriter)
	if err != nil {
		return
	}
	defer writer.Close()

	// Logs for event queries are written to timed result sets just
	// like the regular artifacts.
	msg = artifacts.DeobfuscateString(self.config_obj, msg)
	writer.Write(ordereddict.NewDict().
		Set("Timestamp", utils.GetTime().Now().UTC().String()).
		Set("Level", level).
		Set("Message", msg))

	if level == logging.ALERT {
		err := self.processAlert(msg)
		if err != nil {
			return
		}
	}
}

func (self *serverLogger) processAlert(msg string) error {
	alert := &services.AlertMessage{}
	err := json.Unmarshal([]byte(msg), alert)
	if err != nil {
		return err
	}

	alert.ClientId = constants.VELOCIRAPTOR_SERVER_CLIENT_ID
	alert.Artifact = self.artifact
	alert.ArtifactType = "SERVER_MONITORING"

	serialized, err := json.Marshal(alert)
	if err != nil {
		return err
	}
	serialized = append(serialized, '\n')

	journal, err := services.GetJournal(self.config_obj)
	if err != nil {
		return err
	}
	return journal.PushJsonlToArtifact(self.ctx, self.config_obj,
		serialized, 1, artifact_paths.ALERT_QUEUE.
			WithSuperUser().
			WithFrom(self.principal))
}
