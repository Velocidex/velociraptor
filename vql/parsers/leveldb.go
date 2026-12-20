package parsers

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	leveldb_parser "github.com/Velocidex/go-leveldb/parser"
	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/utils/files"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

const (
	maxLevelDBLoggedWarnings = 100
	maxLevelDBSymlinkHops    = 8
)

var errLevelDBMaxRecords = errors.New("leveldb: max_records limit reached")

type LevelDBPluginArgs struct {
	Filename      *accessors.OSPath `vfilter:"required,field=file,doc=The path to the LevelDB store directory or single table/WAL file."`
	Accessor      string            `vfilter:"optional,field=accessor,doc=The accessor to use."`
	ActiveOnly    bool              `vfilter:"optional,field=active_only,doc=Emit only active records (Status Live or Indeterminate) before applying max_records."`
	Raw           bool              `vfilter:"optional,field=raw,doc=Emit physical records in a single pass without MANIFEST or sequence reconciliation."`
	SkipOrphans   bool              `vfilter:"optional,field=skip_orphans,doc=Skip unreferenced .ldb/.sst/.log files not listed in the active MANIFEST."`
	SkipChecksums bool              `vfilter:"optional,field=skip_checksums,doc=Skip CRC32C verification on WAL frames and SSTable blocks."`
	MaxRecords    uint64            `vfilter:"optional,field=max_records,doc=Maximum number of records to emit (0 means unlimited)."`
}

type LevelDBPlugin struct{}

func (self LevelDBPlugin) Call(
	ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) <-chan vfilter.Row {
	output_chan := make(chan vfilter.Row)

	go func() {
		defer close(output_chan)
		defer utils.RecoverVQL(scope)
		defer vql_subsystem.RegisterMonitor(ctx, "leveldb", args)()

		arg := &LevelDBPluginArgs{}
		err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
		if err != nil {
			scope.Log("ERROR:leveldb: %v", err)
			return
		}

		accessor, err := accessors.GetAccessor(arg.Accessor, scope)
		if err != nil {
			scope.Log("ERROR:leveldb: %v", err)
			return
		}

		var logged_warnings, suppressed_warnings int
		defer func() {
			if suppressed_warnings > 0 {
				scope.Log("WARN:leveldb: %d additional format warnings suppressed", suppressed_warnings)
			}
		}()

		opts := leveldb_parser.Options{
			RawOnly:       arg.Raw,
			SkipOrphans:   arg.SkipOrphans,
			SkipChecksums: arg.SkipChecksums,
			OnWarning: func(w leveldb_parser.Warning) {
				logged_warnings++
				if logged_warnings <= maxLevelDBLoggedWarnings {
					scope.Log("WARN:leveldb: %s (%s@%d): %s",
						w.Code,
						strings.ToValidUTF8(w.File, "\ufffd"),
						w.Offset,
						strings.ToValidUTF8(w.Msg, "\ufffd"))
					return
				}
				suppressed_warnings++
			},
		}

		target_path, target_stat, is_dir, err := resolveLevelDBTarget(accessor, arg.Filename)
		if err != nil {
			scope.Log("ERROR:leveldb: %v", err)
			return
		}

		active_only := arg.ActiveOnly
		if active_only && (arg.Raw || !is_dir) {
			scope.Log("WARN:leveldb: active_only ignored for raw or single-file scan")
			active_only = false
		}

		var emitted uint64
		emit := func(rec leveldb_parser.Record) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if active_only &&
				rec.Status != leveldb_parser.StatusLive &&
				rec.Status != leveldb_parser.StatusIndeterminate {
				return nil
			}
			if arg.MaxRecords > 0 && emitted >= arg.MaxRecords {
				scope.Log("WARN:leveldb: truncated output after max_records=%d", arg.MaxRecords)
				return errLevelDBMaxRecords
			}
			emitted++

			row := leveldbRecordToDict(rec)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case output_chan <- row:
				return nil
			}
		}

		if is_dir {
			store := &levelDBStore{
				accessor: accessor,
				root:     target_path,
				by_name:  make(map[string]accessors.FileInfo),
			}
			_, err = leveldb_parser.WalkStore(ctx, store, opts, emit)
		} else {
			if target_stat == nil || !isRegularStoreEntry(target_stat) {
				scope.Log("ERROR:leveldb: refusing non-regular file %s", target_path)
				return
			}
			var fh leveldb_parser.FileHandle
			var size int64
			fh, size, err = openLevelDBFile(accessor, target_path, target_stat.Size())
			if err != nil {
				scope.Log("ERROR:leveldb: %v", err)
				return
			}
			defer fh.Close()

			err = leveldb_parser.ScanFile(
				ctx, fh, size, target_path.Basename(), opts, emit)
		}

		if err != nil && !errors.Is(err, errLevelDBMaxRecords) && ctx.Err() == nil {
			scope.Log("ERROR:leveldb: %v", err)
		}
	}()

	return output_chan
}

