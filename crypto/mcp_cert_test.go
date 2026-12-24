package crypto

import (
	"crypto/tls"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

func TestUpdateMCPCert(t *testing.T) {
	ca, err := GenerateCACert(2048)
	require.NoError(t, err)
	config_obj := &config_proto.Config{
		Client:   &config_proto.ClientConfig{CaCertificate: ca.Cert},
		CA:       &config_proto.CAConfig{PrivateKey: ca.PrivateKey},
		Frontend: &config_proto.FrontendConfig{Hostname: "vr.example.com"},
	}

	// The service is off, or uses the operator's own certificate.
	require.NoError(t, UpdateMCPCert(config_obj, true))
	config_obj.MCP = &config_proto.MCPConfig{}
	require.NoError(t, UpdateMCPCert(config_obj, true))
	config_obj.MCP.BindPort = 8443
	config_obj.Frontend.TlsCertificateFilename = "cert.pem"
	require.NoError(t, UpdateMCPCert(config_obj, true))
	require.Empty(t, config_obj.MCP.Certificate)
	config_obj.Frontend.TlsCertificateFilename = ""

	update := func(new_key bool) (cert, key string) {
		require.NoError(t, UpdateMCPCert(config_obj, new_key))
		pair, err := tls.X509KeyPair([]byte(config_obj.MCP.Certificate),
			[]byte(config_obj.MCP.PrivateKey))
		require.NoError(t, err)
		require.NoError(t, pair.Leaf.VerifyHostname(config_obj.Frontend.Hostname))
		return config_obj.MCP.Certificate, config_obj.MCP.PrivateKey
	}

	// Reissuing makes a missing certificate, then keeps its key.
	cert1, key1 := update(false)
	cert2, key2 := update(false)
	require.NotEqual(t, cert1, cert2)
	require.Equal(t, key1, key2)

	// Reissuing uses the configured validity, as a new certificate does.
	config_obj.Security = &config_proto.Security{CertificateValidityDays: 730}
	update(false)
	pair, err := tls.X509KeyPair([]byte(config_obj.MCP.Certificate),
		[]byte(config_obj.MCP.PrivateKey))
	require.NoError(t, err)
	require.Equal(t, 730*24*time.Hour,
		pair.Leaf.NotAfter.Sub(pair.Leaf.NotBefore))

	// Rotating replaces the key.
	_, key3 := update(true)
	require.NotEqual(t, key2, key3)

	// A certificate from another CA is the operator's: keep it.
	other_ca, err := GenerateCACert(2048)
	require.NoError(t, err)
	other := &config_proto.Config{
		Client: &config_proto.ClientConfig{CaCertificate: other_ca.Cert},
		CA:     &config_proto.CAConfig{PrivateKey: other_ca.PrivateKey},
	}
	foreign, err := GenerateServerCert(other, "vr.example.com")
	require.NoError(t, err)
	our_cert, our_key := config_obj.MCP.Certificate, config_obj.MCP.PrivateKey
	config_obj.MCP.Certificate = foreign.Cert
	config_obj.MCP.PrivateKey = "a key in another format"
	require.NoError(t, UpdateMCPCert(config_obj, false))
	require.NoError(t, UpdateMCPCert(config_obj, true))
	require.Equal(t, foreign.Cert, config_obj.MCP.Certificate)
	config_obj.MCP.Certificate = our_cert
	config_obj.MCP.PrivateKey = our_key

	// The new name gets a certificate of its own.
	config_obj.Frontend.Hostname = "192.0.2.1"
	update(false)
}
