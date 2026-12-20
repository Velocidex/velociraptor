//go:build windows
// +build windows

package registry

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Values larger than the 1024 byte pool buffer take the
// ERROR_MORE_DATA retry path in getValue().
func TestGetValueLargerThanPoolBuffer(t *testing.T) {
	key_path := `Software\VelociraptorTestLargeValues`
	key, _, err := registry.CreateKey(registry.CURRENT_USER, key_path,
		registry.ALL_ACCESS)
	assert.NoError(t, err)
	defer func() {
		key.Close()
		registry.DeleteKey(registry.CURRENT_USER, key_path)
	}()

	small_sz := "small"
	large_sz := strings.Repeat("A", 2000)
	large_binary := bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04}, 750)
	large_multi := []string{strings.Repeat("B", 600), strings.Repeat("C", 600)}

	assert.NoError(t, key.SetStringValue("SmallSZ", small_sz))
	assert.NoError(t, key.SetStringValue("LargeSZ", large_sz))
	assert.NoError(t, key.SetExpandStringValue("LargeExpandSZ", large_sz))
	assert.NoError(t, key.SetBinaryValue("LargeBinary", large_binary))
	assert.NoError(t, key.SetStringsValue("LargeMultiSZ", large_multi))

	_, _, value, err := getValue(key, "SmallSZ")
	assert.NoError(t, err)
	assert.Equal(t, small_sz, value)

	_, _, value, err = getValue(key, "LargeSZ")
	assert.NoError(t, err)
	assert.Equal(t, large_sz, value)

	_, _, value, err = getValue(key, "LargeExpandSZ")
	assert.NoError(t, err)
	assert.Equal(t, large_sz, value)

	_, _, value, err = getValue(key, "LargeBinary")
	assert.NoError(t, err)
	assert.Equal(t, large_binary, value)

	_, _, value, err = getValue(key, "LargeMultiSZ")
	assert.NoError(t, err)
	assert.Equal(t, large_multi, value)

	// The same values read through the accessor, the way glob()
	// and artifacts see them.
	scope := vql_subsystem.MakeScope()
	accessor, err := (&RegFileSystemAccessor{}).New(scope)
	assert.NoError(t, err)

	children, err := accessor.ReadDir(`HKEY_CURRENT_USER\` + key_path)
	assert.NoError(t, err)

	seen := make(map[string]interface{})
	for _, c := range children {
		data := c.Data()
		_, has_error := data.Get("Error")
		assert.False(t, has_error, "%v: %v", c.Name(), data)

		v, _ := data.Get("value")
		seen[c.Name()] = v
	}

	assert.Equal(t, 5, len(seen))
	assert.Equal(t, large_sz, seen["LargeSZ"])
	assert.Equal(t, large_binary, seen["LargeBinary"])
	assert.Equal(t, large_multi, seen["LargeMultiSZ"])
}
