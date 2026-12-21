package mcp

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lockedBuffer collects log lines written from the server's goroutines.
type lockedBuffer struct {
	sync.Mutex
	bytes.Buffer
}

func (self *lockedBuffer) Write(p []byte) (int, error) {
	self.Lock()
	defer self.Unlock()
	return self.Buffer.Write(p)
}

func (self *lockedBuffer) String() string {
	self.Lock()
	defer self.Unlock()
	return self.Buffer.String()
}

// serveTestHTTP serves the tools over HTTP with the frontend's
// handler, every request as alice, and returns the endpoint's URL and
// the log. The tests in api/mcp_test.go cover how users are
// identified.
func serveTestHTTP(t *testing.T, api *fakeAPI, opts Options) (string, *lockedBuffer) {
	t.Helper()
	log := &lockedBuffer{}
	handler := NewFrontendHandler(FrontendOptions{
		Server: opts,
		Identify: func(r *http.Request, org string) (string, int, error) {
			return "alice", http.StatusOK, nil
		},
		Backend:        func(user, org string) Backend { return fakeBackendFor(api) },
		SessionTimeout: time.Minute,
		Logger:         slog.New(slog.NewJSONHandler(log, nil)),
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL + HTTPPath, log
}

// withHeaders adds headers to every request.
type withHeaders struct {
	headers map[string]string
	base    http.RoundTripper
}

func (self *withHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for k, v := range self.headers {
		req.Header.Set(k, v)
	}
	return self.base.RoundTrip(req)
}

func connectHTTP(t *testing.T, url string, headers map[string]string,
	client_opts *sdk.ClientOptions) (*sdk.ClientSession, error) {
	t.Helper()
	transport := &sdk.StreamableClientTransport{
		Endpoint: url,
		HTTPClient: &http.Client{Transport: &withHeaders{
			headers: headers, base: http.DefaultTransport}},
		MaxRetries: -1,
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, client_opts)
	session, err := client.Connect(context.Background(), transport, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

// Over HTTP the client sees the same tools as over stdio and can call
// them; the log line names the user, the session and the caller.
func TestHTTPServesTools(t *testing.T) {
	url, log := serveTestHTTP(t, newFake(), Options{})

	session, err := connectHTTP(t, url,
		map[string]string{remoteAddrHeader: "6.6.6.6:666"}, nil)
	require.NoError(t, err)

	over_http, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	over_stdio, err := connect(t, newFake(), Options{}).
		ListTools(context.Background(), nil)
	require.NoError(t, err)
	names := func(r *sdk.ListToolsResult) (out []string) {
		for _, tool := range r.Tools {
			out = append(out, tool.Name)
		}
		return out
	}
	assert.Equal(t, names(over_stdio), names(over_http))
	// A real HTTP session: in-memory and stdio sessions have no ID.
	assert.NotEmpty(t, session.ID())

	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "get_client", Arguments: map[string]any{"client_id": mac}})
	require.NoError(t, err)
	assert.False(t, res.IsError, toolText(t, res))

	line := ""
	for _, l := range strings.Split(log.String(), "\n") {
		if strings.Contains(l, `"tool":"get_client"`) {
			line = l
		}
	}
	require.NotEmpty(t, line, log.String())
	assert.Contains(t, line, `"api_user":"alice"`)
	assert.Contains(t, line, `"session":"`+session.ID()+`"`)
	// The address is the connection's, whatever the client sends.
	assert.Contains(t, line, `"remote":"127.0.0.1:`)
	assert.NotContains(t, line, "6.6.6.6")
}

// A flood of refused requests logs at most rejectLogMax lines a
// minute; the rest are counted.
func TestRejectedRequestsLogIsLimited(t *testing.T) {
	log := &lockedBuffer{}
	limiter := &rejectLog{logger: slog.New(slog.NewJSONHandler(log, nil))}
	req := httptest.NewRequest("POST", HTTPPath, nil)
	for i := 0; i < 50; i++ {
		limiter.log(req, http.StatusUnauthorized)
	}
	assert.Equal(t, rejectLogMax, strings.Count(log.String(), `"msg":"rejected request"`))

	// A minute later the count is logged, and logging starts again.
	limiter.window = limiter.window.Add(-time.Minute)
	limiter.log(req, http.StatusUnauthorized)
	assert.Contains(t, log.String(), `"msg":"rejected requests not logged","count":40`)
	assert.Equal(t, rejectLogMax+1, strings.Count(log.String(), `"msg":"rejected request"`))
}

// Requests a web page made are refused, so a page can't reach the MCP
// through the browser.
func TestHTTPRefusesBrowserRequests(t *testing.T) {
	url, log := serveTestHTTP(t, newFake(), Options{})
	for _, header := range []map[string]string{
		{"Origin": "https://evil.example.com"},
		{"Origin": "null"},
		{"Sec-Fetch-Site": "same-origin"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "none", "Origin": "https://evil.example.com"},
	} {
		req, err := http.NewRequest("POST", url, strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, http.StatusForbidden, res.StatusCode, "%v", header)

		_, err = connectHTTP(t, url, header, nil)
		assert.Error(t, err, "%v", header)
	}
	assert.Contains(t, log.String(), `"status":403`)

	// "none": the user, not a page, started the request, as an
	// Electron app's own network stack may say. It gets through.
	_, err := connectHTTP(t, url, map[string]string{"Sec-Fetch-Site": "none"}, nil)
	assert.NoError(t, err)
}

// A confirmation reaches the person over HTTP, and only a yes
// collects.
func TestHTTPConfirmationRoundTrip(t *testing.T) {
	for _, c := range []struct {
		action  string
		confirm bool
		want    int
	}{{"accept", true, 1}, {"accept", false, 0}, {"decline", false, 0}} {
		api := newFake()
		url, _ := serveTestHTTP(t, api, collectTier)
		asked := []string{}
		session, err := connectHTTP(t, url, nil,
			answering(c.action, c.confirm, &asked))
		require.NoError(t, err)

		res := forceWindowsPslist(t, session)
		assert.Equal(t, c.want == 0, res.IsError, "%v: %s", c, toolText(t, res))
		require.Len(t, asked, 1, "%v", c)
		assert.Contains(t, asked[0], "Windows.System.Pslist")
		assert.Len(t, api.collected, c.want, "%v", c)
	}
}
