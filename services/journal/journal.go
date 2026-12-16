// The journal service receives events from various sources and writes
// them to storage. Velociraptor uses the artifact name and source as
// the name of the queue that will be written.

// The service will also allow for registration of interested events
// and will deliver events to interested parties.

// We use the underlying file store's queue manager to actually manage
// the notifications and watching and write the events to storage.
package journal

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Velocidex/ordereddict"
	"github.com/alitto/pond/v2"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
)

var (
	notInitializedError = errors.New("Not initialized")

	PushRowsToArtifactAsyncIsSynchrnous = true
)

type JournalService struct {
	config_obj *config_proto.Config
	qm         api.QueueManager

	// Synchronizes access to files. NOTE: This only works within
	// process!
	mu    sync.Mutex
	locks map[string]*sync.Mutex

	pool pond.Pool
}

func (self *JournalService) GetWatchers() []artifact_modes.QueueName {
	return self.qm.GetWatchers()
}

func (self *JournalService) publishWatchers(ctx context.Context) {
	if self != nil && self.qm != nil {
		_ = self.PushRowsToArtifact(ctx, self.config_obj,
			[]*ordereddict.Dict{ordereddict.NewDict().
				Set("Events", self.GetWatchers())},
			artifacts.MASTER_REGISTRATIONS.
				WithSuperUser().
				WithFrom("JournalService"))
	}
}

func (self *JournalService) Watch(
	ctx context.Context, queue services.JournalOptions,
	watcher_name string) (<-chan *ordereddict.Dict, func()) {

	child_chan, closer := self.WatchQueue(
		ctx, queue.Queue(), watcher_name)

	// No filtering required
	if queue.EventFilter == nil {
		return child_chan, closer
	}

	// Filter each event
	output_chan := make(chan *ordereddict.Dict)
	sub_ctx, cancel := context.WithCancel(ctx)

	go func() {
		defer close(output_chan)
		defer cancel()

		for {
			select {
			case <-sub_ctx.Done():
				return

			case row, ok := <-child_chan:
				if !ok {
					return
				}

				// Extract the authorizing user from the row.
				row_opts, err := queue.FromRow(row)
				if err != nil {
					logger := logging.GetLogger(self.config_obj,
						&logging.FrontendComponent)
					logger.Error("JournalService.Watch: %v", err)
					continue
				}

				// Filter the row
				err = row_opts.EventFilter(
					row_opts, self.config_obj)
				if err != nil {
					logger := logging.GetLogger(self.config_obj,
						&logging.FrontendComponent)
					logger.Error("JournalService.Watch: %v", err)
					continue
				}

				select {
				case <-sub_ctx.Done():
					return
				case output_chan <- row:
				}
			}
		}
	}()

	return output_chan, func() {
		cancel()
		closer()
	}
}

func (self *JournalService) WatchQueue(
	ctx context.Context,
	queue_name artifact_modes.QueueName,
	watcher_name string) (<-chan *ordereddict.Dict, func()) {

	if self == nil || self.qm == nil {
		// Readers block on nil channel.
		return nil, func() {}
	}

	disable_file_buffering := false
	if self.config_obj.Frontend != nil &&
		self.config_obj.Frontend.Resources != nil {
		disable_file_buffering = self.config_obj.Frontend.Resources.DisableFileBuffering
	}

	logger := logging.GetLogger(self.config_obj, &logging.FrontendComponent)
	logger.Info("%s: Watching for events from %v", watcher_name, queue_name)

	child_chan, cancel := self.qm.Watch(
		ctx, queue_name, &api.QueueOptions{
			OwnerName:            watcher_name,
			DisableFileBuffering: disable_file_buffering,
		})

	// Advertise new watchers
	self.publishWatchers(ctx)

	return child_chan, func() {
		cancel()

		// Advertise that a watcher was removed.
		self.publishWatchers(ctx)
	}
}

// Write rows to a simple result set. This function manages concurrent
// access to the result set within the same frontend. Currently there
// is no need to manage write concurrency across frontends because
// clients can only talk with a single frontend at the time.
func (self *JournalService) AppendToResultSet(
	config_obj *config_proto.Config,
	path api.FSPathSpec,
	rows []*ordereddict.Dict,
	options services.JournalOptions) error {

	// Key a lock to manage access to this file.
	self.mu.Lock()
	key := path.AsClientPath()
	per_file_mu, pres := self.locks[key]
	if !pres {
		per_file_mu = &sync.Mutex{}
		self.locks[key] = per_file_mu
	}
	self.mu.Unlock()

	// Lock the file.
	per_file_mu.Lock()
	defer per_file_mu.Unlock()

	file_store_factory := file_store.GetFileStore(config_obj)

	sync := utils.BackgroundWriter
	if options.Sync {
		sync = utils.SyncCompleter
	}

	// Append the data to the end of the file.
	rs_writer, err := result_sets.NewResultSetWriter(file_store_factory,
		path, json.DefaultEncOpts(), sync, result_sets.AppendMode)
	if err != nil {
		return err
	}

	for _, row := range rows {
		rs_writer.Write(row)
	}

	rs_writer.Close()

	return nil
}

