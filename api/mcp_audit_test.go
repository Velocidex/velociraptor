package api

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The service's certificate is replaced in the last quarter of its
// life, and kept if that fails.
func TestMCPCertificateRenewal(t *testing.T) {
	issued := time.Unix(1700000000, 0)
	day := 24 * time.Hour
	at := func(now time.Time) func() { return utils.MockTime(utils.NewMockClock(now)) }
	cert := func(from time.Time) *tls.Certificate {
		return &tls.Certificate{Leaf: &x509.Certificate{
			NotBefore: from, NotAfter: from.Add(100 * day)}}
	}
	calls := 0
	var fail error
	first := cert(issued)
	get := renewCertificate(first, &logging.LogContext{Logger: logrus.New()},
		func() ([]tls.Certificate, error) {
			calls++
			if fail != nil {
				return nil, fail
			}
			return []tls.Certificate{*cert(utils.GetTime().Now())}, nil
		})
	served := func(day_number int) *tls.Certificate {
		defer at(issued.Add(time.Duration(day_number) * day))()
		got, err := get(nil)
		assert.NoError(t, err)
		return got
	}

	assert.Same(t, first, served(74))
	assert.Equal(t, 0, calls)

	fail = errors.New("no CA")
	assert.Same(t, first, served(76))
	assert.Same(t, first, served(76))
	assert.Equal(t, 1, calls)

	fail = nil
	renewed := served(77)
	assert.Equal(t, issued.Add(177*day), renewed.Leaf.NotAfter)
	assert.Same(t, renewed, served(100))
	assert.Equal(t, 2, calls)
}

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
// logger would take <...> for color markup.
func TestMCPLogText(t *testing.T) {
	line := `msg="tool call" args="{\"query\":\"SELECT * FROM clients() WHERE a <b> 1 AND x() AND c </> 2\"}"` + "\n"
	got := mcpLogText(line)
	assert.NotContains(t, got, "<")
	assert.NotContains(t, got, ">")
	assert.Contains(t, got, `a \u003cb\u003e 1 AND x() AND c \u003c/\u003e 2`)
}
