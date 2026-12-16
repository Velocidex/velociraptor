/*
Velociraptor - Digging Deeper
Copyright (C) 2021 Velocidex.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/
package hunt_dispatcher

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/protobuf/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/debug"
	"www.velocidex.com/golang/velociraptor/services/hunt_manager"
	"www.velocidex.com/golang/velociraptor/services/journal"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
)

var (
	dispatcherCurrentTimestamp = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "hunt_dispatcher_last_timestamp",
		Help: "Last timestamp of most recent hunt.",
	})
)

type HuntRecord struct {
	*api_proto.Hunt

	dirty bool

	// A serialized version of the above hunt object. If not dirty the
	// serialized version is synchronized with the hunt object.
	serialized []byte
}

// The hunt dispatcher is a singleton which keeps hunt information in
// memory under lock. We can modify hunt statistics, query for
// applicable hunts etc. Hunts are flushed to disk periodically and
// read from disk when new hunts are created.
type HuntDispatcher struct {
	config_obj *config_proto.Config

	mu sync.Mutex

	uuid int64

	// Set to true for the master's hunt dispatcher. On the master
	// node the dispatcher has more responsibility.
	I_am_master bool

	Store HuntStorageManager
}

func (self *HuntDispatcher) GetLastTimestamp() uint64 {
	return self.Store.GetLastTimestamp()
}

// When a new hunt is started, we need to inform the hunt manager
// about all clients currently directly connected to us. The hunt
// manager may decide to schedule the hunt on these clients.
func (self *HuntDispatcher) participateAllConnectedClients(
	ctx context.Context,
	config_obj *config_proto.Config, hunt_id string) error {

	notifier, err := services.GetNotifier(config_obj)
	if err != nil {
		return err
	}
	journal, err := services.GetJournal(config_obj)
	if err != nil {
		return err
	}

	for _, c := range notifier.ListClients() {
		if !strings.HasPrefix(c, "C.") {
			continue
		}

		// Notify the hunt manager about the new client
		journal.PushRowsToArtifactAsync(ctx, config_obj,
			ordereddict.NewDict().
				Set("HuntId", hunt_id).
				Set("ClientId", c),
			artifacts.HUNT_PARTICIPATION.
				WithSuperUser().WithFrom(hunt_id))
	}

	return nil
}

// Applies a callback on all hunts. The callback is not allowed to
// modify the hunts since it is getting a copy of the hunt object.
func (self *HuntDispatcher) ApplyFuncOnHunts(
	ctx context.Context,
	options services.HuntSearchOptions,
	hunt_options services.GetHuntOptions,
	cb func(hunt *api_proto.Hunt) error) error {
	return self.Store.ApplyFuncOnHunts(ctx, options, hunt_options, cb)
}

func (self *HuntDispatcher) GetHunt(
	ctx context.Context,
	hunt_options services.GetHuntOptions,
	hunt_id string) (*api_proto.Hunt, bool) {
	hunt, err := self.Store.GetHunt(ctx, hunt_options, hunt_id)
	if err != nil {
		return nil, false
	}

	if hunt.Stats == nil {
		hunt.Stats = &api_proto.HuntStats{}
	}

	hunt.Stats.AvailableDownloads, _ = availableHuntDownloadFiles(
		ctx, self.config_obj, hunt_id)

	// Normalize the hunt object
	FindCollectedArtifacts(ctx, self.config_obj, hunt)

	return hunt, true
}

// Modify the hunt object under lock and also inform all other
// dispatchers about the new state. This function can only be called
// on the Master node! Other nodes may not modify any underlying data
// and must send mutations instead.
func (self *HuntDispatcher) ModifyHuntObject(
	ctx context.Context, hunt_id string,
	hunt_options services.GetHuntOptions,
	cb func(hunt *api_proto.Hunt) services.HuntModificationAction) services.HuntModificationAction {

	return self.Store.ModifyHuntObject(ctx, hunt_id, hunt_options,
		func(hunt_record *HuntRecord) services.HuntModificationAction {
			if hunt_record == nil || hunt_record.Hunt == nil {
				return services.HuntUnmodified
			}

			// Call the callback to see if we need to change this
			// hunt.
			modification := cb(hunt_record.Hunt)
			switch modification {
			case services.HuntUnmodified:
				return services.HuntUnmodified

			case services.HuntTriggerParticipation:
				// Relay the new update to all other hunt dispatchers.
				journal, err := services.GetJournal(self.config_obj)
				if err == nil {
					hunt_copy := proto.Clone(hunt_record.Hunt).(*api_proto.Hunt)
					incVersion(hunt_copy)

					// Make sure these are pushed out ASAP to the
					// other dispatchers.
					_ = journal.PushRowsToArtifact(ctx, self.config_obj,
						[]*ordereddict.Dict{
							ordereddict.NewDict().
								Set("HuntId", hunt_record.HuntId).
								Set("Hunt", hunt_copy).
								Set("TriggerParticipation", true),
						},
						artifacts.HUNT_UPDATE.
							WithSuperUser().WithFrom(hunt_id))
				}
				return services.HuntTriggerParticipation

				// If the hunt is modified inform the minions immediately.
			case services.HuntPropagateChanges, services.HuntFlushToDatastore:
				// Relay the new update to all other hunt dispatchers.
				journal, err := services.GetJournal(self.config_obj)
				if err == nil {
					hunt_copy := proto.Clone(hunt_record.Hunt).(*api_proto.Hunt)

					// Increment the hunt version
					incVersion(hunt_copy)

					// Make sure these are pushed out ASAP to the
					// other dispatchers.
					_ = journal.PushRowsToArtifact(ctx, self.config_obj,
						[]*ordereddict.Dict{
							ordereddict.NewDict().
								Set("HuntId", hunt_record.HuntId).
								Set("Hunt", hunt_copy),
						},
						artifacts.HUNT_UPDATE.
							WithSuperUser().WithFrom(hunt_id))
				}
				return modification

			default:
				return modification
			}
		})
}

func (self *HuntDispatcher) Close(ctx context.Context) {
	self.mu.Lock()
	defer self.mu.Unlock()

	self.Store.Close(ctx)
}

func (self *HuntDispatcher) checkForExpiry(
	ctx context.Context, config_obj *config_proto.Config) {
	if self.I_am_master {
		// Check if the hunt is expired and adjust its state if so
		now := uint64(utils.GetTime().Now().UnixNano() / 1000)

		var mutations []*api_proto.HuntMutation

		// Collect mutations as quickly as possible to minimize locks.
		_ = self.ApplyFuncOnHunts(ctx, services.OnlyRunningHunts,
			services.GetHuntOptions{Request: false},
			func(hunt_obj *api_proto.Hunt) error {
				if hunt_obj.State == api_proto.Hunt_RUNNING &&
					now > hunt_obj.Expires {

					mutations = append(mutations,
						&api_proto.HuntMutation{
							HuntId: hunt_obj.HuntId,
							State:  api_proto.Hunt_STOPPED,
							Stats:  &api_proto.HuntStats{Stopped: true},
						})
				}
				return nil
			})

		for _, m := range mutations {
			// Even if we fail to stop one hunt, keep going to
			// try to stop the others.
			_ = self.MutateHunt(ctx, config_obj, m)
		}
	}
}

// Check for new hunts from the datastore. The master frontend will
// also flush updated hunt records to the datastore.
func (self *HuntDispatcher) Refresh(
	ctx context.Context, config_obj *config_proto.Config,
	force bool) error {

	// Load the hunt store before checking for expiry
	err := self.Store.Refresh(ctx, config_obj, force)
	if err != nil {
		return err
	}

	self.checkForExpiry(ctx, config_obj)

	return nil
}

func (self *HuntDispatcher) GetTags(ctx context.Context) []string {
	return self.Store.GetTags(ctx)
}

func (self *HuntDispatcher) CreateHunt(
	ctx context.Context,
	config_obj *config_proto.Config,
	acl_manager vql_subsystem.ACLManager,
	hunt *api_proto.Hunt) (*api_proto.Hunt, error) {

	// Make a local copy so we can modify it safely.
	hunt, _ = proto.Clone(hunt).(*api_proto.Hunt)

	if hunt.Stats == nil {
		hunt.Stats = &api_proto.HuntStats{}
	}

	if hunt.HuntId == "" {
		hunt.HuntId = GetNewHuntId()
	}

	if hunt.StartRequest == nil || hunt.StartRequest.Artifacts == nil {
		return nil, errors.New("No artifacts to collect.")
	}

	// This is a private field - do not allow the caller to set it.
	hunt.StartRequest.CompiledCollectorArgs = nil

	if hunt.CreateTime == 0 {
		hunt.CreateTime = uint64(utils.GetTime().Now().UTC().UnixNano() / 1000)
	}
	if hunt.Expires == 0 {
		default_expiry := config_obj.Defaults.HuntExpiryHours
		if default_expiry == 0 {
			default_expiry = 7 * 24
		}
		hunt.Expires = uint64(utils.GetTime().Now().Add(
			time.Duration(default_expiry)*time.Hour).
			UTC().UnixNano() / 1000)
	}

	if hunt.Expires < hunt.CreateTime {
		return nil, errors.New("Hunt expiry is in the past!")
	}

	// Reject a condition the hunt manager can not evaluate cheaply
	// or at all, such as an invalid regular expression or a metadata
	// key that is not indexed.
	_, err := hunt_manager.ValidateHuntCondition(config_obj, hunt.Condition)
	if err != nil {
		return nil, err
	}

	// Set the artifacts information in the hunt object itself.
	hunt.Artifacts = hunt.StartRequest.Artifacts
	hunt.ArtifactSources = []string{}
	for _, artifact := range hunt.StartRequest.Artifacts {
		for _, source := range GetArtifactSources(ctx, config_obj, artifact) {
			hunt.ArtifactSources = append(
				hunt.ArtifactSources, path.Join(artifact, source))
		}
	}

	manager, err := services.GetRepositoryManager(config_obj)
	if err != nil {
		return nil, err
	}

	repository, err := manager.GetGlobalRepository(config_obj)
	if err != nil {
		return nil, err
	}

	// Compile the start request and store it in the hunt. We will
	// use this compiled version to launch all other flows from
	// this hunt rather than re-compile the artifact each
	// time. This ensures that if the artifact definition is
	// changed after this point, the hunt will continue to
	// schedule consistent VQL on the clients.
	launcher, err := services.GetLauncher(config_obj)
	if err != nil {
		return nil, err
	}

	compiled, err := launcher.CompileCollectorArgs(
		ctx, config_obj, acl_manager, repository,
		services.CompilerOptions{
			ObfuscateNames: true,
		},
		hunt.StartRequest)
	if err != nil {
		return nil, err
	}

	// Set the collection ID already on the hunt request - all flows
	// from this hunt will have the same flow id.
	hunt.StartRequest.FlowId = utils.CreateFlowIdFromHuntId(hunt.HuntId)
	hunt.StartRequest.CompiledCollectorArgs = compiled
	hunt.StartRequest.Creator = hunt.Creator

	// We allow our caller to determine if hunts are created in
	// the running state or the paused state.
	if hunt.State == api_proto.Hunt_UNSET {
		hunt.State = api_proto.Hunt_PAUSED

		// If we are creating the hunt in the running state
		// set it started.
	} else if hunt.State == api_proto.Hunt_RUNNING {
		hunt.StartTime = hunt.CreateTime
	}

	err = self.Store.SetHunt(ctx, hunt)
	if err != nil {
		return nil, fmt.Errorf(
			"While writing hunt %v: %w", hunt.HuntId, err)
	}

	_, err = self.Store.FlushIndex(ctx)
	if err != nil {
		return nil, fmt.Errorf(
			"While flushing hunt index for %v: %w", hunt.HuntId, err)
	}

	row := ordereddict.NewDict().
		Set("Timestamp", utils.GetTime().Now().UTC().Unix()).
		Set("Hunt", hunt)

	journal, err := services.GetJournal(config_obj)
	if err != nil {
		return nil, err
	}

	err = journal.PushRowsToArtifact(ctx, config_obj,
		[]*ordereddict.Dict{row},
		artifacts.HUNT_CREATION.
			WithSuperUser().
			WithFrom(hunt.Creator))
	if err != nil {
		return nil, err
	}

	// Notify minions if the hunt is already active as they will need
	// to participate clients in it immediately.
	if hunt.State == api_proto.Hunt_RUNNING {
		err = journal.PushRowsToArtifact(ctx, self.config_obj,
			[]*ordereddict.Dict{
				ordereddict.NewDict().
					Set("HuntId", hunt.HuntId).
					Set("Hunt", hunt).
					Set("TriggerParticipation", true),
			},
			artifacts.HUNT_UPDATE.
				WithSuperUser().WithFrom(hunt.Creator))
	}

	return hunt, nil
}

func (self *HuntDispatcher) WriteProfile(
	ctx context.Context, scope vfilter.Scope,
	output_chan chan vfilter.Row) {
	self.Store.WriteProfile(ctx, scope, output_chan)
}

func (self *HuntDispatcher) StartRefresh(
	ctx context.Context,
	wg *sync.WaitGroup,
	config_obj *config_proto.Config) error {

	// On the client we register a dummy dispatcher since
	// there is nothing to sync from.
	if config_obj.Datastore == nil {
		return nil
	}

	// Initialize the storage manager from the index if possible. Done
	// inline to avoid races with startup.
	logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
	n, err := self.Store.LoadHuntsFromIndex(ctx, config_obj)
	if err != nil && self.I_am_master {
		logger.Info("<green>Hunt dispatchers</> Missing initial hunt index - will rebuild.")
	}
	self.Debug("StartRefresh: LoadHuntsFromIndex %v (%v)", n, err)

	// flush the hunts periodically
	wg.Add(1)
	go func() {
		defer wg.Done()

		// This could take a long time for startup but we don't have a
		// choice.
		if err != nil || n == 0 {
			stats, err := self.Store.LoadHuntsFromDatastore(ctx, config_obj, FORCE_REFRESH)
			if err != nil {
				return
			}
			self.Debug("StartRefresh: LoadHuntsFromDatastore %v (%v)",
				json.MustMarshalString(stats), err)

			// Flush the index immediately
			_, err = self.Store.FlushIndex(ctx)
			if err != nil {
				return
			}

		}

		refresh := HuntDispatcherRefresh(config_obj)

		logger.Info("<green>Starting</> Hunt Dispatcher Service for %v.",
			services.GetOrgName(config_obj))

		for {
			select {
			case <-ctx.Done():
				// Give at most 10 seconds for shutdown.
				ctx, cancel := utils.WithTimeoutCause(
					context.Background(), 10*time.Second,
					errors.New("HuntDispatcher: deadline reached shutting down"))
				defer cancel()
				self.Close(ctx)
				return

			case <-time.After(utils.Jitter(refresh)):
				// Re-read the hunts from the data store.
				err := self.Refresh(ctx, config_obj, FORCE_REFRESH)
				if err != nil {
					logger.Error("Unable to sync hunts: %v", err)
				}
			}
		}
	}()

	return journal.WatchQueueWithCB(ctx, config_obj, wg,
		artifacts.HUNT_UPDATE, "HuntDispatcher",
		self.ProcessUpdate)
}

func MakeHuntDispatcher(config_obj *config_proto.Config) *HuntDispatcher {
	return &HuntDispatcher{
		config_obj:  config_obj,
		uuid:        utils.GetGUID(),
		I_am_master: services.IsMaster(config_obj),
		Store:       NewHuntStorageManagerImpl(config_obj),
	}
}

func NewHuntDispatcher(
	ctx context.Context,
	wg *sync.WaitGroup,
	config_obj *config_proto.Config) (services.IHuntDispatcher, error) {

	res := MakeHuntDispatcher(config_obj)

	debug.RegisterProfileWriter(debug.ProfileWriterInfo{
		Name:          "Hunt Dispatcher " + utils.GetOrgId(config_obj),
		Description:   "The hunt dispatcher maintain hunt information.",
		ProfileWriter: res.WriteProfile,
		Categories:    []string{"Org", services.GetOrgName(config_obj), "Services"},
	})

	return res, res.StartRefresh(ctx, wg, config_obj)
}

var (
	NextHuntIdForTests string
)

func SetHuntIdForTests(id string) {
	NextHuntIdForTests = id
}

func GetNewHuntId() string {
	if NextHuntIdForTests != "" {
		result := NextHuntIdForTests
		NextHuntIdForTests = ""
		return result
	}

	buf := make([]byte, 8)
	_, _ = rand.Read(buf)

	binary.BigEndian.PutUint32(buf, uint32(utils.GetTime().Now().Unix()))
	result := base32.HexEncoding.EncodeToString(buf)[:13]

	return constants.HUNT_PREFIX + result
}

func HuntDispatcherRefresh(config_obj *config_proto.Config) time.Duration {
	if config_obj.Defaults != nil &&
		config_obj.Defaults.HuntDispatcherRefreshSec > 0 {
		return time.Duration(config_obj.Defaults.HuntDispatcherRefreshSec) * time.Second
	}

	// By default refresh every 10 minutes
	return 10 * time.Minute
}

func init() {
	json.RegisterCustomEncoder(&api_proto.Hunt{}, json.MarshalHuntProtobuf)
}