func (self *JournalService) AppendJsonlToResultSet(
	config_obj *config_proto.Config,
	path api.FSPathSpec,
	jsonl []byte, row_count int) error {

	// Key a lock to manage access to this file.
	self.mu.Lock()
	key := path.AsClientPath()
	per_file_mu, pres := self.locks[key]
	if !pres {
		per_file_mu = &sync.Mutex{}
		self.locks[key] = per_file_mu
	}
	self.mu.Unlock()

	// Lock the file.
	per_file_mu.Lock()
	defer per_file_mu.Unlock()

	file_store_factory := file_store.GetFileStore(config_obj)

	// Append the data to the end of the file.
	rs_writer, err := result_sets.NewResultSetWriter(file_store_factory,
		path, json.DefaultEncOpts(), utils.BackgroundWriter, result_sets.AppendMode)
	if err != nil {
		return err
	}
	err = rs_writer.WriteJSONL(jsonl, uint64(row_count))
	rs_writer.Close()

	return err
}

func (self *JournalService) PushRowsToArtifactAsync(
	ctx context.Context, config_obj *config_proto.Config,
	row *ordereddict.Dict,
	opts services.JournalOptions) {

	f := func() {
		err := self.PushRowsToArtifact(
			ctx, config_obj, []*ordereddict.Dict{row}, opts)

		if err != nil {
			logger := logging.GetLogger(self.config_obj, &logging.FrontendComponent)
			logger.Error("<red>PushRowsToArtifactAsync</> %v", err)
		}
	}

	// If the pool is full, run this synchronously. This is necessary
	// to prevent deadlocks because some of the tasks may also call
	// the journal service to write asynchronously which they can not
	// do when taking up a pool slot.
	if self.pool.WaitingTasks() > 0 ||
		PushRowsToArtifactAsyncIsSynchrnous {
		f()
		return
	}

	self.pool.Submit(f)
}

func (self *JournalService) Broadcast(
	ctx context.Context, config_obj *config_proto.Config,
	rows []*ordereddict.Dict, opts services.JournalOptions) error {
	if self == nil || self.qm == nil {
		return notInitializedError
	}

	mode, err := GetArtifactMode(ctx, config_obj, opts)
	if err != nil {
		return err
	}

	path_manager := artifacts.NewArtifactPathManagerWithMode(
		config_obj, opts.ClientId, opts.FlowId, opts.ArtifactName, mode)

	// Check the user is allowed to send the message in the first
	// place and tag it with the authorizing username.
	err = opts.TagRows(config_obj, rows)
	if err != nil {
		return err
	}

	self.qm.Broadcast(path_manager.GetQueueName(), rows)
	return nil
}

func (self *JournalService) PushJsonlToArtifact(
	ctx context.Context, config_obj *config_proto.Config,
	jsonl []byte, row_count int, opts services.JournalOptions) error {
	mode, err := GetArtifactMode(ctx, config_obj, opts)
	if err != nil {
		return err
	}

	path_manager := artifacts.NewArtifactPathManagerWithMode(
		config_obj, opts.ClientId, opts.FlowId, opts.ArtifactName, mode)

	switch mode {
	// Event artifacts are written directly to the queue manager
	case artifact_modes.MODE_INTERNAL,
		artifact_modes.MODE_CLIENT_EVENT,
		artifact_modes.MODE_SERVER_EVENT:

		if self == nil || self.qm == nil {
			return errors.New("Filestore not initialized")
		}

		jsonl, err = opts.TagJsonl(config_obj, jsonl)
		if err != nil {
			return err
		}

		err := self.qm.PushEventJsonl(
			path_manager, jsonl, row_count)
		if err != nil {
			return err
		}

		return nil

		// Real artifacts are written to the filestore.
	case artifact_modes.MODE_CLIENT,
		artifact_modes.MODE_SERVER:
		path, err := path_manager.GetPathForWriting()
		if err != nil {
			return err
		}

		return self.AppendJsonlToResultSet(
			config_obj, path, jsonl, row_count)

	default:
		return fmt.Errorf("Invalid mode %v for artifact %v",
			mode, opts.ArtifactName)
	}
}

