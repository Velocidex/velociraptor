package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/crypto"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The service uses the certificate in the config as it is, and
// refuses one that agents would refuse.
func TestMCPCertificate(t *testing.T) {
	ca, err := crypto.GenerateCACert(2048)
	assert.NoError(t, err)
	config_obj := &config_proto.Config{
		Client:   &config_proto.ClientConfig{CaCertificate: ca.Cert},
		CA:       &config_proto.CAConfig{PrivateKey: ca.PrivateKey},
		Frontend: &config_proto.FrontendConfig{Hostname: "vr.example.com"},
		MCP:      &config_proto.MCPConfig{BindPort: 8443},
	}

	_, err = mcpCertificates(config_obj)
	assert.ErrorContains(t, err, "no MCP.certificate")
	assert.ErrorContains(t, err, "config reissue_certs")

	assert.NoError(t, crypto.UpdateMCPCert(config_obj, false))
	first, err := mcpCertificates(config_obj)
	assert.NoError(t, err)
	again, err := mcpCertificates(config_obj)
	assert.NoError(t, err)
	assert.Equal(t, first[0].Leaf.Raw, again[0].Leaf.Raw)

	assert.Empty(t, mcpExpiryWarning(first[0].Leaf))
	closer := utils.MockTime(utils.NewMockClock(
		first[0].Leaf.NotAfter.Add(-29 * 24 * time.Hour)))
	assert.Contains(t, mcpExpiryWarning(first[0].Leaf), "expires at")
	closer()

	closer = utils.MockTime(utils.NewMockClock(
		first[0].Leaf.NotAfter.Add(time.Hour)))
	assert.Contains(t, mcpExpiryWarning(first[0].Leaf), "expired at")
	_, err = mcpCertificates(config_obj)
	closer()
	assert.ErrorContains(t, err, "MCP.certificate is valid from")

	config_obj.Frontend.Hostname = "other.example.com"
	_, err = mcpCertificates(config_obj)
	assert.ErrorContains(t, err, "not for Frontend.hostname")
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
