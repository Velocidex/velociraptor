package uploads

import (
	"sort"
)

// Find the current range blocking offset and the next range after
// offset. If the offset does not correspond to a current range, then
// current_range is nil. Similarly if there is no next range,
// next_range is nil.

// We assume ranges are sorted of Offset and do not overlap.
func GetNextRange(offset int64, ranges []*Range) (current_range, next_range *Range) {
	idx := sort.Search(len(ranges), func(i int) bool {
		end := ranges[i].Offset + ranges[i].Length
		return end > offset
	})

	if idx >= len(ranges) {
		return nil, nil
	}

	if ranges[idx].Offset <= offset {
		current_range = ranges[idx]
	} else {
		next_range = ranges[idx]
	}

	return current_range, next_range
}

// Joins the fragments which follow each other in the file. All other
// ranges stay the same.
func JoinFragments(ranges []Range) []Range {
	result := make([]Range, 0, len(ranges))
	for _, rng := range ranges {
		if len(result) > 0 {
			last := &result[len(result)-1]
			if last.IsFragment && rng.IsFragment &&
				last.IsSparse == rng.IsSparse &&
				last.Offset+last.Length == rng.Offset {
				last.Length += rng.Length
				continue
			}
		}
		result = append(result, rng)
	}
	return result
}
