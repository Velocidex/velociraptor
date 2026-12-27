package mock

import (
	"testing"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func TestMock(t *testing.T) {
	in := ordereddict.NewDict().
		Set("/var/tmp/foo.txt", ordereddict.NewDict().
			Set("content", "Hello world").
			Set("data", ordereddict.NewDict().
				Set("DevMajor", 8))).
		Set("/var/tmp/bar.txt", ordereddict.NewDict().
			Set("content", "Goodbye world").
			Set("data", ordereddict.NewDict().
				Set("DevMajor", 8)))

	parsed, err := parseFileSystem(in)
	assert.NoError(t, err)

	goldie.AssertJson(t, "TestMock", parsed)
}
