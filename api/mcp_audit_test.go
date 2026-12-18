package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Refusals are audited at most mcpAuditMax a minute; the rest are
// counted once the minute is over.
func TestMCPAuditLimit(t *testing.T) {
	now := time.Unix(1000, 0)
	limit := &auditLimit{now: func() time.Time { return now }}
	for i := 0; i < mcpAuditMax; i++ {
		ok, skipped := limit.allow()
		assert.True(t, ok)
		assert.Equal(t, 0, skipped)
	}
	for i := 0; i < 5; i++ {
		ok, _ := limit.allow()
		assert.False(t, ok)
	}
	now = now.Add(time.Minute)
	ok, skipped := limit.allow()
	assert.True(t, ok)
	assert.Equal(t, 5, skipped)
	ok, skipped = limit.allow()
	assert.True(t, ok)
	assert.Equal(t, 0, skipped)
}
