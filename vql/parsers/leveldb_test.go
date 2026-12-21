package parsers_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/require"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/parsers"
	vfilter "www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"

	_ "www.velocidex.com/golang/velociraptor/accessors/file"
	_ "www.velocidex.com/golang/velociraptor/accessors/ntfs"
	_ "www.velocidex.com/golang/velociraptor/accessors/zip"
	_ "www.velocidex.com/golang/velociraptor/vql/common"
	_ "www.velocidex.com/golang/velociraptor/vql/functions"
)

// denyFilesystemWriteACLManager verifies that leveldb() never requests
// FILESYSTEM_WRITE permission through VQL ACL checks.
type denyFilesystemWriteACLManager struct {
	acl_managers.NullACLManager
}

func (m denyFilesystemWriteACLManager) CheckAccess(
	permission ...acls.ACL_PERMISSION) (bool, error) {
	for _, p := range permission {
		if p == acls.FILESYSTEM_WRITE {
			return false, errors.New("FILESYSTEM_WRITE denied in read-only test")
		}
	}
	return true, nil
}

func makeReadOnlyTestScope(logBuf *bytes.Buffer) vfilter.Scope {
	scope := vql_subsystem.MakeScope()
	scope.SetContext(vql_subsystem.ACL_MANAGER_VAR, denyFilesystemWriteACLManager{})
	if logBuf != nil {
		scope.SetLogger(utils.WriteLogger{Writer: logBuf})
	} else {
		scope.SetLogger(utils.WriteLogger{Writer: os.Stderr})
	}
	return scope
}

var leveldbCastagnoliTable = crc32.MakeTable(crc32.Castagnoli)

func maskLevelDBCRC(crc uint32) uint32 {
	return ((crc >> 15) | (crc << 17)) + 0xa282ead8
}

func buildLevelDBWALFrame(recordType byte, payload []byte) []byte {
	var hdr [7]byte
	crc := crc32.Update(0, leveldbCastagnoliTable, []byte{recordType})
	crc = crc32.Update(crc, leveldbCastagnoliTable, payload)
	binary.LittleEndian.PutUint32(hdr[0:4], maskLevelDBCRC(crc))
	binary.LittleEndian.PutUint16(hdr[4:6], uint16(len(payload)))
	hdr[6] = recordType
	out := make([]byte, 0, 7+len(payload))
	out = append(out, hdr[:]...)
	out = append(out, payload...)
	return out
}

func appendVarintBytes(dst []byte, b []byte) []byte {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], uint64(len(b)))
	dst = append(dst, tmp[:n]...)
	return append(dst, b...)
}

func appendVarintU64(dst []byte, v uint64) []byte {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	return append(dst, tmp[:n]...)
}

type testBatchOp struct {
	del bool
	key []byte
	val []byte
}

func buildLevelDBWriteBatch(seq uint64, ops []testBatchOp) []byte {
	buf := make([]byte, 12)
	binary.LittleEndian.PutUint64(buf[0:8], seq)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(len(ops)))
	for _, op := range ops {
		if op.del {
			buf = append(buf, 0x00)
			buf = appendVarintBytes(buf, op.key)
		} else {
			buf = append(buf, 0x01)
			buf = appendVarintBytes(buf, op.key)
			buf = appendVarintBytes(buf, op.val)
		}
	}
	return buf
}

func buildMinimalManifest(logNum, nextFileNum, lastSeq uint64) []byte {
	var edit []byte
	edit = appendVarintU64(edit, 1)
	edit = appendVarintBytes(edit, []byte("leveldb.BytewiseComparator"))
	edit = appendVarintU64(edit, 2)
	edit = appendVarintU64(edit, logNum)
	edit = appendVarintU64(edit, 3)
	edit = appendVarintU64(edit, nextFileNum)
	edit = appendVarintU64(edit, 4)
	edit = appendVarintU64(edit, lastSeq)
	return buildLevelDBWALFrame(1, edit)
}

func encodeUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:], v)
	}
	return out
}

func evalVQLRows(t *testing.T, scope vfilter.Scope, query string) []*ordereddict.Dict {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stmts, err := vfilter.MultiParse(query)
	require.NoError(t, err)
	var rows []*ordereddict.Dict
	for _, stmt := range stmts {
		ch := stmt.Eval(ctx, scope)
		for row := range ch {
			if d, ok := row.(*ordereddict.Dict); ok {
				rows = append(rows, d)
			}
		}
	}
	require.NoError(t, ctx.Err())
	return rows
}