func (self LevelDBPlugin) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name: "leveldb",
		Doc: "Parse records from a LevelDB store directory or single table/WAL file. " +
			"Emits Live, Deleted, Superseded, Orphaned, Indeterminate, or Unclassified records; " +
			"set active_only=TRUE (Live and Indeterminate) or filter with WHERE Status = 'Live' for active entries.",
		ArgType: type_map.AddType(scope, &LevelDBPluginArgs{}),
		Metadata: vql_subsystem.VQLMetadata().
			Permissions(acls.FILESYSTEM_READ).Build(),
		Version: 2,
	}
}

func leveldbRecordToDict(rec leveldb_parser.Record) *ordereddict.Dict {
	val := ""
	var key_hex, value_hex interface{}
	if !utf8.Valid(rec.Key) {
		key_hex = hex.EncodeToString(rec.Key)
	}
	if rec.Type != leveldb_parser.RecordTypeDeletion && len(rec.Value) > 0 {
		val = string(rec.Value)
		if !utf8.Valid(rec.Value) {
			value_hex = hex.EncodeToString(rec.Value)
		}
	}

	var level interface{}
	if rec.InManifest && rec.Level >= 0 {
		level = rec.Level
	}

	return ordereddict.NewDict().
		Set("Key", string(rec.Key)).
		Set("Value", val).
		Set("KeyHex", key_hex).
		Set("ValueHex", value_hex).
		Set("Status", string(rec.Status)).
		Set("Type", rec.Type.String()).
		Set("Sequence", rec.Sequence).
		Set("SequenceValid", rec.SequenceValid).
		Set("File", rec.File).
		Set("FileNumber", rec.FileNumber).
		Set("Offset", rec.Offset).
		Set("BatchIndex", rec.BatchIndex).
		Set("Level", level).
		Set("InManifest", rec.InManifest).
		Set("CRCValid", rec.CRCValid)
}

func resolveLevelDBTarget(
	accessor accessors.FileSystemAccessor,
	filename *accessors.OSPath) (
	resolved_path *accessors.OSPath,
	resolved_stat accessors.FileInfo,
	is_dir bool,
	err error) {

	stat, stat_err := accessor.LstatWithOSPath(filename)
	if stat_err != nil {
		// Virtual mount roots (such as zip-on-ntfs remappings) may omit a
		// synthetic Lstat entry while listing directory children.
		if entries, err := accessor.ReadDirWithOSPath(filename); err == nil && len(entries) > 0 {
			return filename, nil, true, nil
		}
		return filename, nil, false, stat_err
	}

	if stat.IsDir() {
		return filename, stat, true, nil
	}
	if !stat.IsLink() {
		return filename, stat, false, nil
	}

	// Un-remapped native OS accessors implement RawFileAPIAccessor; VirtualFilesystemAccessor
	// (dead-disk remapping) does not, avoiding host-namespace escape while resolving
	// relative ".." symlinks that OSPath.Parse strips.
	if raw_accessor, ok := accessor.(accessors.RawFileAPIAccessor); ok {
		raw_path, err := raw_accessor.GetUnderlyingAPIFilename(filename)
		if err != nil {
			return filename, nil, false, err
		}
		eval_path, err := filepath.EvalSymlinks(raw_path)
		if err != nil {
			return filename, nil, false, err
		}
		parsed, err := accessor.ParsePath(eval_path)
		if err != nil {
			return filename, nil, false, err
		}
		stat, err = accessor.LstatWithOSPath(parsed)
		if err != nil {
			return filename, nil, false, err
		}
		return parsed, stat, stat.IsDir(), nil
	}

	cur_path := filename
	cur_stat := stat
	for hop := 0; hop < maxLevelDBSymlinkHops && cur_stat.IsLink(); hop++ {
		link_target, err := cur_stat.GetLink()
		if err != nil {
			if entries, dir_err := accessor.ReadDirWithOSPath(cur_path); dir_err == nil && len(entries) > 0 {
				return cur_path, cur_stat, true, nil
			}
			return cur_path, nil, false, err
		}

		next_stat, err := accessor.LstatWithOSPath(link_target)
		if err != nil {
			return link_target, nil, false, err
		}
		if next_stat.IsDir() {
			return link_target, next_stat, true, nil
		}
		cur_path = link_target
		cur_stat = next_stat
	}

	if cur_stat.IsLink() {
		return cur_path, nil, false, errors.New("leveldb: too many levels of symbolic links")
	}
	return cur_path, cur_stat, false, nil
}

