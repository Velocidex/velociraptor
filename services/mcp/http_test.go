package mcp

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
)

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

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

// serveTestHTTP serves the tools over HTTP with testToken and returns
// the endpoint's URL and the log.
func serveTestHTTP(t *testing.T, api *fakeAPI, opts Options) (string, *lockedBuffer) {
	t.Helper()
	log := &lockedBuffer{}
	opts.Logger = slog.New(slog.NewJSONHandler(log, nil))
	server := newServer(func() api_proto.APIClient { return api }, opts)
	ts := httptest.NewServer(newHTTPHandler(server, []byte(testToken),
		time.Minute, nil, opts.Logger))
	t.Cleanup(ts.Close)
	return ts.URL + HTTPPath, log
}

// bearer adds an Authorization header, and any others, to every
// request.
type bearer struct {
	token   string
	headers map[string]string
	base    http.RoundTripper
}

func (self *bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if self.token != "" {
		req.Header.Set("Authorization", "Bearer "+self.token)
	}
	for k, v := range self.headers {
		req.Header.Set(k, v)
	}
	return self.base.RoundTrip(req)
}

func connectHTTP(t *testing.T, url, token string, headers map[string]string,
	client_opts *sdk.ClientOptions) (*sdk.ClientSession, error) {
	t.Helper()
	transport := &sdk.StreamableClientTransport{
		Endpoint: url,
		HTTPClient: &http.Client{Transport: &bearer{
			token: token, headers: headers, base: http.DefaultTransport}},
		MaxRetries: -1,
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, client_opts)
	session, err := client.Connect(context.Background(), transport, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

// Without the token, or with the wrong one, nothing gets through.
func TestHTTPRejectsMissingOrWrongToken(t *testing.T) {
	url, log := serveTestHTTP(t, newFake(), Options{})

	for _, token := range []string{"", "wrong", testToken + "x"} {
		req, err := http.NewRequest("POST", url, strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "token %q", token)

		_, err = connectHTTP(t, url, token, nil, nil)
		assert.Error(t, err, "token %q", token)
	}
	assert.Contains(t, log.String(), `"msg":"rejected request"`)
	assert.Contains(t, log.String(), `"status":401`)
}

// With the token, the client sees the same tools as over stdio and
// can call them; the log line names the session and the caller.
func TestHTTPServesToolsWithToken(t *testing.T) {
	url, log := serveTestHTTP(t, newFake(), Options{})

	session, err := connectHTTP(t, url, testToken,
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

// Behind a reverse proxy on the same host, requests reach a loopback
// address with the proxy's public Host header. The token is the
// guard, not the Host header.
func TestHTTPServesBehindAProxyOnLoopback(t *testing.T) {
	url, _ := serveTestHTTP(t, newFake(), Options{})
	require.True(t, strings.HasPrefix(url, "http://127.0.0.1:"), url)

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
		`{"protocolVersion":"2025-06-18","capabilities":{},` +
		`"clientInfo":{"name":"proxy","version":"1"}}}`
	for _, c := range []struct {
		token string
		want  int
	}{{testToken, http.StatusOK}, {"wrong", http.StatusUnauthorized}} {
		req, err := http.NewRequest("POST", url, strings.NewReader(initialize))
		require.NoError(t, err)
		req.Host = "mcp-host.example.com"
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, c.want, res.StatusCode, "token %q", c.token)
	}
}

// Requests a web page made are refused, even with the token, so a
// page can't reach the MCP through the browser.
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
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, http.StatusForbidden, res.StatusCode, "%v", header)

		_, err = connectHTTP(t, url, testToken, header, nil)
		assert.Error(t, err, "%v", header)
	}
	assert.Contains(t, log.String(), `"status":403`)

	// "none": the user, not a page, started the request, as an
	// Electron app's own network stack may say. It gets through.
	_, err := connectHTTP(t, url, testToken,
		map[string]string{"Sec-Fetch-Site": "none"}, nil)
	assert.NoError(t, err)
}

