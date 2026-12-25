//go:build windows && amd64 && cgo
// +build windows,amd64,cgo

// An accessor for process address space.
// Using this accessor it is possible to read directly from different processes, e.g.
// read_file(filename="/434", accessor="process")

// Ensure this does not leak handles:
// SELECT * FROM Artifact.Windows.System.VAD(
// SuspiciousContent='''
// rule Hit { strings: $a = "microsoft" nocase wide ascii condition: any of them }''')
// WHERE FALSE

// Check the handles we have open in a notebook
// SELECT * FROM handles(pid=getpid()) WHERE Type =~"process"

package process

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Velocidex/ttlcache/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/uploads"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/windows"
	"www.velocidex.com/golang/velociraptor/vql/windows/process"
	"www.velocidex.com/golang/vfilter"
)

var (
	processAccessorCurrentOpened = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "accessor_process_current_open",
		Help: "Number of currently opened processes",
	})

	processAccessorTotalOpened = promauto.NewCounter(prometheus.CounterOpts{
		Name: "accessor_process_total_open",
		Help: "Total Number of opened processes",
	})

	processAccessorTotalReadProcessMemory = promauto.NewCounter(prometheus.CounterOpts{
		Name: "accessor_process_total_read_process_memory",
		Help: "Total Number of opened buffers read from process memory",
	})
)

const PAGE_SIZE = 0x1000

// An open process with its memory ranges. This is cached and shared
// between all the readers of the process.
type openProcess struct {
	mu     sync.Mutex
	handle syscall.Handle
	ranges []*process.VMemInfo

	in_use int
}

// Each reader has its own offset, because a query can read the same
// process in several places at the same time.
func (self *openProcess) newReader() *ProcessReader {
	return &ProcessReader{
		owner:  self,
		handle: self.handle,
		ranges: self.ranges,
	}
}

// The cache will close this process properly.
func (self *openProcess) closeCache() error {
	// Mark it as closed
	self.in_use = -100

	processAccessorCurrentOpened.Dec()
	return windows.CloseHandle(self.handle)
}

type ProcessReader struct {
	mu         sync.Mutex
	owner      *openProcess
	offset     uint64
	size       uint64
	handle     syscall.Handle
	ranges     []*process.VMemInfo
	last_range *process.VMemInfo
}

// Find the range that covers the offset. If there is none, find the
// next range after the offset.
func (self *ProcessReader) getRange(offset uint64) (
	current_range, next_range *process.VMemInfo) {
	if self.last_range != nil &&
		self.last_range.Address <= offset &&
		offset < self.last_range.Address+self.last_range.Size {
		return self.last_range, nil
	}

	// TODO: Is it worth to implement a binary search here?
	for i := 0; i < len(self.ranges); i++ {
		self.last_range = self.ranges[i]

		// Does the range cover the require offset?
		if self.last_range.Address <= offset &&
			offset < self.last_range.Address+self.last_range.Size {
			return self.last_range, nil
		}

		// Use the fact that ranges are sorted to break early.
		if offset < self.last_range.Address {
			return nil, self.last_range
		}
	}
	return nil, nil
}

// Repeat the read operation one page at the time in order to retrieve
// as much data as possible. Pages we can not read are zero padded.
func (self *ProcessReader) readDistinctPages(buf []byte) (int, error) {
	for start := 0; start < len(buf); {
		// Stop at each page boundary so we only lose the pages we
		// can not read.
		end := start + PAGE_SIZE - int(self.offset%PAGE_SIZE)
		if end > len(buf) {
			end = len(buf)
		}

		_, err := windows.ReadProcessMemory(
			self.handle, self.offset, buf[start:end])
		if err != nil {
			clear(buf[start:end])
		}

		self.offset += uint64(end - start)
		start = end
	}

	return len(buf), nil
}