func TestLevelDBPluginMetadataPermissions(t *testing.T) {
	scope := makeReadOnlyTestScope(nil)
	defer scope.Close()

	typeMap := types.NewTypeMap()
	info := parsers.LevelDBPlugin{}.Info(scope, typeMap)
	require.Equal(t, "leveldb", info.Name)
	require.Equal(t, 2, info.Version)

	permsAny, ok := info.Metadata.Get("permissions")
	require.True(t, ok)
	require.Equal(t, acls.FILESYSTEM_READ.String(), permsAny)
}

type trackingReadSeekCloser struct {
	accessors.ReadSeekCloser
	inFlight *atomic.Int64
	closed   atomic.Bool
}

func (t *trackingReadSeekCloser) Close() error {
	if t.closed.CompareAndSwap(false, true) {
		t.inFlight.Add(-1)
	}
	return t.ReadSeekCloser.Close()
}

type trackingZipAccessor struct {
	accessors.FileSystemAccessor
	opens    *atomic.Int64
	inFlight *atomic.Int64
}

func (a *trackingZipAccessor) New(scope vfilter.Scope) (accessors.FileSystemAccessor, error) {
	inner, err := a.FileSystemAccessor.New(scope)
	if err != nil {
		return nil, err
	}
	return &trackingZipAccessor{
		FileSystemAccessor: inner,
		opens:              a.opens,
		inFlight:           a.inFlight,
	}, nil
}

func (a *trackingZipAccessor) OpenWithOSPath(path *accessors.OSPath) (accessors.ReadSeekCloser, error) {
	fd, err := a.FileSystemAccessor.OpenWithOSPath(path)
	if err != nil {
		return nil, err
	}
	a.opens.Add(1)
	a.inFlight.Add(1)
	return &trackingReadSeekCloser{ReadSeekCloser: fd, inFlight: a.inFlight}, nil
}

func TestLevelDBOfficialSessionStorageZip(t *testing.T) {
	zipAbs, err := filepath.Abs(filepath.Join(
		"..", "..", "artifacts", "testdata", "files", "Session Storage.zip"))
	require.NoError(t, err)
	require.FileExists(t, zipAbs)

	zipSpec := fmt.Sprintf(
		`{"DelegateAccessor":"file","DelegatePath":%q,"Path":"/Session Storage"}`,
		zipAbs)

	logBuf := &bytes.Buffer{}
	scope := makeReadOnlyTestScope(logBuf)
	defer scope.Close()

	baseZip, err := accessors.GetAccessor("zip", scope)
	require.NoError(t, err)
	var opens, inFlight atomic.Int64
	dm := accessors.GetManager(scope)
	dm.Register(accessors.DescribeAccessor(&trackingZipAccessor{
		FileSystemAccessor: baseZip,
		opens:              &opens,
		inFlight:           &inFlight,
	}, accessors.AccessorDescriptor{Name: "tracking_zip_test"}))

	scope.AppendVars(ordereddict.NewDict().
		Set(constants.SCOPE_DEVICE_MANAGER, dm).
		Set("ZipStoreSpec", zipSpec))

	rows := evalVQLRows(t, scope, `
		SELECT Key, Value, Status, Type, Sequence, SequenceValid,
		       File, FileNumber, Offset, BatchIndex, Level, InManifest, CRCValid
		FROM leveldb(file=ZipStoreSpec, accessor="tracking_zip_test")
	`)
	require.Len(t, rows, 865, "logs: %s", logBuf.String())
	require.Greater(t, opens.Load(), int64(0))
	require.Zero(t, inFlight.Load(), "all opened file handles must be closed after WalkStore")

	counts := map[string]int{}
	for _, r := range rows {
		st, _ := r.GetString("Status")
		counts[st]++

		fileCol, _ := r.GetString("File")
		require.False(t, strings.ContainsAny(fileCol, "/\\"),
			"File column must be basename-only for cross-OS determinism: %q", fileCol)

		typ, _ := r.GetString("Type")
		if typ == "Deletion" {
			valAny, pres := r.Get("Value")
			require.True(t, pres)
			require.Equal(t, "", valAny,
				"Deletion tombstones must emit empty string Value so utf16() does not error on NULL")
		}
	}
	require.Equal(t, 16, counts["Live"])
	require.Equal(t, 103, counts["Superseded"])
	require.Equal(t, 746, counts["Deleted"])

	// Verify LIMIT cancels WalkStore cleanly without leaking open file handles.
	limited := evalVQLRows(t, scope, `
		SELECT Key, Status FROM leveldb(file=ZipStoreSpec, accessor="tracking_zip_test") LIMIT 3
	`)
	require.Len(t, limited, 3)
	require.Eventually(t, func() bool {
		return inFlight.Load() == 0
	}, 2*time.Second, 10*time.Millisecond, "all opened file handles must close promptly on LIMIT cancel")
}

