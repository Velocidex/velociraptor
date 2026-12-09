package hunt_dispatcher

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alitto/pond/v2"
	"google.golang.org/protobuf/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/vfilter"
)

var (
	// Previous versions allows hunts to be archived. We now refuse to
	// load such old hunts so we emit this error.
	ArchivedHuntError = errors.New("Archived hunt")
)

type HuntIndexEntry struct {
	HuntId      string `json:"HuntId"`
	Description string `json:"Description"`
	Created     uint64 `json:"Created"`
	Started     uint64 `json:"Started"`
	Expires     uint64 `json:"Expires"`
	Creator     string `json:"Creator"`

	// The hunt object is serialized into JSON here to make it quicker
	// to write the index if nothing is changed.
	Hunt []byte `json:"Hunt"`
	Tags string `json:"Tags"`
}

type HuntStorageManager interface {
	// NOTE: This function is very slow! It should only be used by the GUI!
	ListHunts(
		ctx context.Context,
		options result_sets.ResultSetOptions,
		hunt_options services.GetHuntOptions,
		offset int64, length int64) ([]*api_proto.Hunt, int64, error)

	ApplyFuncOnHunts(
		ctx context.Context, options services.HuntSearchOptions,
		hunt_options services.GetHuntOptions,
		cb func(hunt *api_proto.Hunt) error) (res_error error)

	// Gets a copy of the hunt object
	GetHunt(ctx context.Context,
		hunt_options services.GetHuntOptions,
		hunt_id string) (*api_proto.Hunt, error)

	SetHunt(ctx context.Context, hunt *api_proto.Hunt) error

	// Remove the hunt from the local storage. On Minions we only
	// remove from the local memory cache.
	DeleteHunt(ctx context.Context, hunt_id string) error

	ModifyHuntObject(
		ctx context.Context,
		hunt_id string,
		hunt_options services.GetHuntOptions,
		cb func(hunt *HuntRecord) services.HuntModificationAction) services.HuntModificationAction

	Refresh(ctx context.Context,
		config_obj *config_proto.Config,
		force bool) error

	FlushIndex(ctx context.Context) (int, error)

	// Get the latest hunt timestamp
	GetLastTimestamp() uint64

	Close(ctx context.Context)

	GetTags(ctx context.Context) []string

	// Debug and profile.
	WriteProfile(ctx context.Context, scope vfilter.Scope,
		output_chan chan vfilter.Row)

	// Load the hunt cache from the index - this is very fast.
	LoadHuntsFromIndex(
		ctx context.Context, config_obj *config_proto.Config) (int, error)

	// Load the hunt cache from reading the database files - very slow.
	LoadHuntsFromDatastore(
		ctx context.Context,
		config_obj *config_proto.Config,

		// When set we force a rebuild even if the index is still fresh.
		force bool) (*HuntRefreshStats, error)
}

type HuntStorageManagerImpl struct {
	// This is the last timestamp of the latest hunt. At steady
	// state all clients will have run all hunts, therefore we can
	// immediately serve their foreman checks by simply comparing a
	// single number.
	// NOTE: This has to be aligned to 64 bits or 32 bit builds will break
	// https://github.com/golang/go/issues/13868
	last_timestamp uint64
	closed         int64

	mu sync.Mutex

	config_obj *config_proto.Config

	// The storage stores bare hunt objects - these do not include the
	// full request and so should be much smaller.
	hunts map[string]*HuntRecord

	// The last time the hunts map was updated.
	last_update time.Time

	I_am_master bool

	// If any of the hunt objects are dirty this will be set.
	dirty bool

	// Set when a hunt was added, updated, or deleted and the index
	// should be rebuilt before listing hunts.
	index_stale bool

	// The last time the index was flushed.
	last_flush_time time.Time

	tracker *HuntDispatcherTracker

	refresh_throttler *utils.Throttler

	uuid int64
}

