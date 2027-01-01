package utils

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/constants"
)

// Keep pages in a free list to avoid allocations.
type FreeList struct {
	mu       sync.Mutex
	pagesize int64

	freelist [][]byte
}

func (self *FreeList) Get() []byte {
	self.mu.Lock()
	defer self.mu.Unlock()

	if len(self.freelist) == 0 {
		return make([]byte, self.pagesize)
	}

	// Take the page off the end of the list
	result := self.freelist[len(self.freelist)-1]
	self.freelist = self.freelist[:len(self.freelist)-1]

	return result
}

func (self *FreeList) Put(in []byte) {
	self.mu.Lock()
	defer self.mu.Unlock()

	self.freelist = append(self.freelist, in)
}

type PagedReader struct {
	mu sync.Mutex

	reader   io.ReaderAt
	pagesize int64
	lru      *LRU

	// The size of the file
	size       int64
	size_known bool

	freelist *FreeList

	Hits atomic.Int64
	Miss atomic.Int64
}

func (self *PagedReader) SetSize(size int64) {
	self.mu.Lock()
	defer self.mu.Unlock()

	self.size = size
	self.size_known = true
}

func (self *PagedReader) ReadAt(buf []byte, offset int64) (bytes_read int, err error) {
	if offset < 0 {
		return 0, io.EOF
	}

	self.mu.Lock()
	size := self.size
	size_known := self.size_known
	pagesize := self.pagesize
	self.mu.Unlock()

	// If we know the size of the file, we can exit early if the read
	// is past the end.
	if size_known {
		if size == 0 {
			return 0, nil
		}

		// Offset is past the end of the file.
		if offset >= size {
			return 0, io.EOF
		}

		// Offset is before the end, but the buffer is longer than the
		// file. Only read up to the end.
		if int64(len(buf))+offset > size {
			buf = buf[:size-offset]
		}
	}

	buf_idx := 0
	for {
		// How much is left in this page to read?
		to_read := int(pagesize - offset%pagesize)

		// How much do we need to read into the buffer?
		if to_read > len(buf)-buf_idx {
			to_read = len(buf) - buf_idx
		}

		// Are we done?
		if to_read == 0 {
			return buf_idx, nil
		}

		var page_buf []byte

		page_number := offset / pagesize
		page_offset := int(offset % pagesize)

		cached_page_buf, pres := self.lru.Get(int(page_number))
		if !pres {
			self.Miss.Add(1)

			// Read this entire page into memory - already holding the
			// lock. The freelist page will become owned by the lru so
			// we only want to put it back if there is an error.
			page_buf = self.freelist.Get()
			bytes_read, err = self.reader.ReadAt(
				page_buf, page_number*self.pagesize)
			if err != nil && err != io.EOF {
				self.freelist.Put(page_buf)
				return buf_idx, err
			}

			if bytes_read == 0 {
				self.freelist.Put(page_buf)
				return buf_idx, io.EOF
			}

			page_buf = page_buf[:bytes_read]

			// Cache the page for next time.
			self.lru.Add(int(page_number), page_buf)

		} else {
			self.Hits.Add(1)
			page_buf = cached_page_buf.([]byte)
		}

		// The cached page is shorter than we need to - return a short
		// read.
		if page_offset > len(page_buf) {
			return buf_idx, io.EOF
		}

		// The page covers the entire required read. Return the
		// original err to preserve EOF
		if page_offset+to_read > len(page_buf) {
			to_read = len(page_buf) - page_offset
			copy(buf[buf_idx:buf_idx+to_read],
				page_buf[page_offset:page_offset+to_read])

			// EOF because the end of the buffer is past the file's
			// end. We assume if the page buffer is short is because
			// it is at EOF.
			return buf_idx + to_read, io.EOF
		}

		copy(buf[buf_idx:buf_idx+to_read],
			page_buf[page_offset:page_offset+to_read])

		offset += int64(to_read)
		buf_idx += to_read
	}
}

func (self *PagedReader) Flush() {
	self.mu.Lock()
	defer self.mu.Unlock()

	self.lru.Purge()

	flusher, ok := self.reader.(Flusher)
	if ok {
		flusher.Flush()
	}
}

func (self *PagedReader) Stats() *ordereddict.Dict {
	return self.lru.Stats()
}

func NewPagedReader(reader io.ReaderAt, pagesize int64, cache_size int) (*PagedReader, error) {
	if pagesize <= 0 || pagesize > constants.MAX_MEMORY_SMALL {
		return nil, fmt.Errorf("Invalid pagesize %v: %w", pagesize, InvalidArgError)
	}

	self := &PagedReader{
		reader:   reader,
		pagesize: pagesize,
		freelist: &FreeList{
			pagesize: pagesize,
		},
	}

	// By default 10mb cache.
	cache, err := NewLRU(cache_size,
		// Evict callback function
		func(key int, value interface{}) {
			slice := value.([]byte)

			// Extend the slice back to its capacity
			slice = slice[:cap(slice)]

			// Put the page back on the free list
			self.freelist.Put(slice)
		}, "NewPagedReader")
	if err != nil {
		return nil, err
	}

	self.lru = cache

	return self, nil
}

// Invalidate the disk cache
type Flusher interface {
	Flush()
}