func TestLevelDBHotTruncatedWALAndManifestFallback(t *testing.T) {
	baseDir := t.TempDir()
	storeDir := filepath.Join(baseDir, "real_store")
	require.NoError(t, os.MkdirAll(storeDir, 0o755))

	closedGUID := "11111111_2222_3333_4444_555555555555"
	activeGUID := "aaaaaaaa_bbbb_cccc_dddd_eeeeeeeeeeee"

	require.NoError(t, os.WriteFile(
		filepath.Join(storeDir, "CURRENT"), []byte("MANIFEST-000001\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(storeDir, "MANIFEST-000001"),
		buildMinimalManifest(3, 4, 10), 0o644))

	var wal bytes.Buffer
	// Batch 1 (seq 1..3): closed tab written earlier, plus map-10 to test prefix isolation.
	b1 := buildLevelDBWriteBatch(1, []testBatchOp{
		{key: []byte("namespace-" + closedGUID + "-https://closed.example/"), val: []byte("1")},
		{key: []byte("map-1-secret"), val: encodeUTF16LE("old-token")},
		{key: []byte("map-10-other"), val: encodeUTF16LE("must-not-collide-with-map-1")},
	})
	wal.Write(buildLevelDBWALFrame(1, b1))

	// Batch 2 (seq 5..8): close tab 1 with tombstones, open active tab 2.
	b2 := buildLevelDBWriteBatch(5, []testBatchOp{
		{del: true, key: []byte("namespace-" + closedGUID + "-https://closed.example/")},
		{del: true, key: []byte("map-1-secret")},
		{key: []byte("namespace-" + activeGUID + "-https://active.example/"), val: []byte("2")},
		{key: []byte("map-2-user"), val: encodeUTF16LE("alice")},
	})
	wal.Write(buildLevelDBWALFrame(1, b2))

	// Append an 11-byte truncated WAL frame tail simulating a live running browser.
	wal.Write([]byte{0x12, 0x34, 0x56, 0x78, 0x20, 0x00, 0x01, 't', 'a', 'i', 'l'})

	walPath := filepath.Join(storeDir, "000003.log")
	require.NoError(t, os.WriteFile(walPath, wal.Bytes(), 0o644))

	// Unreferenced older WAL file (000002.log < LogNumber 3) with higher stale sequence (seq=50)
	// than a compacted base-level sequence=0 entry, verifying InManifest rank priority.
	orphanBatch := buildLevelDBWriteBatch(50, []testBatchOp{
		{key: []byte("compacted-key"), val: []byte("stale-orphan-v1")},
	})
	require.NoError(t, os.WriteFile(
		filepath.Join(storeDir, "000002.log"),
		buildLevelDBWALFrame(1, orphanBatch), 0o644))

	// Add sequence=0 entry in active 000003.log to verify InManifest outranks Orphaned in _Rank.
	var walWithBase bytes.Buffer
	walWithBase.Write(buildLevelDBWALFrame(1, buildLevelDBWriteBatch(0, []testBatchOp{
		{key: []byte("compacted-key"), val: []byte("active-manifest-v2")},
	})))
	walWithBase.Write(wal.Bytes())
	require.NoError(t, os.WriteFile(walPath, walWithBase.Bytes(), 0o644))

	logBuf := &bytes.Buffer{}
	scope := makeReadOnlyTestScope(logBuf)
	defer scope.Close()
	scope.AppendVars(ordereddict.NewDict().
		Set("StoreDir", storeDir).
		Set("WalPath", walPath))

	// 1. Hot truncated-WAL directory walk (runs unconditionally on all OSes including Windows).
	rows := evalVQLRows(t, scope, `
		SELECT Key, Value, Status, Type, Sequence, InManifest, File, FileNumber, Offset, BatchIndex
		FROM leveldb(file=StoreDir)
	`)
	statusCounts := map[string]int{}
	for _, r := range rows {
		st, _ := r.GetString("Status")
		statusCounts[st]++
	}
	require.Equal(t, 0, statusCounts["Live"])
	require.Equal(t, 4, statusCounts["Indeterminate"], "logs: %s", logBuf.String())
	require.Equal(t, 4, statusCounts["Deleted"])
	require.Equal(t, 1, statusCounts["Orphaned"])
	require.Contains(t, logBuf.String(), "WAL_TRUNCATED_FRAME")

	// Verify InManifest rank priority prevents stale Orphaned (seq=50) from clobbering
	// an InManifest record with compacted sequence=0.
	rankedWinner := evalVQLRows(t, scope, `
		LET Latest <= to_dict(item={
		  SELECT Key AS _key,
		         Value AS _value,
		         format(format="%01d|%01d|%020d|%020d|%012d|%010d",
		                args=[if(condition=SequenceValid, then=1, else=0),
		                      if(condition=InManifest, then=1, else=0),
		                      Sequence, FileNumber, Offset, BatchIndex]) AS _Rank
		  FROM leveldb(file=StoreDir)
		  WHERE Key = "compacted-key" AND Type = "Value"
		  ORDER BY _Rank
		})
		SELECT get(item=Latest, field="compacted-key") AS Winner FROM scope()
	`)
	require.Len(t, rankedWinner, 1)
	winVal, _ := rankedWinner[0].GetString("Winner")
	require.Equal(t, "active-manifest-v2", winVal)

	// skip_orphans=TRUE excludes 000002.log.
	noOrphanRows := evalVQLRows(t, scope, `
		SELECT Key, File, Status FROM leveldb(file=StoreDir, skip_orphans=TRUE)
	`)
	require.Len(t, noOrphanRows, 8)
	for _, r := range noOrphanRows {
		f, _ := r.GetString("File")
		require.Equal(t, "000003.log", f)
	}

	// raw=TRUE emits single-pass Unclassified records for every entry.
	rawRows := evalVQLRows(t, scope, `
		SELECT Key, Status FROM leveldb(file=StoreDir, raw=TRUE)
	`)
	require.Len(t, rawRows, 9)
	for _, r := range rawRows {
		st, _ := r.GetString("Status")
		require.Equal(t, "Unclassified", st)
	}

	// 2. Direct single-file ScanFile mode (unconditional cross-OS coverage including Windows).
	logBuf.Reset()
	directSingle := evalVQLRows(t, scope, `
		SELECT Key, Status, File, FileNumber FROM leveldb(file=WalPath, active_only=TRUE)
	`)
	require.Len(t, directSingle, 8)
	require.Contains(t, logBuf.String(), "WARN:leveldb: active_only ignored")
	for _, r := range directSingle {
		st, _ := r.GetString("Status")
		f, _ := r.GetString("File")
		require.Equal(t, "Unclassified", st)
		require.Equal(t, "000003.log", f)
	}

	// 3. active_only=TRUE filters tombstones and orphans before counting max_records.
	logBuf.Reset()
	activeOnly := evalVQLRows(t, scope, `
		SELECT Key, Status FROM leveldb(file=StoreDir, active_only=TRUE, max_records=4)
	`)
	require.Len(t, activeOnly, 4)
	require.NotContains(t, logBuf.String(), "truncated output after max_records")
	for _, r := range activeOnly {
		st, _ := r.GetString("Status")
		require.Equal(t, "Indeterminate", st)
	}

	// 4. Corrupt MANIFEST degrades all records to Indeterminate; active rank-ordered
	// reconstruction still excludes tombstoned closed.example and rescues active.example.
	corruptStore := filepath.Join(baseDir, "corrupt_manifest_store")
	require.NoError(t, os.MkdirAll(corruptStore, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(corruptStore, "CURRENT"), []byte("MANIFEST-000099\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(corruptStore, "000003.log"), wal.Bytes(), 0o644))
	scope.AppendVars(ordereddict.NewDict().Set("CorruptStore", corruptStore))

	activeTabs := evalVQLRows(t, scope, `
		LET ActiveDict <= to_dict(item={
		  SELECT Key AS _key,
		         dict(Value=Value, Type=Type, Status=Status) AS _value,
		         format(format="%01d|%01d|%020d|%020d|%012d|%010d",
		                args=[if(condition=SequenceValid, then=1, else=0),
		                      if(condition=InManifest, then=1, else=0),
		                      Sequence, FileNumber, Offset, BatchIndex]) AS _Rank
		  FROM leveldb(file=CorruptStore)
		  WHERE Status IN ("Live", "Indeterminate")
		  ORDER BY _Rank
		})
		SELECT _value.Status AS Status,
		       parse_string_with_regex(
		         string=_key,
		         regex='^namespace-(?P<GUID>[0-9A-Za-z_]{36})-(?P<URL>.+)$').URL AS URL
		FROM items(item=ActiveDict)
		WHERE _value.Type = "Value" AND URL
	`)
	require.Len(t, activeTabs, 1)
	urlVal, _ := activeTabs[0].GetString("URL")
	stVal, _ := activeTabs[0].GetString("Status")
	require.Equal(t, "https://active.example/", urlVal)
	require.Equal(t, "Indeterminate", stVal)

	// 5. Reject non-regular files (such as character devices or FIFOs) in single-file mode.
	t.Run("RefuseNonRegularSingleFile", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows file accessor treats single-component NUL as a drive lookup")
		}
		st, err := os.Stat(os.DevNull)
		if err != nil || st.Mode().IsRegular() {
			t.Skip("os.DevNull is not a non-regular file on this host")
		}
		var devLog bytes.Buffer
		devScope := makeReadOnlyTestScope(&devLog)
		defer devScope.Close()
		devScope.AppendVars(ordereddict.NewDict().Set("DevNullPath", os.DevNull))

		devRows := evalVQLRows(t, devScope, `SELECT * FROM leveldb(file=DevNullPath)`)
		require.Empty(t, devRows)
		require.Contains(t, devLog.String(), "refusing non-regular file")
	})

	// 6. Follow relative and extensionless symlinks where supported by the host OS.
	t.Run("RelativeAndExtensionlessSymlinks", func(t *testing.T) {
		linkDir := filepath.Join(baseDir, "links")
		require.NoError(t, os.MkdirAll(linkDir, 0o755))

		relStoreLink := filepath.Join(linkDir, "profile_rel_link")
		if err := os.Symlink(filepath.Join("..", "real_store"), relStoreLink); err != nil {
			t.Skipf("os.Symlink unavailable in current environment: %v", err)
		}

		extlessFileLink := filepath.Join(linkDir, "wal_link_without_ext")
		require.NoError(t, os.Symlink(filepath.Join("..", "real_store", "000003.log"), extlessFileLink))

		scope.AppendVars(ordereddict.NewDict().
			Set("RelStoreLink", relStoreLink).
			Set("ExtlessFileLink", extlessFileLink))

		viaDirLink := evalVQLRows(t, scope, `SELECT Key, Status FROM leveldb(file=RelStoreLink, accessor="auto")`)
		require.Len(t, viaDirLink, len(rows))

		singleRows := evalVQLRows(t, scope, `
			SELECT Key, Status, File, FileNumber FROM leveldb(file=ExtlessFileLink)
		`)
		require.Len(t, singleRows, 8)
		for _, r := range singleRows {
			st, _ := r.GetString("Status")
			f, _ := r.GetString("File")
			fnum, _ := r.Get("FileNumber")
			require.Equal(t, "Unclassified", st)
			require.Equal(t, "000003.log", f)
			require.EqualValues(t, 3, fnum)
		}
	})
}

func TestLevelDBBinaryHexAndMaxRecords(t *testing.T) {
	storeDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(storeDir, "CURRENT"), []byte("MANIFEST-000001\n"), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(storeDir, "MANIFEST-000001"), buildMinimalManifest(2, 3, 10), 0o644))

	binKey := []byte{0x00, 0xff, 0xfe, 0x01}
	binVal := []byte{0x80, 0x90, 0xa0}
	wal := buildLevelDBWALFrame(1, buildLevelDBWriteBatch(1, []testBatchOp{
		{key: binKey, val: binVal},
		{key: []byte("utf8-key"), val: []byte("utf8-val")},
		{key: []byte("third-key"), val: []byte("third-val")},
	}))
	require.NoError(t, os.WriteFile(filepath.Join(storeDir, "000002.log"), wal, 0o644))

	var logBuf bytes.Buffer
	scope := makeReadOnlyTestScope(&logBuf)
	defer scope.Close()
	scope.AppendVars(ordereddict.NewDict().Set("StoreDir", storeDir))

	rows := evalVQLRows(t, scope, `
		SELECT KeyHex, ValueHex, Status FROM leveldb(file=StoreDir) ORDER BY BatchIndex
	`)
	require.Len(t, rows, 3)

	kh0, _ := rows[0].GetString("KeyHex")
	vh0, _ := rows[0].GetString("ValueHex")
	require.Equal(t, "00fffe01", kh0)
	require.Equal(t, "8090a0", vh0)

	kh1, ok1 := rows[1].Get("KeyHex")
	vh1, ok2 := rows[1].Get("ValueHex")
	require.True(t, ok1)
	require.True(t, ok2)
	require.True(t, types.IsNil(kh1))
	require.True(t, types.IsNil(vh1))

	logBuf.Reset()
	capped := evalVQLRows(t, scope, `
		SELECT Key FROM leveldb(file=StoreDir, max_records=2)
	`)
	require.Len(t, capped, 2)
	require.Contains(t, logBuf.String(), "WARN:leveldb: truncated output after max_records=2")
}