func NewHuntStorageManagerImpl(
	config_obj *config_proto.Config) HuntStorageManager {

	// To limit CPU and IO we throttle the refresh operation
	refresh_rate := uint64(100)
	if config_obj.Defaults != nil &&
		config_obj.Defaults.HuntDispatcherRefreshRate > 0 {
		refresh_rate = config_obj.Defaults.HuntDispatcherRefreshRate
	}

	result := &HuntStorageManagerImpl{
		config_obj:        config_obj,
		hunts:             make(map[string]*HuntRecord),
		I_am_master:       services.IsMaster(config_obj),
		tracker:           &HuntDispatcherTracker{},
		refresh_throttler: utils.NewThrottler(refresh_rate),
		uuid:              utils.GetGUID(),
	}

	if result.I_am_master {
		backup_service, err := services.GetBackupService(config_obj)
		if err == nil {
			backup_service.Register(&HuntBackupProvider{
				config_obj: config_obj,
				store:      result,
			})
		}
	}

	return result
}

func (self *HuntStorageManagerImpl) MaybeUpdateTimestamp(t uint64) {
	self.mu.Lock()
	defer self.mu.Unlock()
	self._MaybeUpdateTimestamp(t)
}

func (self *HuntStorageManagerImpl) _MaybeUpdateTimestamp(t uint64) {
	last_ts := atomic.LoadUint64(&self.last_timestamp)
	if last_ts < t {
		dispatcherCurrentTimestamp.Set(float64(t))
		atomic.SwapUint64(&self.last_timestamp, t)
	}
}

func (self *HuntStorageManagerImpl) GetLastTimestamp() uint64 {
	return atomic.LoadUint64(&self.last_timestamp)
}

func (self *HuntStorageManagerImpl) Close(ctx context.Context) {
	atomic.SwapUint64(&self.last_timestamp, 0)
	atomic.SwapInt64(&self.closed, 1)

	// Force the index to be dumped to disk on close, so we do not
	// lose state.
	_, err := self.FlushIndex(ctx)
	if err != nil {
		logger := logging.GetLogger(self.config_obj, &logging.FrontendComponent)
		logger.Error("HuntStorageManager FlushIndex %v", err)
	}
	self.refresh_throttler.Close()
}

func (self *HuntStorageManagerImpl) ModifyHuntObject(
	ctx context.Context,
	hunt_id string,
	hunt_options services.GetHuntOptions,
	cb func(hunt *HuntRecord) services.HuntModificationAction,
) services.HuntModificationAction {
	self.mu.Lock()
	defer self.mu.Unlock()

	hunt_record, pres := self.hunts[hunt_id]
	// Hunt does not exist, just ignore it.
	if !pres ||
		hunt_record == nil ||
		hunt_record.Hunt == nil {
		return services.HuntUnmodified
	}

	modification := cb(hunt_record)

	switch modification {
	case services.HuntUnmodified:
		return services.HuntUnmodified

		// Asynchronously write to datastore later but update the in
		// memory record now.
	case services.HuntFlushToDatastoreAsync:

		// Update the hunt version
		incVersion(hunt_record.Hunt)

		hunt_record.dirty = true
		self.dirty = true

		// The hunts start time could have been modified.
		self._MaybeUpdateTimestamp(hunt_record.StartTime)

		return services.HuntUnmodified

	default: // Also handle services.HuntFlushToDatastore
		// Update the hunt object in memory and also store it in the
		// data store.
		hunt_record.dirty = true
		self.dirty = true

		// Update the hunt version
		incVersion(hunt_record.Hunt)

		// The hunts start time could have been modified.
		self._MaybeUpdateTimestamp(hunt_record.StartTime)

		err := self._SetHunt(ctx, hunt_record.Hunt)
		if err != nil {
			logger := logging.GetLogger(self.config_obj, &logging.FrontendComponent)
			logger.Error("Flushing %s to disk: %v", hunt_id, err)
			return modification
		}
		return modification
	}
}