// Fill the entire buffer if possible: Callers like parse_binary() read
// one block at the time and take a short read as the end of the file.
func (self *ProcessReader) Read(buf []byte) (int, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	total := 0
	for total < len(buf) {
		n, err := self.readRange(buf[total:])
		if err != nil {
			if total == 0 {
				return 0, err
			}
			break
		}
		total += n
	}

	return total, nil
}

// Read up to the end of the range at the current offset.
func (self *ProcessReader) readRange(buf []byte) (int, error) {
	current_range, next_range := self.getRange(self.offset)
	if current_range == nil {
		// Zero pad the buffer if the next range starts in it.
		if next_range != nil &&
			next_range.Address-self.offset < uint64(len(buf)) {
			to_read := next_range.Address - self.offset
			clear(buf[:to_read])
			self.offset += to_read
			return int(to_read), nil
		}
		return 0, errors.New("Invalid offset")
	}

	to_read := current_range.Address + current_range.Size - self.offset
	if to_read > uint64(len(buf)) {
		to_read = uint64(len(buf))
	}

	processAccessorTotalReadProcessMemory.Inc()

	// Read memory from process at specified offset.
	_, err := windows.ReadProcessMemory(
		self.handle, self.offset, buf[:to_read])

	// A read error occurred - split the read into multiple page
	// size reads to get as much data as we can out of the
	// region. Note: We always return as much data as was
	// required, we simply null pad the missing data. Therefore if
	// a reader asks to read from a memory region that contains
	// no data, we never return an error - just zero pad those
	// regions.
	if err != nil {
		return self.readDistinctPages(buf[:to_read])
	}

	// Advance the read pointer.
	self.offset += to_read

	return int(to_read), nil
}

func (self *ProcessReader) Ranges() []uploads.Range {
	self.mu.Lock()
	defer self.mu.Unlock()

	result := []uploads.Range{}
	size := uint64(0)
	for _, rng := range self.ranges {
		// Only include readable ranges.
		if len(rng.Protection) < 2 || rng.Protection[1] != 'r' {
			continue
		}

		// Fill in a sparse range if needed
		if rng.Address > size {
			result = append(result, uploads.Range{
				Offset:   int64(size),
				Length:   int64(rng.Address - size),
				IsSparse: true,
			})
		}

		// Move the pointer past the end of this range.
		size = rng.Address + rng.Size

		// Add a real data run
		result = append(result, uploads.Range{
			Offset:   int64(rng.Address),
			Length:   int64(rng.Size),
			IsSparse: false,
		})
	}
	return result
}

func (self *ProcessReader) Seek(offset int64, whence int) (int64, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	switch whence {
	case 0:
		self.offset = uint64(offset)
	case 1:
		self.offset += uint64(offset)
	case 2:
		self.offset = self.size
	}

	return int64(self.offset), nil
}

// Keep the process alive in cache for a bit
func (self *ProcessReader) Close() error {
	self.owner.mu.Lock()
	defer self.owner.mu.Unlock()

	self.owner.in_use--
	return nil
}

func (self *ProcessReader) Stat() (os.FileInfo, error) {
	return &accessors.VirtualFileInfo{Size_: int64(self.size)}, nil
}

type ProcessAccessor struct {
	mu    sync.Mutex
	lru   *ttlcache.Cache
	scope vfilter.Scope
}

const _ProcessAccessorTag = "_ProcessAccessor"

func (self *ProcessAccessor) New(scope vfilter.Scope) (
	accessors.FileSystemAccessor, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	result_any := vql_subsystem.CacheGet(scope, _ProcessAccessorTag)
	if result_any == nil {
		// Create a new cache in the scope.
		result := &ProcessAccessor{
			lru:   ttlcache.NewCache(),
			scope: scope,
		}
		result.lru.SetTTL(time.Second)
		result.lru.SkipTTLExtensionOnHit(true)
		result.lru.SetCheckExpirationCallback(func(key string, value interface{}) bool {
			info, ok := value.(*openProcess)
			if ok {
				info.mu.Lock()
				defer info.mu.Unlock()

				// Reader is in use do not allow it to expire.
				if info.in_use > 0 {
					return false
				}

				// No one is using it, close the handle
				if info.in_use == 0 {
					info.closeCache()
				}
			}
			return true
		})

		vql_subsystem.CacheSet(scope, _ProcessAccessorTag, result)

		vql_subsystem.GetRootScope(scope).AddDestructor(func() {
			// Force the lru to expire even if readers are still in
			// use! This ensures we do not leak handles.
			for _, k := range result.lru.GetKeys() {
				v, err := result.lru.Get(k)
				if err == nil {
					info := v.(*openProcess)

					info.mu.Lock()
					info.closeCache()
					info.mu.Unlock()
				}
			}
			result.lru.Close()
		})
		return result, nil
	}

	return result_any.(*ProcessAccessor), nil
}