type virtualLinkFileInfo struct {
	accessors.FileInfo
	resolvedTarget *accessors.OSPath
}

func (fi *virtualLinkFileInfo) IsLink() bool      { return true }
func (fi *virtualLinkFileInfo) IsDir() bool       { return false }
func (fi *virtualLinkFileInfo) Mode() os.FileMode { return os.ModeSymlink | 0o777 }
func (fi *virtualLinkFileInfo) GetLink() (*accessors.OSPath, error) {
	return fi.resolvedTarget, nil
}

type virtualNonRegularFileInfo struct {
	accessors.FileInfo
}

func (fi *virtualNonRegularFileInfo) IsLink() bool      { return false }
func (fi *virtualNonRegularFileInfo) IsDir() bool       { return false }
func (fi *virtualNonRegularFileInfo) Mode() os.FileMode { return os.ModeNamedPipe | 0o600 }

type virtualSymlinkAccessor struct {
	accessors.FileSystemAccessor
	links map[string]string
	fifos map[string]bool
}

func (a *virtualSymlinkAccessor) New(scope vfilter.Scope) (accessors.FileSystemAccessor, error) {
	in, err := a.FileSystemAccessor.New(scope)
	if err != nil {
		return nil, err
	}
	return &virtualSymlinkAccessor{FileSystemAccessor: in, links: a.links, fifos: a.fifos}, nil
}

