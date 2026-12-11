package server_artifacts

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/artifacts"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	crypto_proto "www.velocidex.com/golang/velociraptor/crypto/proto"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/vfilter/types"
)

var (
	defaultLogErrorRegex = regexp.MustCompile(constants.VQL_ERROR_REGEX)
)

// A reference counter around ResultSetWriter to ensure it is only
// closed when no more references are found.
type counterWriter struct {
	result_sets.ResultSetWriter

	mu    sync.Mutex
	count int
}

func (self *counterWriter) Copy() *counterWriter {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.count++
	return self
}

func (self *counterWriter) Close() {
	self.mu.Lock()
	defer self.mu.Unlock()
	self.count--

	if self.count == 0 {
		self.ResultSetWriter.Close()
	}

	if self.count < 0 {
		panic("Negative counterWriter!")
	}
}

type serverLogger struct {
	config_obj    *config_proto.Config
	writer        result_sets.ResultSetWriter
	query_context QueryContext
}

func (self *serverLogger) Close() {
	self.writer.Close()
}

func (self *serverLogger) Printf(scope types.Scope, format string, args ...interface{}) {
	raw_msg := fmt.Sprintf(format, args...)
	if !utils.ShouldLog(scope, raw_msg) {
		return
	}

	level, msg := logging.SplitIntoLevelAndLog(raw_msg)
	msg = artifacts.DeobfuscateString(self.config_obj, msg)

	self.writer.Write(ordereddict.NewDict().
		Set("Timestamp", utils.GetTime().Now().UTC().UnixNano()/1000).
		Set("Level", level).
		Set("message", msg))

	// Increment the log count.
	if self.query_context != nil {
		self.query_context.UpdateStatus(func(s *crypto_proto.VeloStatus) {
			s.LogRows++
		})

		// If an error occurred mark the collection failed.
		if level == "ERROR" || defaultLogErrorRegex.MatchString(msg) {
			self.query_context.UpdateStatus(func(s *crypto_proto.VeloStatus) {
				s.Status = crypto_proto.VeloStatus_GENERIC_ERROR
				s.ErrorMessage = raw_msg
			})
		}
	}
}

func NewServerLogWriter(
	ctx context.Context,
	config_obj *config_proto.Config,
	session_id string) (result_sets.ResultSetWriter, error) {

	path_manager := paths.NewFlowPathManager(
		constants.VELOCIRAPTOR_SERVER_CLIENT_ID, session_id)
	file_store_factory := file_store.GetFileStore(config_obj)
	log_writer, err := result_sets.NewResultSetWriter(file_store_factory,
		path_manager.Log(), json.DefaultEncOpts(),
		utils.BackgroundWriter, result_sets.AppendMode)
	if err != nil {
		return nil, err
	}

	// Flush the logs every second to make sure the GUI shows
	// progress.
	go func() {
		for {
			select {
			case <-ctx.Done():
				log_writer.Close()
				return

			case <-time.After(utils.Jitter(time.Second)):
				log_writer.Flush()
			}
		}
	}()

	return log_writer, nil
}
