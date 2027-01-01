package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/utils/yaml"
)

func writeTestAPIConfig(t *testing.T, dir, filename, commonName, connStr string) (string, string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: commonName,
		},
		NotBefore: time.Now().Add(-time.Hour),
		NotAfter:  time.Now().Add(time.Hour),
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)

	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: der,
	})
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(der))

	apiCfg := &config_proto.ApiClientConfig{
		ClientCert:          string(certPEM),
		ApiConnectionString: connStr,
		Name:                "ignored_in_favor_of_cn",
	}

	raw, err := yaml.Marshal(apiCfg)
	require.NoError(t, err)

	path := filepath.Join(dir, filename)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	return path, fingerprint
}

func TestWithEnvApiLoader(t *testing.T) {
	const envVar = "TEST_VELOCIRAPTOR_API_CONFIG"

	t.Run("loads valid api config from env var", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath, expectedFP := writeTestAPIConfig(
			t, dir, "api.yaml", "env_api_user", "127.0.0.1:8001")
		t.Setenv(envVar, cfgPath)

		cfg, err := new(Loader).
			WithEnvApiLoader(envVar).
			WithNullLoader().
			LoadAndValidate()
		require.NoError(t, err)
		require.NotNil(t, cfg.ApiConfig)
		assert.Equal(t, "env_api_user", cfg.ApiConfig.Name)
		assert.Equal(t, expectedFP, cfg.ApiConfig.ClientCertFingerprint)
		assert.Equal(t, "127.0.0.1:8001", cfg.ApiConfig.ApiConnectionString)
	})

	t.Run("unset env var falls through to next loader", func(t *testing.T) {
		t.Setenv(envVar, "")

		cfg, err := new(Loader).
			WithEnvApiLoader(envVar).
			WithNullLoader().
			LoadAndValidate()
		require.NoError(t, err)
		assert.Nil(t, cfg.ApiConfig)
	})

	t.Run("missing file returns hard error without falling through", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist.yaml")
		t.Setenv(envVar, missing)

		cfg, err := new(Loader).
			WithEnvApiLoader(envVar).
			WithNullLoader().
			LoadAndValidate()
		require.Error(t, err)
		assert.Nil(t, cfg)
		assert.Contains(t, err.Error(), "EnvApiLoader:")
	})

	t.Run("invalid yaml returns hard error without falling through", func(t *testing.T) {
		badPath := filepath.Join(t.TempDir(), "bad.yaml")
		require.NoError(t, os.WriteFile(badPath, []byte("not_a_field: true\n"), 0600))
		t.Setenv(envVar, badPath)

		cfg, err := new(Loader).
			WithEnvApiLoader(envVar).
			WithNullLoader().
			LoadAndValidate()
		require.Error(t, err)
		assert.Nil(t, cfg)
		assert.Contains(t, err.Error(), "EnvApiLoader:")
	})

	t.Run("explicit api_config flag takes precedence over env var", func(t *testing.T) {
		dir := t.TempDir()
		envPath, _ := writeTestAPIConfig(
			t, dir, "env_api.yaml", "env_user", "127.0.0.1:8001")
		flagPath, flagFP := writeTestAPIConfig(
			t, dir, "flag_api.yaml", "flag_user", "127.0.0.1:8002")
		t.Setenv(envVar, envPath)

		cfg, err := new(Loader).
			WithApiLoader(flagPath).
			WithEnvApiLoader(envVar).
			WithNullLoader().
			LoadAndValidate()
		require.NoError(t, err)
		require.NotNil(t, cfg.ApiConfig)
		assert.Equal(t, "flag_user", cfg.ApiConfig.Name)
		assert.Equal(t, flagFP, cfg.ApiConfig.ClientCertFingerprint)
		assert.Equal(t, "127.0.0.1:8002", cfg.ApiConfig.ApiConnectionString)
	})
}