func TestParseAllowedOrigins(t *testing.T) {
	origins, err := ParseAllowedOrigins(
		" https://App.Example.com:443/ , vscode-file://vscode-app,,http://localhost:8080")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"https://app.example.com":  true,
		"vscode-file://vscode-app": true,
		"http://localhost:8080":    true,
	}, origins)

	origins, err = ParseAllowedOrigins("")
	require.NoError(t, err)
	assert.Empty(t, origins)

	// "*" and "null" would let any page, or any sandboxed page, in.
	for _, wild := range []string{"*", "null", "NULL"} {
		_, err := ParseAllowedOrigins(wild)
		assert.ErrorContains(t, err, "any page", wild)
	}
	// Plain HTTP only from this machine.
	for _, local := range []string{"http://localhost", "http://127.0.0.1:3000",
		"http://[::1]:3000", "HTTP://LOCALHOST:80"} {
		_, err := ParseAllowedOrigins(local)
		assert.NoError(t, err, local)
	}
	for _, remote := range []string{"http://app.example.com", "http://10.0.0.5:8080",
		"http://localhost.example.com"} {
		_, err := ParseAllowedOrigins(remote)
		assert.ErrorContains(t, err, "plain HTTP", remote)
	}
	for _, bad := range []string{"app.example.com",
		"https://a.example.com/path", "https://a.example.com?x=1",
		"https://a.example.com#f", "https://user@a.example.com", "https://"} {
		_, err := ParseAllowedOrigins(bad)
		assert.Error(t, err, bad)
	}
}

// An allowed origin gets CORS replies, so a client in a browser or
// webview can work, and it still needs the token. Other origins are
// refused as before.
func TestHTTPAllowedOrigin(t *testing.T) {
	const app = "https://app.example.com"
	log := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(log, nil))
	server := newServer(func() api_proto.APIClient { return newFake() },
		Options{Logger: logger})
	ts := httptest.NewServer(newHTTPHandler(server, []byte(testToken),
		time.Minute, map[string]bool{app: true}, logger))
	t.Cleanup(ts.Close)
	url := ts.URL + HTTPPath

	do := func(method, origin, token string, extra map[string]string) *http.Response {
		req, err := http.NewRequest(method, url, strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":`+
				`{"protocolVersion":"2025-06-18","capabilities":{},`+
				`"clientInfo":{"name":"page","version":"1"}}}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		return res
	}

	// The browser's preflight, which carries no token.
	res := do("OPTIONS", app, "", map[string]string{
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "authorization,content-type"})
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	assert.Equal(t, app, res.Header.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, res.Header.Get("Access-Control-Allow-Headers"), "Authorization")
	assert.Contains(t, res.Header.Get("Access-Control-Allow-Methods"), "POST")
	assert.Empty(t, res.Header.Get("Access-Control-Allow-Credentials"))

	// Newer protocol versions send headers named after the call; the
	// preflight allows the ones the browser asks for.
	res = do("OPTIONS", app, "", map[string]string{
		"Access-Control-Request-Method": "POST",
		"Access-Control-Request-Headers": "authorization,content-type,mcp-method," +
			"mcp-name,mcp-protocol-version,mcp-param-client-id"})
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	allowed := strings.ToLower(res.Header.Get("Access-Control-Allow-Headers"))
	for _, name := range []string{"authorization", "content-type", "mcp-method",
		"mcp-name", "mcp-protocol-version", "mcp-param-client-id"} {
		assert.Contains(t, allowed, name)
	}

	// Anything but header names is not echoed back.
	res = do("OPTIONS", app, "", map[string]string{
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "mcp-method, x\"y"})
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
	assert.NotContains(t, res.Header.Get("Access-Control-Allow-Headers"), `x"y`)
	assert.Contains(t, res.Header.Get("Access-Control-Allow-Headers"), "Authorization")

	// With the token: served, readable by the page, session ID exposed.
	res = do("POST", app, testToken, map[string]string{"Sec-Fetch-Site": "cross-site"})
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, app, res.Header.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, res.Header.Get("Access-Control-Expose-Headers"), "Mcp-Session-Id")
	assert.NotEmpty(t, res.Header.Get("Mcp-Session-Id"))

	// The origin doesn't replace the token.
	res = do("POST", app, "", nil)
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	res = do("POST", app, "wrong", nil)
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)

	// Browsers send the origin in lower case; matching ignores case.
	res = do("POST", "HTTPS://APP.EXAMPLE.COM", testToken, nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)

	// Any other origin is refused, preflight included, and gets no
	// CORS headers.
	for _, other := range []string{"https://evil.example.com",
		"https://app.example.com:8443", "http://app.example.com", "null"} {
		res = do("POST", other, testToken, nil)
		assert.Equal(t, http.StatusForbidden, res.StatusCode, other)
		assert.Empty(t, res.Header.Get("Access-Control-Allow-Origin"), other)
		res = do("OPTIONS", other, "", map[string]string{
			"Access-Control-Request-Method": "POST"})
		assert.Equal(t, http.StatusForbidden, res.StatusCode, other)
	}

	// Without Origin, nothing changes.
	res = do("POST", "", testToken, nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Empty(t, res.Header.Get("Access-Control-Allow-Origin"))

	// Browsers leave Origin off a same-origin GET, such as a client's
	// event stream, when the page is served from the MCP's own address.
	// Its Host decides, so a DNS-rebinding page's Host doesn't pass.
	// A session started from the page, then its event stream.
	init, err := http.NewRequest("POST", url, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":`+
			`{"protocolVersion":"2025-06-18","capabilities":{},`+
			`"clientInfo":{"name":"page","version":"1"}}}`))
	require.NoError(t, err)
	init.Header.Set("Content-Type", "application/json")
	init.Header.Set("Accept", "application/json, text/event-stream")
	init.Header.Set("Origin", app)
	init.Header.Set("Authorization", "Bearer "+testToken)
	res, err = http.DefaultClient.Do(init)
	require.NoError(t, err)
	_ = res.Body.Close()
	session_id := res.Header.Get("Mcp-Session-Id")
	require.NotEmpty(t, session_id)

	same_origin := func(host string) int {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		require.NoError(t, err)
		req.Host = host
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", session_id)
		req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		return res.StatusCode
	}
	assert.Equal(t, http.StatusOK, same_origin("app.example.com"))
	assert.Equal(t, http.StatusForbidden, same_origin("evil.example.com"))
	assert.Equal(t, http.StatusForbidden, same_origin("app.example.com:8443"))

	// A whole session from the allowed origin works.
	session, err := connectHTTP(t, url, testToken,
		map[string]string{"Origin": app, "Sec-Fetch-Site": "cross-site"}, nil)
	require.NoError(t, err)
	_, err = session.ListTools(context.Background(), nil)
	require.NoError(t, err)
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
		session, err := connectHTTP(t, url, testToken, nil,
			answering(c.action, c.confirm, &asked))
		require.NoError(t, err)

		res := forceWindowsPslist(t, session)
		assert.Equal(t, c.want == 0, res.IsError, "%v: %s", c, toolText(t, res))
		require.Len(t, asked, 1, "%v", c)
		assert.Contains(t, asked[0], "Windows.System.Pslist")
		assert.Len(t, api.collected, c.want, "%v", c)
	}
}

