package functions

import (
	"context"
	"testing"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func TestSubStrFunction(t *testing.T) {
	ctx := context.Background()
	scope := vql_subsystem.MakeScope()
	defer scope.Close()

	call := func(str string, start, end int) interface{} {
		args := ordereddict.NewDict().
			Set("str", str).
			Set("start", start).
			Set("end", end)
		return (&SubStrFunction{}).Call(ctx, scope, args)
	}

	// Normal behaviour
	assert.Equal(t, "hello", call("hello", 0, 0))
	assert.Equal(t, "el", call("hello", 1, 3))
	// End beyond the string length is clamped
	assert.Equal(t, "ello", call("hello", 1, 100))
	// Indices count runes, not bytes
	assert.Equal(t, "l", call("héllo", 2, 3))

	// A start index at or beyond the end of the string must
	// produce the empty string, not the whole string
	assert.Equal(t, "", call("abc", 3, 0))
	assert.Equal(t, "", call("abc", 5, 0))

	// Non-UTF8 (binary) bytes must be sliced by byte offset, not corrupted
	// by a conversion to runes (see issue #2478).
	bin := string([]byte{0xff, 0xfe, 0xfd, 0xfc})
	assert.Equal(t, bin, call(bin, 0, 0))
	assert.Equal(t, string([]byte{0xfe, 0xfd}), call(bin, 1, 3))
}
