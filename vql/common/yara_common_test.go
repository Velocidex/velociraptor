package common

import (
	"fmt"
	"strings"
	"testing"

	"www.velocidex.com/golang/velociraptor/uploads"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Three ranges which follow each other, a hole and one more range.
type testRangeReader struct {
	uploads.RangeReader
}

func (self testRangeReader) Ranges() []uploads.Range {
	return []uploads.Range{
		{Offset: 0, Length: 10},
		{Offset: 10, Length: 10},
		{Offset: 20, Length: 10},
		{Offset: 30, Length: 10, IsSparse: true},
		{Offset: 40, Length: 10},
	}
}

type testFragmentedReader struct {
	testRangeReader
}

func (self testFragmentedReader) JoinedRanges() []uploads.Range {
	return []uploads.Range{
		{Offset: 0, Length: 30},
		{Offset: 30, Length: 10, IsSparse: true},
		{Offset: 40, Length: 10},
	}
}

func TestScanRanges(t *testing.T) {
	memory := testRangeReader{}
	file := testFragmentedReader{}

	for _, test_case := range []struct {
		name       string
		reader     uploads.RangeReader
		start, end uint64

		// The data at this offset can not be read.
		damaged uint64

		// We have enough hits after this many scans.
		enough int

		expected string
	}{
		{"Memory regions are separate", memory, 0, 0, 100, 100,
			"0-10 10-20 20-30 40-50"},
		{"Fragments are scanned together", file, 0, 0, 100, 100,
			"0-30 40-50"},
		{"Start and end offset", file, 5, 45, 100, 100,
			"5-30 40-45"},
		{"Enough hits", file, 0, 0, 100, 1,
			"0-30"},
		{"Fragments after a damaged one are separate", file, 0, 0, 15, 100,
			"0-30 15-20 20-30 40-50"},
		{"Enough hits after a damaged fragment", file, 0, 0, 15, 3,
			"0-30 15-20 20-30"},
	} {
		scans := []string{}
		scanRanges(test_case.reader, test_case.start, test_case.end,
			func(start, end uint64) (uint64, bool) {
				scans = append(scans, fmt.Sprintf("%d-%d", start, end))
				done := len(scans) >= test_case.enough

				if start <= test_case.damaged && test_case.damaged < end {
					return test_case.damaged, done
				}
				return end, done
			})

		assert.Equal(t, test_case.expected,
			strings.Join(scans, " "), test_case.name)
	}
}
