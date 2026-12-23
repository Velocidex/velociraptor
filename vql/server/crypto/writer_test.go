package crypto

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestApplyWriteCryptoFileDefaults(t *testing.T) {
	arg := &WriteCryptFilePluginArgs{}
	applyWriteCryptoFileDefaults(arg)

	assert.Equal(t, uint64(1000), arg.MaxRows)
	assert.Equal(t, uint64(60), arg.MaxWait)
	assert.Equal(t, uint64(1024*1024*1024), arg.MaxSize, "default max_size should be 1 GiB")

	custom := &WriteCryptFilePluginArgs{
		MaxRows: 50,
		MaxWait: 10,
		MaxSize: 4096,
	}
	applyWriteCryptoFileDefaults(custom)

	assert.Equal(t, uint64(50), custom.MaxRows)
	assert.Equal(t, uint64(10), custom.MaxWait)
	assert.Equal(t, uint64(4096), custom.MaxSize)
}
