//go:build linux || darwin
// +build linux darwin

package process

import (
	"errors"
	"io"
	"strings"
	"testing"

	"www.velocidex.com/golang/velociraptor/uploads"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Process memory where one of the pages can not be read.
type badPageReader struct {
	data     string
	bad_page int64
	err      error
}

func (self *badPageReader) ReadAt(buf []byte, offset int64) (int, error) {
	bad_start := self.bad_page * PAGE_SIZE
	if offset < bad_start+PAGE_SIZE && offset+int64(len(buf)) > bad_start {
		return 0, self.err
	}
	return copy(buf, self.data[offset:]), nil
}

func (self *badPageReader) Close() error {
	return nil
}

func pages(chars ...string) string {
	result := ""
	for _, c := range chars {
		result += strings.Repeat(c, PAGE_SIZE)
	}
	return result
}

func TestUnreadablePage(t *testing.T) {
	for _, read_error := range []error{
		errors.New("input/output error"), io.EOF} {

		reader := &ProcessReader{
			handle: &badPageReader{
				data:     pages("A", "B", "C", "D"),
				bad_page: 2,
				err:      read_error,
			},
			ranges: []*uploads.Range{{Offset: 0, Length: 4 * PAGE_SIZE}},
		}

		// We only lose the page we can not read.
		expected := pages("A", "B", "\x00", "D")

		for _, offset := range []int64{0, 100, PAGE_SIZE, 2*PAGE_SIZE + 100} {
			_, err := reader.Seek(offset, io.SeekStart)
			assert.NoError(t, err)

			buf := []byte(strings.Repeat("X", 4*PAGE_SIZE))
			n, err := reader.Read(buf)
			assert.NoError(t, err)
			assert.Equal(t, expected[offset:], string(buf[:n]))
		}

		// Small reads also make progress.
		_, err := reader.Seek(2*PAGE_SIZE, io.SeekStart)
		assert.NoError(t, err)

		buf := []byte("XXXXXXXXXX")
		n, err := reader.Read(buf)
		assert.NoError(t, err)
		assert.Equal(t, strings.Repeat("\x00", 10), string(buf[:n]))
	}
}

// parse_binary() reads one block at the time and takes a short read as
// the end of the file. A block can cover several ranges.
func TestReadAcrossRanges(t *testing.T) {
	for _, bad_page := range []int64{-1, 0, 2} {
		expected := []string{"A", "B", "C", "D"}
		if bad_page >= 0 {
			expected[bad_page] = "\x00"
		}

		reader := &ProcessReader{
			handle: &badPageReader{
				data:     pages("A", "B", "C", "D"),
				bad_page: bad_page,
				err:      errors.New("input/output error"),
			},
			ranges: []*uploads.Range{
				{Offset: 0, Length: PAGE_SIZE},
				{Offset: PAGE_SIZE, Length: 2 * PAGE_SIZE},
				{Offset: 3 * PAGE_SIZE, Length: PAGE_SIZE},
			},
		}

		paged_reader, err := utils.NewPagedReader(
			utils.MakeReaderAtter(reader), 2*PAGE_SIZE, 10)
		assert.NoError(t, err)

		for i, char := range expected {
			buf := []byte("XXXXXXXXXX")
			n, err := paged_reader.ReadAt(buf, int64(i*PAGE_SIZE))
			assert.NoError(t, err)
			assert.Equal(t, strings.Repeat(char, 10), string(buf[:n]))
		}
	}
}