func (self *HuntStorageManagerImpl) GetHunt(
	ctx context.Context,
	hunt_options services.GetHuntOptions,
	hunt_id string) (*api_proto.Hunt, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	hunt, pres := self.hunts[hunt_id]
	if !pres || hunt == nil {
		return nil, fmt.Errorf("%w: %v", services.HuntNotFoundError, hunt_id)
	}

	if hunt.Stats == nil {
		hunt.Stats = &api_proto.HuntStats{}
	}

	res := proto.Clone(hunt).(*api_proto.Hunt)
	if hunt_options.Request {
		db, err := datastore.GetDB(self.config_obj)
		if err != nil {
			return nil, err
		}
		request := &api_proto.Hunt{}
		hunt_path_manager := paths.NewHuntPathManager(hunt_id)
		err = db.GetSubject(self.config_obj, hunt_path_manager.Request(), request)
		if err == nil {
			res.StartRequest = request.StartRequest
		}
	}

	return res, nil
}

func (self *HuntStorageManagerImpl) SetHunt(
	ctx context.Context, hunt *api_proto.Hunt) error {
	self.mu.Lock()
	defer self.mu.Unlock()

	return self._SetHunt(ctx, hunt)
}

func (self *HuntStorageManagerImpl) _SetHunt(
	ctx context.Context, hunt *api_proto.Hunt) error {
	if hunt == nil {
		return utils.InvalidArgError
	}

	db, err := datastore.GetDB(self.config_obj)
	if err != nil {
		return err
	}

	hunt_path_manager := paths.NewHuntPathManager(hunt.HuntId)

	// Actually delete the hunt from disk. The main deletion happens
	// in the hunt_manager on the master - the hunt dispatcher just
	// needs to remove it from the local cache.
	if hunt.State == api_proto.Hunt_DELETED {
		delete(self.hunts, hunt.HuntId)
		self.dirty = true
		self.index_stale = true
		self.last_update = utils.GetTime().Now()
		return nil
	}

	// The hunts start time could have been modified - we need to
	// update ours then (and also the metrics).
	if hunt.StartTime > self.GetLastTimestamp() {
		dispatcherCurrentTimestamp.Set(float64(hunt.StartTime))
		atomic.StoreUint64(&self.last_timestamp, hunt.StartTime)
	}

	// If the hunt only have a request summary do not flush it back to
	// disk!
	if hunt.StartRequest != nil && !hunt.StartRequest.Summary {
		// Split the hunt object into request and hunt object
		hunt_obj, request_obj := splitHuntObject(hunt)
		err = db.SetSubject(self.config_obj, hunt_path_manager.Request(),
			request_obj)
		if err != nil {
			return err
		}

		// Store the hunt object with the summary.
		hunt = hunt_obj
	}

	self.last_update = utils.GetTime().Now()
	self.hunts[hunt.HuntId] = &HuntRecord{
		Hunt:  hunt,
		dirty: true,
	}
	self.dirty = true
	self.index_stale = true
	self._MaybeUpdateTimestamp(hunt.StartTime)

	return db.SetSubject(
		self.config_obj, hunt_path_manager.Path(), hunt)
}

func (self *HuntStorageManagerImpl) GetTags(
	ctx context.Context) (res []string) {

	_ = self.ApplyFuncOnHunts(ctx, services.AllHunts,
		// We don't care about the request, just change the tags.
		services.GetHuntOptions{Request: false},
		func(hunt *api_proto.Hunt) error {
			if hunt != nil {
				res = append(res, hunt.Tags...)
			}

			return nil
		})

	res = utils.DeduplicateStringSlice(res)
	sort.Strings(res)
	return res
}