func TestListenRefusesPlainHTTPOffLoopback(t *testing.T) {
	_, _, err := listenHTTP(HTTPOptions{Addr: "0.0.0.0:0", Token: []byte(testToken)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing plain HTTP")

	listener, url, err := listenHTTP(HTTPOptions{
		Addr: "127.0.0.1:0", Token: []byte(testToken)})
	require.NoError(t, err)
	_ = listener.Close()
	assert.True(t, strings.HasPrefix(url, "http://127.0.0.1:"), url)
}

// A TLS key others can read is refused, like the token file.
func TestListenRefusesAReadableTLSKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits on Windows")
	}
	cert_file, key_file := writeTestCert(t)
	require.NoError(t, os.Chmod(key_file, 0644))
	_, _, err := listenHTTP(HTTPOptions{Addr: "127.0.0.1:0",
		Token: []byte(testToken), CertFile: cert_file, KeyFile: key_file})
	assert.ErrorContains(t, err, "TLS key")
	assert.ErrorContains(t, err, "chmod 600")
}

func TestListenNeedsTokenAndBothTLSFiles(t *testing.T) {
	_, _, err := listenHTTP(HTTPOptions{Addr: "127.0.0.1:0"})
	assert.ErrorContains(t, err, "bearer token")

	_, _, err = listenHTTP(HTTPOptions{Addr: "127.0.0.1:0",
		Token: []byte(testToken), CertFile: "cert.pem"})
	assert.ErrorContains(t, err, "go together")
}