func (self *ProcessAccessor) Describe() *accessors.AccessorDescriptor {
	return &accessors.AccessorDescriptor{
		Name:        "process",
		Description: `Access process memory like a file. The Path is taken in the form "/<pid>", i.e. the pid appears as the top level file.`,
		Permissions: []acls.ACL_PERMISSION{acls.MACHINE_STATE},
		CallSite:    accessors.NewCallSite(),
	}
}

func (self *ProcessAccessor) ParsePath(path string) (
	*accessors.OSPath, error) {
	return accessors.NewLinuxOSPath(path)
}

func (self *ProcessAccessor) ReadDir(path string) ([]accessors.FileInfo, error) {
	return nil, errors.New("Unable to list all processes, use the pslist() plugin.")
}

func (self *ProcessAccessor) ReadDirWithOSPath(
	path *accessors.OSPath) ([]accessors.FileInfo, error) {
	return nil, errors.New("Unable to list all processes, use the pslist() plugin.")
}

func (self *ProcessAccessor) Lstat(filename string) (accessors.FileInfo, error) {
	full_path, err := self.ParsePath(filename)
	if err != nil {
		return nil, err
	}

	return &accessors.VirtualFileInfo{
		Path: full_path,
	}, nil
}

func (self *ProcessAccessor) LstatWithOSPath(full_path *accessors.OSPath) (
	accessors.FileInfo, error) {

	return &accessors.VirtualFileInfo{
		Path: full_path,
	}, nil
}

func (self *ProcessAccessor) Open(filename string) (
	accessors.ReadSeekCloser, error) {

	full_path, err := self.ParsePath(filename)
	if err != nil {
		return nil, err
	}

	return self.OpenWithOSPath(full_path)
}

func (self *ProcessAccessor) OpenWithOSPath(
	full_path *accessors.OSPath) (accessors.ReadSeekCloser, error) {

	if len(full_path.Components) == 0 {
		return nil, errors.New("Unable to list all processes, use the pslist() plugin.")
	}

	pid_str := full_path.Components[0]
	pid, err := strconv.ParseUint(pid_str, 0, 64)
	if err != nil {
		return nil, errors.New("First directory path must be a process.")
	}

	self.mu.Lock()
	defer self.mu.Unlock()

	cached_any, err := self.lru.Get(pid_str)
	if err == nil {
		info := cached_any.(*openProcess)
		info.mu.Lock()

		// If the handle is already closed make a new one.
		if info.in_use >= 0 {
			info.in_use++
			info.mu.Unlock()
			return info.newReader(), nil
		}
		info.mu.Unlock()
	}

	// Open the process and enumerate its ranges
	ranges, proc_handle, err := process.GetVads(
		context.Background(), self.scope, uint32(pid))
	if err != nil {
		return nil, err
	}

	processAccessorCurrentOpened.Inc()
	processAccessorTotalOpened.Inc()

	result := &openProcess{
		handle: proc_handle,
		in_use: 1, // One user as we just return it to our caller.
	}

	for _, r := range ranges {
		result.ranges = append(result.ranges, r)
	}

	// Cache for next time.
	self.lru.Set(pid_str, result)

	return result.newReader(), nil
}

func init() {
	accessors.Register(&ProcessAccessor{})
}