func (self *HuntStorageManagerImpl) getHuntsRS(
	ctx context.Context,
	options result_sets.ResultSetOptions,
	hunt_options services.GetHuntOptions) (result_sets.ResultSetReader, error) {

	hunt_path_manager := paths.NewHuntPathManager("")
	file_store_factory := file_store.GetFileStore(self.config_obj)
	rs_reader, err := result_sets.NewResultSetReaderWithOptions(
		ctx, self.config_obj, file_store_factory,
		hunt_path_manager.HuntIndex(), options)

	if !self.I_am_master {
		return rs_reader, err
	}

	// If the index is missing or too old force it to refresh anyway so
	// we always get fresh results.
	self.mu.Lock()
	defer self.mu.Unlock()

	// Check if the index is usable.

	// Index is not stale and the reader is not fresher than the last
	// update. We can use it!
	if err == nil && rs_reader != nil &&
		!self.index_stale && !rs_reader.MTime().Before(self.last_update) {
		return rs_reader, err
	}

	// Rebuild the index now.
	if rs_reader != nil {
		rs_reader.Close()
	}

	_, err = self._FlushIndex(ctx)
	if err != nil {
		return nil, err
	}

	// Reopen the index with fresh data.
	return result_sets.NewResultSetReaderWithOptions(
		ctx, self.config_obj, file_store_factory,
		hunt_path_manager.HuntIndex(), options)
}

func (self *HuntStorageManagerImpl) ListHunts(
	ctx context.Context,
	options result_sets.ResultSetOptions,
	hunt_options services.GetHuntOptions,
	offset int64, length int64) ([]*api_proto.Hunt, int64, error) {
	rs_reader, err := self.getHuntsRS(ctx, options, hunt_options)
	if err != nil {
		return nil, 0, utils.NotFoundIsOK(err)
	}

	defer rs_reader.Close()

	err = rs_reader.SeekToRow(offset)
	if errors.Is(err, io.EOF) {
		return nil, 0, nil
	}

	if err != nil {
		return nil, 0, err
	}

	// Highly optimized reader for speed.
	json_chan, err := rs_reader.JSON(ctx)
	if err != nil {
		return nil, 0, err
	}

	result := []*api_proto.Hunt{}
	for serialized := range json_chan {
		summary := &HuntIndexEntry{}
		err = json.Unmarshal(serialized, summary)
		if err != nil {
			continue
		}

		// Get the full record from memory cache
		hunt_obj, err := self.GetHunt(ctx, hunt_options, summary.HuntId)
		if err != nil {
			// Something is wrong! The index is referring to a hunt we
			// don't know about - we should re-flush to sync the index.
			self.mu.Lock()
			self.dirty = true
			self.mu.Unlock()
			continue
		}

		result = append(result, hunt_obj)
		if int64(len(result)) >= length {
			break
		}
	}

	return result, rs_reader.TotalRows(), nil
}

func (self *HuntStorageManagerImpl) LoadHuntsFromIndex(
	ctx context.Context, config_obj *config_proto.Config) (int, error) {

	self.mu.Lock()
	defer self.mu.Unlock()

	self.dirty = false
	self.index_stale = false
	self.hunts = make(map[string]*HuntRecord)

	hunt_path_manager := paths.NewHuntPathManager("")
	file_store_factory := file_store.GetFileStore(config_obj)
	rs_reader, err := result_sets.NewResultSetReaderWithOptions(
		ctx, config_obj, file_store_factory,
		hunt_path_manager.HuntIndex(), result_sets.ResultSetOptions{})
	if err != nil {
		return 0, err
	}
	defer rs_reader.Close()

	count := 0
	for row := range rs_reader.Rows(ctx) {
		serialized_b64, pres := row.GetString("Hunt")
		if !pres {
			continue
		}

		serialized, err := base64.StdEncoding.DecodeString(serialized_b64)
		if err != nil {
			continue
		}

		hunt_obj := &api_proto.Hunt{}
		err = json.Unmarshal(serialized, hunt_obj)
		if err != nil {
			continue
		}
		self.last_update = utils.GetTime().Now()
		self.hunts[hunt_obj.HuntId] = &HuntRecord{
			Hunt:       hunt_obj,
			serialized: serialized,
			dirty:      false,
		}

		self._MaybeUpdateTimestamp(hunt_obj.StartTime)
		count++
	}

	return count, nil
}