func (a *virtualSymlinkAccessor) Lstat(filename string) (accessors.FileInfo, error) {
	p, err := a.ParsePath(filename)
	if err != nil {
		return nil, err
	}
	return a.LstatWithOSPath(p)
}

func (a *virtualSymlinkAccessor) LstatWithOSPath(p *accessors.OSPath) (accessors.FileInfo, error) {
	cleanSelf := filepath.Clean(p.PathSpec().Path)
	if a.fifos[cleanSelf] {
		baseFi, err := a.FileSystemAccessor.LstatWithOSPath(p.Dirname())
		if err != nil {
			return nil, err
		}
		return &virtualNonRegularFileInfo{FileInfo: baseFi}, nil
	}
	if target, ok := a.links[cleanSelf]; ok {
		baseFi, err := a.FileSystemAccessor.LstatWithOSPath(p.Dirname())
		if err != nil {
			return nil, err
		}
		targetStr := target
		if !filepath.IsAbs(targetStr) {
			targetStr = filepath.Join(filepath.Dir(cleanSelf), targetStr)
		}
		targetOSPath, err := a.FileSystemAccessor.ParsePath(filepath.Clean(targetStr))
		if err != nil {
			return nil, err
		}
		return &virtualLinkFileInfo{FileInfo: baseFi, resolvedTarget: targetOSPath}, nil
	}
	return a.FileSystemAccessor.LstatWithOSPath(p)
}