// With a certificate it serves HTTPS, on any address.
func TestServeHTTPS(t *testing.T) {
	cert_file, key_file := writeTestCert(t)
	listener, url, err := listenHTTP(HTTPOptions{Addr: "0.0.0.0:0",
		Token: []byte(testToken), CertFile: cert_file, KeyFile: key_file})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(url, "https://"), url)
	port := listener.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	server := newServer(func() api_proto.APIClient { return newFake() }, Options{})
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, listener, newHTTPHandler(server, []byte(testToken),
			time.Minute, nil, slog.New(slog.DiscardHandler)))
	}()

	pem_data, err := os.ReadFile(cert_file)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(pem_data))
	transport := &sdk.StreamableClientTransport{
		Endpoint: "https://localhost:" + strconv.Itoa(port) + HTTPPath,
		HTTPClient: &http.Client{Transport: &bearer{token: testToken,
			base: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}},
		MaxRetries: -1,
	}
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).
		Connect(context.Background(), transport, nil)
	require.NoError(t, err)
	// Only the HTTP transport has session IDs; stdio has none.
	assert.NotEmpty(t, session.ID())
	_, err = session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	_ = session.Close()

	// The port speaks only TLS: plain HTTP gets nothing through.
	res, err := http.Post("http://localhost:"+strconv.Itoa(port)+HTTPPath,
		"application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	_ = res.Body.Close()
	assert.Equal(t, http.StatusBadRequest, res.StatusCode)

	// Nor does a client that doesn't trust the certificate.
	_, err = http.Post("https://localhost:"+strconv.Itoa(port)+HTTPPath,
		"application/json", strings.NewReader("{}"))
	assert.ErrorContains(t, err, "certificate")

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestReadTokenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")

	require.NoError(t, os.WriteFile(path, []byte(testToken+"\n"), 0600))
	token, err := ReadTokenFile(path)
	require.NoError(t, err)
	assert.Equal(t, testToken, string(token))

	require.NoError(t, os.WriteFile(path, []byte("short\n"), 0600))
	_, err = ReadTokenFile(path)
	assert.ErrorContains(t, err, "shorter than")

	if runtime.GOOS != "windows" {
		require.NoError(t, os.WriteFile(path, []byte(testToken), 0600))
		require.NoError(t, os.Chmod(path, 0644))
		_, err = ReadTokenFile(path)
		assert.ErrorContains(t, err, "chmod 600")
	}

	// A UTF-8 byte order mark, as Notepad writes, is dropped.
	require.NoError(t, os.Chmod(path, 0600))
	require.NoError(t, os.WriteFile(path,
		append([]byte{0xef, 0xbb, 0xbf}, []byte(testToken+"\r\n")...), 0600))
	token, err = ReadTokenFile(path)
	require.NoError(t, err)
	assert.Equal(t, testToken, string(token))

	// UTF-16, as PowerShell 5.1's > writes, and characters a client
	// can't send in the header are refused, not accepted and then
	// matched by nothing.
	utf16 := []byte{0xff, 0xfe}
	for _, c := range testToken {
		utf16 = append(utf16, byte(c), 0)
	}
	for name, content := range map[string][]byte{
		"UTF-16":     utf16,
		"space":      []byte(testToken[:20] + " " + testToken[20:]),
		"NUL":        []byte(testToken + "\x00"),
		"non-ASCII":  []byte(testToken + "é"),
		"inner tab":  []byte(testToken[:20] + "\t" + testToken[20:]),
		"inner line": []byte(testToken[:20] + "\n" + testToken[20:]),
	} {
		require.NoError(t, os.WriteFile(path, content, 0600))
		_, err = ReadTokenFile(path)
		assert.Error(t, err, name)
	}
	_ = os.WriteFile(path, utf16, 0600)
	_, err = ReadTokenFile(path)
	assert.ErrorContains(t, err, "UTF-16")

	// WriteFile keeps an existing file's mode: make it private again.
	require.NoError(t, os.Chmod(path, 0600))
	require.NoError(t, os.WriteFile(path,
		[]byte(strings.Repeat("a", maxTokenFileBytes+1)), 0600))
	_, err = ReadTokenFile(path)
	assert.ErrorContains(t, err, "larger than")

	// Long enough but easy to guess.
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("ab", 20)), 0600))
	_, err = ReadTokenFile(path)
	assert.ErrorContains(t, err, "too easy to guess")

	_, err = ReadTokenFile(filepath.Join(dir, "missing"))
	assert.Error(t, err)
}

// writeTestCert writes a self-signed certificate for localhost.
func writeTestCert(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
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
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	key_der, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	dir := t.TempDir()
	cert_file := filepath.Join(dir, "cert.pem")
	key_file := filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(cert_file,
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	require.NoError(t, os.WriteFile(key_file,
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: key_der}), 0600))
	return cert_file, key_file
}
