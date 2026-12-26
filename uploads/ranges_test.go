package uploads

import (
	"testing"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

var (
	testRanges = []*Range{
		{Offset: 10, Length: 10},
		{Offset: 50, Length: 10},
		{Offset: 80, Length: 10},
	}
)

func TestGetNextRange(t *testing.T) {
	fixture := []*ordereddict.Dict{}
	for _, testcase := range []int64{0, 10, 15, 85, 90, 100} {
		current_range, next_range := GetNextRange(testcase, testRanges)
		fixture = append(fixture, ordereddict.NewDict().
			Set("TestCase", testcase).
			Set("current_range", current_range).
			Set("next_range", next_range))
	}

	goldie.Assert(t, "TestGetNextRange", json.MustMarshalIndent(fixture))
}

func TestJoinFragments(t *testing.T) {
	// A file with a sparse part, and a part which has no range.
	assert.Equal(t, []Range{
		{Offset: 0, Length: 30, IsFragment: true},
		{Offset: 30, Length: 20, IsFragment: true, IsSparse: true},
		{Offset: 50, Length: 10, IsFragment: true},
		{Offset: 70, Length: 10, IsFragment: true},
	}, JoinFragments([]Range{
		{Offset: 0, Length: 10, IsFragment: true},
		{Offset: 10, Length: 20, IsFragment: true},
		{Offset: 30, Length: 10, IsFragment: true, IsSparse: true},
		{Offset: 40, Length: 10, IsFragment: true, IsSparse: true},
		{Offset: 50, Length: 10, IsFragment: true},
		{Offset: 70, Length: 10, IsFragment: true},
	}))

	// Memory regions are separate, even without a gap.
	regions := []Range{
		{Offset: 0, Length: 10},
		{Offset: 10, Length: 10},
		{Offset: 20, Length: 10, IsSparse: true},
		{Offset: 30, Length: 10, IsSparse: true},
	}
	assert.Equal(t, regions, JoinFragments(regions))
}
