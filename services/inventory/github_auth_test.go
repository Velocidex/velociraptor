package inventory

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

func TestApplyGithubAuthHeader(t *testing.T) {
	t.Run("attaches bearer token for api.github.com and github.com over HTTPS", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "ghp_testtoken123")
		t.Setenv("GH_TOKEN", "")

		apiReq, err := http.NewRequest("GET", "https://api.github.com/repos/Velocidex/velociraptor/releases/latest", nil)
		require.NoError(t, err)
		applyGithubAuthHeader(apiReq)
		assert.Equal(t, "Bearer ghp_testtoken123", apiReq.Header.Get("Authorization"))
		assert.Equal(t, "application/vnd.github+json", apiReq.Header.Get("Accept"))

		dlReq, err := http.NewRequest("GET", "https://github.com/Velocidex/velociraptor/releases/download/v1/tool.exe", nil)
		require.NoError(t, err)
		applyGithubAuthHeader(dlReq)
		assert.Equal(t, "Bearer ghp_testtoken123", dlReq.Header.Get("Authorization"))
		assert.Empty(t, dlReq.Header.Get("Accept"))
	})

	t.Run("falls back to GH_TOKEN and prefers GITHUB_TOKEN", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "")
		t.Setenv("GH_TOKEN", "ghp_fallback")

		req, err := http.NewRequest("GET", "https://api.github.com/repos/Velocidex/velociraptor/releases/latest", nil)
		require.NoError(t, err)
		applyGithubAuthHeader(req)
		assert.Equal(t, "Bearer ghp_fallback", req.Header.Get("Authorization"))

		t.Setenv("GITHUB_TOKEN", "ghp_primary")
		req2, err := http.NewRequest("GET", "https://api.github.com/repos/Velocidex/velociraptor/releases/latest", nil)
		require.NoError(t, err)
		applyGithubAuthHeader(req2)
		assert.Equal(t, "Bearer ghp_primary", req2.Header.Get("Authorization"))
	})

	t.Run("never leaks token to non-github hosts or plaintext HTTP", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "ghp_secret")
		t.Setenv("GH_TOKEN", "")

		disallowed := []string{
			"http://api.github.com/repos/Velocidex/velociraptor/releases/latest",
			"http://github.com/Velocidex/velociraptor/releases/download/v1/tool.exe",
			"https://example.com/file.exe",
			"https://github.com.evil.example/file.exe",
			"https://evil-github.com/file.exe",
			"https://objects.githubusercontent.com/some-signed-s3-blob",
		}
		for _, rawURL := range disallowed {
			req, err := http.NewRequest("GET", rawURL, nil)
			require.NoError(t, err)
			applyGithubAuthHeader(req)
			assert.Empty(t, req.Header.Get("Authorization"), "must not attach auth header for %s", rawURL)
		}
	})

	t.Run("no header when tokens are unset and preserves existing Authorization", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "")
		t.Setenv("GH_TOKEN", "")

		req, err := http.NewRequest("GET", "https://api.github.com/repos/Velocidex/velociraptor/releases/latest", nil)
		require.NoError(t, err)
		applyGithubAuthHeader(req)
		assert.Empty(t, req.Header.Get("Authorization"))

		t.Setenv("GITHUB_TOKEN", "ghp_new")
		req.Header.Set("Authorization", "Bearer existing")
		applyGithubAuthHeader(req)
		assert.Equal(t, "Bearer existing", req.Header.Get("Authorization"))
	})
}

type recordingHTTPClient struct {
	headersByURL map[string]http.Header
	responses    map[string]string
}

func (r *recordingHTTPClient) Transport() http.RoundTripper { return nil }

func (r *recordingHTTPClient) Do(req *http.Request) (*http.Response, error) {
	if r.headersByURL == nil {
		r.headersByURL = make(map[string]http.Header)
	}
	r.headersByURL[req.URL.String()] = req.Header.Clone()
	body := r.responses[req.URL.String()]
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader([]byte(body))),
	}, nil
}

func TestGetGithubReleaseUsesToken(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_release_token")
	t.Setenv("GH_TOKEN", "")

	apiURL := "https://api.github.com/repos/Velocidex/velociraptor/releases/latest"
	client := &recordingHTTPClient{
		responses: map[string]string{
			apiURL: `{"assets":[{"name":"uac-linux.tar.gz","browser_download_url":"https://github.com/Velocidex/velociraptor/releases/download/v1/uac-linux.tar.gz"}]}`,
		},
	}

	dlURL, err := getGithubRelease(
		context.Background(),
		client,
		&config_proto.Config{},
		&artifacts_proto.Tool{
			Name:             "UAC",
			GithubProject:    "Velocidex/velociraptor",
			GithubAssetRegex: `uac-linux\.tar\.gz`,
		},
	)
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/Velocidex/velociraptor/releases/download/v1/uac-linux.tar.gz", dlURL)
	assert.Equal(t, "Bearer ghp_release_token", client.headersByURL[apiURL].Get("Authorization"))
}
