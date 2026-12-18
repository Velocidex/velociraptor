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

// Tool arguments reach the frontend's log with nothing removed: the
// logger would take <...> for colour markup.
func TestMCPLogText(t *testing.T) {
	line := `msg="tool call" args="{\"query\":\"SELECT * FROM clients() WHERE a <b> 1 AND x() AND c </> 2\"}"` + "\n"
	got := mcpLogText(line)
	assert.NotContains(t, got, "<")
	assert.NotContains(t, got, ">")
	assert.Contains(t, got, `a \u003cb\u003e 1 AND x() AND c \u003c/\u003e 2`)
}