func GetArtifactMode(
	ctx context.Context, config_obj *config_proto.Config,
	opts services.JournalOptions) (mode artifact_modes.ArtifactMode, err error) {

	// Shortcut for hard coded options - we don't need to look up the
	// artifact in the repository.
	if artifact_modes.IsModeValid(opts.ArtifactType) {
		return opts.ArtifactType, nil
	}

	mode, err = artifacts.GetArtifactMode(ctx, config_obj, opts.ArtifactName)
	if err != nil {
		return artifact_modes.MODE_INVALID, err
	}

	client_info_manager, err := services.GetClientInfoManager(config_obj)
	if err != nil {
		return artifact_modes.MODE_INVALID, err
	}

	switch mode {
	case artifact_modes.MODE_CLIENT,
		artifact_modes.MODE_CLIENT_EVENT:
		err := client_info_manager.ValidateClientId(
			opts.ClientId, !services.SERVER_OK)
		if err != nil {
			return mode, fmt.Errorf(
				"Client ID invalid to write to a CLIENT artifact_type: %w",
				err)
		}

	case artifact_modes.MODE_SERVER,
		artifact_modes.MODE_SERVER_EVENT:
		if opts.ClientId != constants.VELOCIRAPTOR_SERVER_CLIENT_ID {
			return mode, fmt.Errorf(
				"Only servers can write to a %v artifact_type",
				mode.String())
		}

	case artifact_modes.MODE_INTERNAL:
		if opts.Username != constants.VELOCIRAPTOR_SERVER_CLIENT_ID {
			return mode, fmt.Errorf(
				"Only servers can write to a %v artifact_type",
				mode.String())
		}

	default:
		return mode, fmt.Errorf(
			"Invalid artifact_type %v", mode.String())
	}

	return mode, nil
}

func (self *JournalService) PushRowsToArtifact(
	ctx context.Context, config_obj *config_proto.Config,
	rows []*ordereddict.Dict, opts services.JournalOptions) error {

	mode, err := GetArtifactMode(ctx, config_obj, opts)
	if err != nil {
		return err
	}

	path_manager := artifacts.NewArtifactPathManagerWithMode(
		config_obj, opts.ClientId, opts.FlowId, opts.ArtifactName, mode)

	switch mode {
	// Event artifacts are written directly to the queue manager
	case artifact_modes.MODE_INTERNAL,
		artifact_modes.MODE_CLIENT_EVENT,
		artifact_modes.MODE_SERVER_EVENT:
		if self == nil || self.qm == nil {
			return errors.New("Filestore not initialized")
		}

		err := opts.TagRows(config_obj, rows)
		if err != nil {
			return err
		}

		err = self.qm.PushEventRows(path_manager, rows)
		if err != nil {
			return err
		}

		return nil

		// Real artifacts are written to the filestore.
	case artifact_modes.MODE_CLIENT,
		artifact_modes.MODE_SERVER:
		path, err := path_manager.GetPathForWriting()
		if err != nil {
			return err
		}

		return self.AppendToResultSet(config_obj, path, rows, opts)

	default:
		return fmt.Errorf("Invalid mode %v for artifact %v",
			mode, opts.ArtifactName)
	}
}

func (self *JournalService) Start(config_obj *config_proto.Config) error {
	logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
	logger.Info("<green>Starting</> Journal service for %v.",
		services.GetOrgName(config_obj))

	return nil
}

func NewJournalService(
	ctx context.Context,
	wg *sync.WaitGroup,
	config_obj *config_proto.Config) (services.JournalService, error) {
	// Are we running on a minion frontend? If so we try to start
	// our replication service.
	if !services.IsMaster(config_obj) {
		j, err := NewReplicationService(ctx, wg, config_obj)
		return j, err
	}

	// It is valid to have a journal service with no configured datastore:
	// 1. Watchers will never be notified.
	// 2. PushRowsToArtifact() will fail with an error.
	service := &JournalService{
		config_obj: config_obj,
		locks:      make(map[string]*sync.Mutex),
		pool: pond.NewPool(100, pond.WithContext(ctx),
			pond.WithQueueSize(2),
			pond.WithoutPanicRecovery()),
	}

	qm, err := file_store.GetQueueManager(config_obj)
	if err == nil && qm != nil {
		service.qm = qm
	}

	return service, service.Start(config_obj)
}
