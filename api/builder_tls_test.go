package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

// A self signed certificate for localhost, as PEM.
func makeTestCertificate(t *testing.T) (cert_pem, key_pem string, pool *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(
		rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	key_der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(leaf)

	cert_pem = string(pem.EncodeToMemory(
		&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	key_pem = string(pem.EncodeToMemory(
		&pem.Block{Type: "EC PRIVATE KEY", Bytes: key_der}))
	return cert_pem, key_pem, pool
}

func makeTLSTestConfig(cert_pem, key_pem string) *config_proto.Config {
	return &config_proto.Config{
		Frontend: &config_proto.FrontendConfig{
			Certificate: cert_pem,
			PrivateKey:  key_pem,
		},
	}
}

// Connect to a server using the TLS config and return the key
// exchange the connection negotiated.
func handshake(t *testing.T, server_config *tls.Config,
	client_config *tls.Config) (tls.CurveID, error) {
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server_config)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// The handshake runs on the first read.
		_ = conn.(*tls.Conn).Handshake()
	}()

	conn, err := tls.Dial("tcp", listener.Addr().String(), client_config)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	return conn.ConnectionState().CurveID, nil
}

func TestTLSConfigKeyExchange(t *testing.T) {
	cert_pem, key_pem, pool := makeTestCertificate(t)

	server_config := &tls.Config{}
	err := getTLSConfig(makeTLSTestConfig(cert_pem, key_pem), server_config)
	if err != nil {
		t.Fatal(err)
	}

	if server_config.MinVersion != tls.VersionTLS13 {
		t.Fatalf("Expected TLS 1.3 minimum, got %x", server_config.MinVersion)
	}

	client := func(curves ...tls.CurveID) *tls.Config {
		return &tls.Config{
			RootCAs:          pool,
			ServerName:       "localhost",
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: curves,
		}
	}

	// A client that offers nothing special uses the hybrid post
	// quantum key exchange.
	curve, err := handshake(t, server_config, client())
	if err != nil {
		t.Fatalf("Default client: %v", err)
	}
	if curve != tls.X25519MLKEM768 {
		t.Fatalf("Default client negotiated %v, want X25519MLKEM768", curve)
	}

	// Every hybrid group works when it is the only one offered.
	for _, hybrid := range []tls.CurveID{
		tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024} {
		curve, err := handshake(t, server_config, client(hybrid))
		if err != nil {
			t.Fatalf("Client offering only %v: %v", hybrid, err)
		}
		if curve != hybrid {
			t.Fatalf("Client offering only %v negotiated %v", hybrid, curve)
		}
	}

	// Clients that only know the classical NIST curves still connect.
	for _, classical := range []tls.CurveID{
		tls.CurveP521, tls.CurveP384, tls.CurveP256} {
		curve, err := handshake(t, server_config, client(classical))
		if err != nil {
			t.Fatalf("Client offering only %v: %v", classical, err)
		}
		if curve != classical {
			t.Fatalf("Client offering only %v negotiated %v", classical, curve)
		}
	}
}

// The user can ask for the default TLS settings.
func TestTLSConfigAllowWeakTlsServer(t *testing.T) {
	cert_pem, key_pem, _ := makeTestCertificate(t)

	config_obj := makeTLSTestConfig(cert_pem, key_pem)
	config_obj.Client = &config_proto.ClientConfig{
		Crypto: &config_proto.CryptoConfig{AllowWeakTlsServer: true},
	}

	server_config := &tls.Config{}
	err := getTLSConfig(config_obj, server_config)
	if err != nil {
		t.Fatal(err)
	}

	if server_config.MinVersion != 0 || len(server_config.CurvePreferences) != 0 {
		t.Fatalf("Expected the defaults to be left alone, got %v %v",
			server_config.MinVersion, server_config.CurvePreferences)
	}
}