// Loads a single hunt object from disk
func (self *HuntStorageManagerImpl) LoadHuntObjFromDisk(
	ctx context.Context, config_obj *config_proto.Config,
	launcher services.Launcher, hunt_id string,
	refresh_stats *HuntRefreshStats,
	force bool) error {

	// Try to get the hunt from the cache.
	hunt_obj, err := self.GetHunt(ctx,
		services.GetHuntOptions{Request: false},
		hunt_id)

	// We don't know about this hunt, let's try to read it from disk.
	if err != nil {

		// Read all the data again from the data store.
		db, err := datastore.GetDB(config_obj)
		if err != nil {
			return err
		}

		hunt_obj = &api_proto.Hunt{
			HuntId: hunt_id,
		}

		hunt_path_manager := paths.NewHuntPathManager(hunt_obj.HuntId)
		err = db.GetSubject(config_obj, hunt_path_manager.Path(), hunt_obj)
		if err != nil {
			return err
		}

		// Ignore invalid hunts
		if hunt_obj.HuntId == "" ||
			hunt_obj.State == api_proto.Hunt_ARCHIVED {
			hunt_obj.HuntId = ""
			return ArchivedHuntError
		}

		self.UpdateHuntCache(hunt_obj)
	}

	refresh_stats.Lock()
	refresh_stats.TotalHunts++
	refresh_stats.Unlock()

	// Scan the client list to update the scheduled and errored count.
	hunt_stats, err := syncFlowTables(
		ctx, config_obj, launcher, hunt_obj.HuntId,
		refresh_stats, self.refresh_throttler, force)
	if err != nil {
		if errors.Is(err, utils.CancelledError) {
			refresh_stats.Lock()
			refresh_stats.TotalFlows += hunt_obj.Stats.TotalClientsScheduled
			refresh_stats.Unlock()
		}
		return err
	}

	refresh_stats.Lock()
	refresh_stats.TotalFlows += hunt_stats.TotalClientsScheduled
	refresh_stats.Unlock()

	// Re-fetch the hunt obj again from the cache, so we can get the
	// latest version.
	hunt_obj, err = self.GetHunt(ctx,
		services.GetHuntOptions{Request: false},
		hunt_id)
	if err != nil {
		return err
	}

	// Write to the disk only if things have changed
	if updateStats(hunt_stats, hunt_obj.Stats) {

		// Update the hunt state
		if hunt_obj.State == api_proto.Hunt_STOPPED {
			hunt_obj.Stats.Stopped = true
		}
		self.UpdateHuntCache(hunt_obj)
	}

	refresh_stats.Lock()
	refresh_stats.Duration = utils.GetTime().
		Now().Sub(refresh_stats.Time)
	refresh_stats.Unlock()

	return err
}

// Loads hunts from the datastore files. The hunt objects are written
// as discrete files in the data store and this reloads the index from
// those.
// This function is only called by the master node.
func (self *HuntStorageManagerImpl) LoadHuntsFromDatastore(
	ctx context.Context,
	config_obj *config_proto.Config,
	// When set we force a rebuild even if the index is still fresh.
	force bool) (*HuntRefreshStats, error) {

	refresh_stats := NewHuntRefreshStats("Datastore")

	self.tracker.AddRefreshStats(refresh_stats)

	// Ensure all the records are ready to read.
	err := datastore.FlushDatastore(config_obj)
	if err != nil {
		return nil, err
	}

	// Read all the data again from the data store.
	db, err := datastore.GetDB(config_obj)
	if err != nil {
		return nil, err
	}

	launcher, err := services.GetLauncher(config_obj)
	if err != nil {
		return nil, err
	}

	hunt_path_manager := paths.NewHuntPathManager("")
	hunts, err := db.ListChildren(config_obj, hunt_path_manager.HuntDirectory())
	if err != nil {
		return nil, err
	}

	pool := pond.NewPool(10,
		pond.WithContext(ctx),
		pond.WithQueueSize(2),
		pond.WithoutPanicRecovery())
	tasks := []pond.Task{}
	for _, hunt_path := range hunts {
		hunt_id := hunt_path.Base()
		if !constants.HuntIdRegex.MatchString(hunt_id) {
			continue
		}

		tasks = append(tasks, pool.Submit(func() {
			err := self.LoadHuntObjFromDisk(
				ctx, config_obj, launcher, hunt_id, refresh_stats,
				force)
			if err != nil &&
				// These errors are expected so don't report them.
				!errors.Is(err, utils.CancelledError) &&
				!errors.Is(err, utils.NotFoundError) {
				logger := logging.GetLogger(self.config_obj,
					&logging.FrontendComponent)
				logger.Debug("%v:LoadHuntObjFromDisk %v: %v",
					utils.GetOrgId(self.config_obj), hunt_id, err)
			}
		}))
	}

	for _, t := range tasks {
		err1 := t.Wait()
		if err1 != nil {
			err = err1
		}
	}
	pool.StopAndWait()

	return refresh_stats, err
}