func isRegularStoreEntry(fi accessors.FileInfo) bool {
	if fi == nil || fi.IsDir() || fi.IsLink() {
		return false
	}
	return fi.Mode().IsRegular()
}

func isFlatStoreFilename(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\")
}

type levelDBStore struct {
	accessor accessors.FileSystemAccessor
	root     *accessors.OSPath
	by_name  map[string]accessors.FileInfo
}

func (self *levelDBStore) ListFiles() ([]leveldb_parser.FileEntry, error) {
	entries, err := self.accessor.ReadDirWithOSPath(self.root)
	if err != nil {
		return nil, err
	}

	clear(self.by_name)
	out := make([]leveldb_parser.FileEntry, 0, len(entries))
	for _, fi := range entries {
		if !isRegularStoreEntry(fi) {
			continue
		}
		name := fi.Name()
		if !isFlatStoreFilename(name) {
			continue
		}
		// Zip archives may contain duplicate entries for the same filename.
		if _, dup := self.by_name[name]; dup {
			continue
		}
		self.by_name[name] = fi
		out = append(out, leveldb_parser.FileEntry{
			Name: name,
			Size: fi.Size(),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (self *levelDBStore) Open(name string) (leveldb_parser.FileHandle, int64, error) {
	// MANIFEST and CURRENT names come from untrusted store data, so only
	// regular files discovered by ListFiles may be opened.
	fi, ok := self.by_name[name]
	if !ok {
		return nil, 0, fmt.Errorf("leveldb: store entry %q not found", name)
	}
	return openLevelDBFile(self.accessor, fi.OSPath(), fi.Size())
}

func isLiveRefreshTarget(name string) bool {
	return strings.EqualFold(name, "CURRENT") ||
		strings.HasPrefix(strings.ToUpper(name), "MANIFEST-") ||
		strings.HasSuffix(strings.ToLower(name), ".log")
}

func refreshLiveSize(
	accessor accessors.FileSystemAccessor,
	fd accessors.ReadSeekCloser,
	target_path *accessors.OSPath,
	size int64) int64 {

	if !isLiveRefreshTarget(target_path.Basename()) {
		return size
	}
	if st, ok := fd.(interface{ Stat() (os.FileInfo, error) }); ok {
		if info, err := st.Stat(); err == nil &&
			info.Mode().IsRegular() && info.Size() >= 0 {
			return info.Size()
		}
		return size
	}
	if info, err := accessor.LstatWithOSPath(target_path); err == nil &&
		isRegularStoreEntry(info) && info.Size() >= 0 {
		return info.Size()
	}
	return size
}

func openLevelDBFile(
	accessor accessors.FileSystemAccessor,
	target_path *accessors.OSPath,
	size int64) (leveldb_parser.FileHandle, int64, error) {

	fd, err := accessor.OpenWithOSPath(target_path)
	if err != nil {
		return nil, 0, err
	}

	// Refresh live byte length only for mutable store files (.log, CURRENT,
	// MANIFEST-*), using the open handle's Stat() when available and falling
	// back to accessor.LstatWithOSPath for wrapped or virtual accessors.
	// Immutable SSTables (.ldb/.sst) locate their 48-byte footer at size-48,
	// so preserving the caller's entry size keeps footer offsets stable.
	size = refreshLiveSize(accessor, fd, target_path, size)

	track_path := target_path.String()
	files.Add(track_path)

	return &levelDBFileHandle{
		r:          strictLevelDBReaderAt{r: leveldb_parser.NewSeekReaderAt(fd)},
		closer:     fd,
		track_path: track_path,
	}, size, nil
}

// strictLevelDBReaderAt loops across short page reads from paged accessors.
type strictLevelDBReaderAt struct {
	r io.ReaderAt
}

func (self strictLevelDBReaderAt) ReadAt(p []byte, off int64) (int, error) {
	total := 0
	for total < len(p) {
		n, err := self.r.ReadAt(p[total:], off+int64(total))
		total += n
		if err != nil {
			if total == len(p) && errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
		if n == 0 {
			return total, io.EOF
		}
	}
	return total, nil
}

type levelDBFileHandle struct {
	r          io.ReaderAt
	closer     io.Closer
	track_path string
	closed     bool
}

func (self *levelDBFileHandle) ReadAt(p []byte, off int64) (int, error) {
	return self.r.ReadAt(p, off)
}

func (self *levelDBFileHandle) Close() error {
	if self.closed {
		return nil
	}
	self.closed = true
	files.Remove(self.track_path)
	return self.closer.Close()
}

func init() {
	vql_subsystem.RegisterPlugin(&LevelDBPlugin{})
}
