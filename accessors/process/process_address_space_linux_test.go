//go:build linux
// +build linux

package process

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Anonymous memory has no filename in /proc/pid/maps, but this is
// where most heap allocations and injected code are.
func TestReadAnonymousMemory(t *testing.T) {
	mapping, err := syscall.Mmap(-1, 0, PAGE_SIZE,
		syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_ANON|syscall.MAP_PRIVATE)
	assert.NoError(t, err)
	defer func() {
		_ = syscall.Munmap(mapping)
	}()

	copy(mapping, "Hello world")
	address := int64(uintptr(unsafe.Pointer(&mapping[0])))

	accessor := &ProcessAccessor{}
	fd, err := accessor.Open(fmt.Sprintf("/%d", os.Getpid()))
	assert.NoError(t, err)
	defer fd.Close()

	_, err = fd.Seek(address, io.SeekStart)
	assert.NoError(t, err)

	buf := make([]byte, 11)
	_, err = io.ReadFull(fd, buf)
	assert.NoError(t, err)
	assert.Equal(t, "Hello world", string(buf))
}