func (self *HuntStorageManagerImpl) UpdateHuntCache(hunt_obj *api_proto.Hunt) {

	// The below should be very fast so we hold the lock over the
	// entire operation.
	self.mu.Lock()
	defer self.mu.Unlock()

	if hunt_obj.Stats == nil {
		hunt_obj.Stats = &api_proto.HuntStats{}
	}

	// Ignore archived hunts.
	if hunt_obj.State == api_proto.Hunt_ARCHIVED {
		return
	}

	old_hunt_record, pres := self.hunts[hunt_obj.HuntId]
	if !pres {
		old_hunt_record = &HuntRecord{
			Hunt:  hunt_obj,
			dirty: true,
		}
		self.dirty = true

		// The old hunt record is newer than the one to update - ignore the update.
	} else if old_hunt_record.Version > hunt_obj.Version {
		return
	}

	// Maintain the version of the old record.
	hunt_obj.Version = old_hunt_record.Version
	incVersion(hunt_obj)

	// Maintain the last timestamp as the latest hunt start time.
	self._MaybeUpdateTimestamp(hunt_obj.StartTime)

	// Assign the new hunt from disk to the hunt record in memory.
	old_hunt_record.Hunt = hunt_obj

	// Hunts read from the old datastore hunt files are marked
	// dirty so they are forced to be written to the index.
	old_hunt_record.dirty = true
	self.dirty = true

	self.hunts[hunt_obj.HuntId] = old_hunt_record
	self.index_stale = true
	self.last_update = utils.GetTime().Now()
}

// Refreshes the in memory hunt objects from the data store. This
// function is called periodically to maintain the hunt dispatchers in
// sync. Sync may be lost is messages a missed between all the hunt
// dispatchers (master and minions).
func (self *HuntStorageManagerImpl) Refresh(
	ctx context.Context, config_obj *config_proto.Config,
	force bool) error {

	// The master's in memory cache is the source of truth, we
	// periodically flush it to the index.
	if self.I_am_master {
		n, err := self.FlushIndex(ctx)
		self.Debug("Refresh: FlushIndex with %v items", n)
		return err
	}

	// Minions need to load hunts directly from the index
	// periodically in case they missed an update.
	n, err := self.LoadHuntsFromIndex(ctx, config_obj)
	self.Debug("Refresh: LoadHuntsFromIndex %v items", n)
	return err
}

// Applies a callback on all hunts. The callback is not allowed to
// modify the hunts.
func (self *HuntStorageManagerImpl) ApplyFuncOnHunts(
	ctx context.Context,
	options services.HuntSearchOptions,
	hunt_options services.GetHuntOptions,
	cb func(hunt *api_proto.Hunt) error) (res_error error) {

	self.mu.Lock()
	defer self.mu.Unlock()

	for _, record := range self.hunts {
		if options == services.OnlyRunningHunts &&
			record.State != api_proto.Hunt_RUNNING {
			continue
		}

		err := cb(record.Hunt)
		if err != nil {
			res_error = err
		}
	}

	return res_error
}

