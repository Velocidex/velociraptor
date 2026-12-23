package result_sets

import (
	"fmt"
	"sync"
	"sync/atomic"

	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/file_store/path_specs"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/utils"
)

func tempPathForAtomicWrite(log_path api.FSPathSpec) api.FSPathSpec {
	components := utils.CopySlice(log_path.Components())
	if len(components) == 0 {
		components = []string{fmt.Sprintf(".tmp.%d", utils.GetId())}
	} else {
		last := len(components) - 1
		components[last] = fmt.Sprintf(".%s.tmp.%d", components[last], utils.GetId())
	}

	var tmp api.FSPathSpec
	if log_path.IsSafe() {
		tmp = path_specs.NewSafeFilestorePath(components...)
	} else {
		tmp = path_specs.NewUnsafeFilestorePath(components...)
	}
	return tmp.SetType(log_path.Type())
}

func commitAtomicResultSet(
	file_store_factory api.FileStore,
	tmp_path, dest_path api.FSPathSpec) error {

	err := file_store_factory.Move(tmp_path, dest_path)
	if err != nil {
		return err
	}

	err = file_store_factory.Move(
		tmp_path.SetType(api.PATH_TYPE_FILESTORE_JSON_INDEX),
		dest_path.SetType(api.PATH_TYPE_FILESTORE_JSON_INDEX))
	if err != nil {
		return err
	}

	tmp_chunk := tmp_path.SetType(api.PATH_TYPE_FILESTORE_CHUNK_INDEX)
	dest_chunk := dest_path.SetType(api.PATH_TYPE_FILESTORE_CHUNK_INDEX)
	if _, stat_err := file_store_factory.StatFile(tmp_chunk); stat_err == nil {
		err = file_store_factory.Move(tmp_chunk, dest_chunk)
		if err != nil {
			return err
		}
	} else {
		_ = file_store_factory.Delete(dest_chunk)
	}

	return nil
}

// makeAtomicWrite allocates a sibling staging path in the same directory as
// log_path (ensuring same-filesystem atomic os.Rename even when temp/ is on a
// separate mount) and binds commit into the completion path.
//
// For async completions, commit is captured directly in writer_completion so
// it runs after all staged files finish flushing. For utils.SyncCompleter,
// the sentinel is preserved verbatim so backing stores still flush
// synchronously on Close(), and sync_commit is returned for the wrapper to
// invoke immediately after Close().
func makeAtomicWrite(
	file_store_factory api.FileStore,
	log_path api.FSPathSpec,
	completion func()) (
	write_path api.FSPathSpec,
	writer_completion func(),
	sync_commit func() error,
	ready *atomic.Bool) {

	write_path = tempPathForAtomicWrite(log_path)
	ready = &atomic.Bool{}

	commit := func() error {
		return commitAtomicResultSet(file_store_factory, write_path, log_path)
	}

	if utils.CompareFuncs(completion, utils.SyncCompleter) {
		return write_path, completion, commit, ready
	}

	writer_completion = func() {
		if !ready.Load() {
			return
		}
		_ = commit()
		if completion != nil && !utils.CompareFuncs(completion, utils.BackgroundWriter) {
			completion()
		}
	}

	return write_path, writer_completion, nil, ready
}

type atomicResultSetWriter struct {
	ResultSetWriter
	once   sync.Once
	commit func() error
}

func (self *atomicResultSetWriter) Close() {
	self.once.Do(func() {
		self.ResultSetWriter.Close()
		if self.commit != nil {
			_ = self.commit()
		}
	})
}

// NewAtomicResultSetWriter writes a full replacement result set to temporary
// staging files in the same directory and moves them into place only after all
// staged data and indexes have been written and flushed.
//
// It delegates directly to NewResultSetWriter so Factory implementations do
// not need to implement an additional method.
func NewAtomicResultSetWriter(
	file_store_factory api.FileStore,
	log_path api.FSPathSpec,
	opts *json.EncOpts,
	completion func()) (ResultSetWriter, error) {

	if utils.IsNil(log_path) {
		return NewResultSetWriter(
			file_store_factory, log_path, opts, completion, TruncateMode)
	}

	write_path, writer_completion, sync_commit, ready := makeAtomicWrite(
		file_store_factory, log_path, completion)

	// Truncate the staging files so even an empty (0-row) write guarantees the
	// backing files exist on async stores before the atomic move runs.
	writer, err := NewResultSetWriter(
		file_store_factory, write_path, opts, writer_completion, TruncateMode)
	if err != nil {
		_ = file_store_factory.Delete(write_path)
		_ = file_store_factory.Delete(write_path.SetType(api.PATH_TYPE_FILESTORE_JSON_INDEX))
		return nil, err
	}

	ready.Store(true)

	if sync_commit != nil {
		return &atomicResultSetWriter{
			ResultSetWriter: writer,
			commit:          sync_commit,
		}, nil
	}

	return writer, nil
}