func TestLevelDBVirtualAccessorSymlinksAndCycle(t *testing.T) {
	baseDir := t.TempDir()
	realDir := filepath.Join(baseDir, "real_store")
	subDir := filepath.Join(baseDir, "nested", "links")
	require.NoError(t, os.MkdirAll(realDir, 0o755))
	require.NoError(t, os.MkdirAll(subDir, 0o755))

	wal := buildLevelDBWALFrame(1, buildLevelDBWriteBatch(1, []testBatchOp{
		{key: []byte("vfs-key"), val: []byte("vfs-val")},
	}))
	require.NoError(t, os.WriteFile(filepath.Join(realDir, "000001.log"), wal, 0o644))

	relWalLink := filepath.Clean(filepath.Join(subDir, "virtual_wal_link"))
	cycleA := filepath.Clean(filepath.Join(subDir, "cycle_a"))
	cycleB := filepath.Clean(filepath.Join(subDir, "cycle_b"))
	virtualFifo := filepath.Clean(filepath.Join(subDir, "virtual_fifo"))

	var logBuf bytes.Buffer
	scope := makeReadOnlyTestScope(&logBuf)
	defer scope.Close()

	baseFile, err := accessors.GetAccessor("file", scope)
	require.NoError(t, err)

	vfs := &virtualSymlinkAccessor{
		FileSystemAccessor: baseFile,
		links: map[string]string{
			relWalLink: "../../real_store/000001.log",
			cycleA:     "cycle_b",
			cycleB:     "cycle_a",
		},
		fifos: map[string]bool{
			virtualFifo: true,
		},
	}
	_, implementsRaw := any(vfs).(accessors.RawFileAPIAccessor)
	require.False(t, implementsRaw, "virtualSymlinkAccessor must exercise pure VFS GetLink resolution")

	dm := accessors.GetManager(scope)
	dm.Register(accessors.DescribeAccessor(vfs, accessors.AccessorDescriptor{Name: "vfs_link_test"}))
	scope.AppendVars(ordereddict.NewDict().
		Set(constants.SCOPE_DEVICE_MANAGER, dm).
		Set("RelWalLink", relWalLink).
		Set("CycleLink", cycleA).
		Set("VirtualFifo", virtualFifo))

	rows := evalVQLRows(t, scope, `
		SELECT Key, Value, Status FROM leveldb(file=RelWalLink, accessor="vfs_link_test")
	`)
	require.Len(t, rows, 1, "logs: %s", logBuf.String())
	k, _ := rows[0].GetString("Key")
	require.Equal(t, "vfs-key", k)

	logBuf.Reset()
	cycleRows := evalVQLRows(t, scope, `
		SELECT Key FROM leveldb(file=CycleLink, accessor="vfs_link_test")
	`)
	require.Empty(t, cycleRows)
	require.Contains(t, logBuf.String(), "too many levels of symbolic links")

	logBuf.Reset()
	fifoRows := evalVQLRows(t, scope, `
		SELECT Key FROM leveldb(file=VirtualFifo, accessor="vfs_link_test")
	`)
	require.Empty(t, fifoRows)
	require.Contains(t, logBuf.String(), "refusing non-regular file")
}