func (self *HuntStorageManagerImpl) DeleteHunt(
	ctx context.Context, hunt_id string) error {
	self.mu.Lock()
	// First remove from the local memory cache.
	delete(self.hunts, hunt_id)
	self.last_update = utils.GetTime().Now()
	self.dirty = true
	self.index_stale = true
	self.mu.Unlock()

	self.Debug("DeleteHunt: %v", hunt_id)

	// On the master we also remove the hunts from disk and flush the
	// index.
	if self.I_am_master {
		hunt_path_manager := paths.NewHuntPathManager(hunt_id)
		db, err := datastore.GetDB(self.config_obj)
		if err != nil {
			return err
		}
		_ = db.DeleteSubject(self.config_obj, hunt_path_manager.Path())
		_ = db.DeleteSubject(self.config_obj, hunt_path_manager.Request())

		file_store_factory := file_store.GetFileStore(self.config_obj)
		_ = file_store_factory.Delete(hunt_path_manager.Clients())
		_ = file_store_factory.Delete(hunt_path_manager.Clients().
			SetType(api.PATH_TYPE_FILESTORE_JSON_INDEX))

		_ = file_store_factory.Delete(hunt_path_manager.ClientErrors())
		_ = file_store_factory.Delete(hunt_path_manager.ClientErrors().
			SetType(api.PATH_TYPE_FILESTORE_JSON_INDEX))

		// Delete any notebooks etc.
		_ = datastore.RecursiveDelete(self.config_obj, db,
			hunt_path_manager.HuntDataDirectory().AsDatastorePath())

		_ = api.RecursiveDelete(file_store_factory,
			hunt_path_manager.HuntDataDirectory())

		// Delete downloads (exports)
		_ = api.RecursiveDelete(file_store_factory,
			hunt_path_manager.HuntDownloadsDirectory())

		_ = datastore.RecursiveDelete(self.config_obj, db,
			hunt_path_manager.HuntDownloadsDirectory().AsDatastorePath())

		// Delete hunt index
		_ = datastore.RecursiveDelete(self.config_obj, db,
			hunt_path_manager.HuntParticipationIndexDirectory())

		// Force the index to be dumped when we delete a hunt, so the
		// GUI can present the new list with the deleted hunt removed.
		_, err = self.FlushIndex(ctx)
		if err != nil {
			return err
		}
	}

	return nil
}

func (self *HuntStorageManagerImpl) WriteProfile(
	ctx context.Context, scope vfilter.Scope,
	output_chan chan vfilter.Row) {
	self.tracker.WriteProfile(ctx, scope, output_chan)
}

func incVersion(hunt_record *api_proto.Hunt) {
	version := hunt_record.Version
	next_version := utils.GetTime().Now().UnixNano()
	if next_version == version {
		next_version++
	}

	hunt_record.Version = next_version
}

// Merge the new stats into the old stats. Returns if the new stats
// were modified. Hunt stats can only ever increase, so we only update
// the old stats if the new stats are greater.
func updateStats(new, old *api_proto.HuntStats) (modified bool) {
	if old.TotalClientsScheduled < new.TotalClientsScheduled {
		old.TotalClientsScheduled = new.TotalClientsScheduled
		modified = true
	}

	if old.TotalUploadedBytes < new.TotalUploadedBytes {
		old.TotalUploadedBytes = new.TotalUploadedBytes
		modified = true
	}

	if old.TotalCollectedRows < new.TotalCollectedRows {
		old.TotalCollectedRows = new.TotalCollectedRows
		modified = true
	}

	if old.TotalFinishedClients < new.TotalFinishedClients {
		old.TotalFinishedClients = new.TotalFinishedClients
		modified = true
	}

	if old.TotalClientsWithErrors < new.TotalClientsWithErrors {
		old.TotalClientsWithErrors = new.TotalClientsWithErrors
		modified = true
	}

	if old.TotalClientsWithResults < new.TotalClientsWithResults {
		old.TotalClientsWithResults = new.TotalClientsWithResults
		modified = true
	}

	return modified
}