type testLiveAccessor struct {
	accessors.FileSystemAccessor
	dirSizes   map[string]int64
	lstatSizes map[string]int64
	hideStat   bool
}

func (a *testLiveAccessor) New(
	scope vfilter.Scope) (accessors.FileSystemAccessor, error) {
	inner, err := a.FileSystemAccessor.New(scope)
	if err != nil {
		return nil, err
	}
	return &testLiveAccessor{
		FileSystemAccessor: inner,
		dirSizes:           a.dirSizes,
		lstatSizes:         a.lstatSizes,
		hideStat:           a.hideStat,
	}, nil
}

func (a *testLiveAccessor) ReadDirWithOSPath(
	p *accessors.OSPath) ([]accessors.FileInfo, error) {
	entries, err := a.FileSystemAccessor.ReadDirWithOSPath(p)
	for i, fi := range entries {
		if sz, ok := a.dirSizes[fi.Name()]; ok {
			entries[i] = &accessors.VirtualFileInfo{Path: fi.OSPath(), Size_: sz}
		}
	}
	return entries, err
}

func (a *testLiveAccessor) LstatWithOSPath(
	p *accessors.OSPath) (accessors.FileInfo, error) {
	fi, err := a.FileSystemAccessor.LstatWithOSPath(p)
	if sz, ok := a.lstatSizes[p.Basename()]; err == nil && ok {
		return &accessors.VirtualFileInfo{Path: p, Size_: sz}, nil
	}
	return fi, err
}

func (a *testLiveAccessor) OpenWithOSPath(
	p *accessors.OSPath) (accessors.ReadSeekCloser, error) {
	fd, err := a.FileSystemAccessor.OpenWithOSPath(p)
	if err == nil && a.hideStat {
		return struct{ accessors.ReadSeekCloser }{fd}, nil
	}
	return fd, err
}

func TestLevelDBLiveSizeRefresh(t *testing.T) {
	f1 := buildLevelDBWALFrame(1, buildLevelDBWriteBatch(1, []testBatchOp{
		{key: []byte("k1"), val: []byte("v1")},
		{key: []byte("tmp"), val: []byte("old")},
	}))
	f2 := buildLevelDBWALFrame(1, buildLevelDBWriteBatch(3, []testBatchOp{
		{key: []byte("k2"), val: []byte("v2")},
		{key: []byte("tmp"), del: true},
	}))
	both := append(append([]byte(nil), f1...), f2...)

	zipAbs, err := filepath.Abs(filepath.Join(
		"..", "..", "artifacts", "testdata", "files", "Session Storage.zip"))
	require.NoError(t, err)
	zipSpec := fmt.Sprintf(
		`{"DelegateAccessor":"file","DelegatePath":%q,"Path":"/Session Storage"}`,
		zipAbs)

	cases := []struct {
		name       string
		baseAcc    string
		singleFile bool
		wantRows   int
		acc        *testLiveAccessor
	}{
		{
			name:     "StatLiveAppend",
			baseAcc:  "file",
			wantRows: 4,
			acc: &testLiveAccessor{
				dirSizes:   map[string]int64{"000002.log": int64(len(f1))},
				lstatSizes: map[string]int64{"000002.log": int64(len(f1))},
			},
		},
		{
			name:     "NoStatLstatFallback",
			baseAcc:  "file",
			wantRows: 4,
			acc: &testLiveAccessor{
				hideStat: true,
				dirSizes: map[string]int64{"000002.log": int64(len(f1))},
			},
		},
		{
			name:       "SingleFileRefresh",
			baseAcc:    "file",
			singleFile: true,
			wantRows:   4,
			acc: &testLiveAccessor{
				lstatSizes: map[string]int64{"000002.log": int64(len(f1))},
			},
		},
		{
			name:     "ZipSSTablePreservesFooter",
			baseAcc:  "zip",
			wantRows: 865,
			acc: &testLiveAccessor{
				dirSizes:   map[string]int64{"000007.log": 0},
				lstatSizes: map[string]int64{"000005.ldb": 1 << 20},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := zipSpec
			if tc.baseAcc == "file" {
				dir := t.TempDir()
				walPath := filepath.Join(dir, "000002.log")
				require.NoError(t, os.WriteFile(
					filepath.Join(dir, "CURRENT"), []byte("MANIFEST-000001\n"), 0o644))
				require.NoError(t, os.WriteFile(
					filepath.Join(dir, "MANIFEST-000001"),
					buildMinimalManifest(2, 3, 10), 0o644))
				require.NoError(t, os.WriteFile(walPath, both, 0o644))
				target = dir
				if tc.singleFile {
					target = walPath
				}
			}

			var logBuf bytes.Buffer
			scope := makeReadOnlyTestScope(&logBuf)
			defer scope.Close()

			base, err := accessors.GetAccessor(tc.baseAcc, scope)
			require.NoError(t, err)
			tc.acc.FileSystemAccessor = base

			dm := accessors.GetManager(scope)
			dm.Register(accessors.DescribeAccessor(
				tc.acc, accessors.AccessorDescriptor{Name: "live_test"}))
			scope.AppendVars(ordereddict.NewDict().
				Set(constants.SCOPE_DEVICE_MANAGER, dm).
				Set("Target", target))

			rows := evalVQLRows(t, scope, `
				SELECT Key, Status FROM leveldb(file=Target, accessor="live_test")
			`)
			require.NotContains(t, logBuf.String(), "ERROR:leveldb:")
			require.Len(t, rows, tc.wantRows, "logs: %s", logBuf.String())
		})
	}
}
