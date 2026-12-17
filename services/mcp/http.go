/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPPath is where the MCP endpoint is served.
const HTTPPath = "/mcp"

// minTokenLength keeps guessable tokens out: `openssl rand -hex 32`
// gives 64 characters.
const minTokenLength = 32

// maxTokenFileBytes bounds what is read from --token_file.
const maxTokenFileBytes = 4096

// minTokenDistinct is the fewest different characters a token may
// use.
const minTokenDistinct = 8

// maxKeyFileBytes bounds what is read from --tls_key.
const maxKeyFileBytes = 1 << 20

// remoteAddrHeader carries the caller's address from the HTTP layer
// to the tool calls' log line. It is always overwritten with the
// connection's address, so a client cannot set it.
const remoteAddrHeader = "X-Velociraptor-Mcp-Remote-Addr"

// HTTPOptions configures serving MCP over streamable HTTP.
type HTTPOptions struct {
	// Address to listen on, host:port.
	Addr string

	// TLS certificate and key files. Both or neither. Without them
	// the address must be a loopback address.
	CertFile, KeyFile string

	// The bearer token every request must carry.
	Token []byte

	// Idle sessions are closed after this long.
	SessionTimeout time.Duration

	// Rejected requests are logged here.
	Logger *slog.Logger
}

// ReadTokenFile reads the bearer token from path. The token is the
// file's content without surrounding white space. The file must not
// be readable by other users, since anyone with the token can use
// the MCP as its API user.
func ReadTokenFile(path string) ([]byte, error) {
	data, err := readPrivateFile("token file", path, maxTokenFileBytes)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) ||
		bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return nil, fmt.Errorf("token file %s is saved as UTF-16; save it as "+
			"plain text, for example in PowerShell: openssl rand -hex 32 | "+
			"Set-Content -Encoding ascii %s", path, path)
	}
	// Notepad may start a file with a UTF-8 byte order mark.
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	token := strings.TrimSpace(string(data))
	// A client sends the token in an Authorization header, split on
	// white space: anything but printable ASCII without spaces could
	// never match, and every request would get 401.
	for _, c := range []byte(token) {
		if c < 0x21 || c > 0x7e {
			return nil, fmt.Errorf("token file %s holds a character a client "+
				"can't send (byte 0x%02x); the token must be printable ASCII "+
				"with no spaces, for example from: openssl rand -hex 32",
				path, c)
		}
	}
	if len(token) < minTokenLength {
		return nil, fmt.Errorf("the token in %s is shorter than %d characters; "+
			"make one with: (umask 077; openssl rand -hex 32 > %s)", path,
			minTokenLength, path)
	}
	// Length alone lets through tokens such as 32 copies of one
	// letter. A random token has many more distinct characters: hex
	// has 16 to choose from.
	distinct := map[byte]bool{}
	for _, c := range []byte(token) {
		distinct[c] = true
	}
	if len(distinct) < minTokenDistinct {
		return nil, fmt.Errorf("the token in %s is too easy to guess: it uses "+
			"fewer than %d different characters; make a random one with: "+
			"(umask 077; openssl rand -hex 32 > %s)", path, minTokenDistinct, path)
	}
	return []byte(token), nil
}

// readPrivateFile reads a file that must not be readable by other
// users, such as the token or the TLS key. It checks and reads the
// same open file, so the file can't be swapped between the two, and
// reads at most limit bytes.
func readPrivateFile(what, path string, limit int) ([]byte, error) {
	fd, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil {
		return nil, err
	}
	// Windows has ACLs, not mode bits: there the file's permissions
	// are the operator's to check.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s %s can be read by other users "+
			"(mode %v); run chmod 600 %s", what, path, info.Mode().Perm(), path)
	}
	data, err := io.ReadAll(io.LimitReader(fd, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s %s is larger than %d bytes", what, path, limit)
	}
	return data, nil
}

// ServeHTTP serves the MCP server over streamable HTTP until ctx is
// done. It refuses plain HTTP on anything but a loopback address:
// every request carries the bearer token, which must not cross a
// network unencrypted.
func ServeHTTP(ctx context.Context, server *sdk.Server, opts HTTPOptions) error {
	listener, url, err := listenHTTP(opts)
	if err != nil {
		return err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	logger.Info("mcp listening", "url", url)
	fmt.Fprintf(os.Stderr, "MCP listening on %s\n", url)
	return serveHTTP(ctx, listener,
		newHTTPHandler(server, opts.Token, opts.SessionTimeout, logger))
}

// listenHTTP opens the listener, with TLS when there is a
// certificate, and returns the endpoint's URL.
func listenHTTP(opts HTTPOptions) (net.Listener, string, error) {
	use_tls := opts.CertFile != "" || opts.KeyFile != ""
	if use_tls && (opts.CertFile == "" || opts.KeyFile == "") {
		return nil, "", errors.New("--tls_cert and --tls_key go together")
	}
	if len(opts.Token) < minTokenLength {
		return nil, "", errors.New(
			"serving MCP over HTTP needs a bearer token (--token_file)")
	}

	var tls_config *tls.Config
	if use_tls {
		// Whoever can read the key can pose as this endpoint and
		// collect the tokens clients send, so it gets the token
		// file's check.
		key, err := readPrivateFile("TLS key", opts.KeyFile, maxKeyFileBytes)
		if err != nil {
			return nil, "", err
		}
		cert_pem, err := os.ReadFile(opts.CertFile)
		if err != nil {
			return nil, "", err
		}
		cert, err := tls.X509KeyPair(cert_pem, key)
		if err != nil {
			return nil, "", err
		}
		tls_config = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
	}

	listener, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return nil, "", err
	}
	if !use_tls && !isLoopback(listener.Addr()) {
		_ = listener.Close()
		return nil, "", fmt.Errorf("refusing plain HTTP on %s: it is reachable "+
			"from other machines and every request carries the bearer token. "+
			"Give --tls_cert and --tls_key, or listen on 127.0.0.1 behind a "+
			"TLS proxy or SSH tunnel", listener.Addr())
	}

	scheme := "http"
	if tls_config != nil {
		listener = tls.NewListener(listener, tls_config)
		scheme = "https"
	}
	return listener, fmt.Sprintf("%s://%s%s", scheme, listener.Addr(), HTTPPath), nil
}

// serveHTTP serves handler on listener until ctx is done.
func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler) error {
	http_server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: replies may stream for as long as a tool
		// call runs.
	}

	done := make(chan error, 1)
	go func() { done <- http_server.Serve(listener) }()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}

	shutdown_ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := http_server.Shutdown(shutdown_ctx); err != nil {
		// Open event streams do not end by themselves.
		_ = http_server.Close()
	}
	return nil
}

// newHTTPHandler serves server at HTTPPath to callers that present
// token. Every session gets the same MCP server: one process serves
// one API user and one set of tiers, whoever connects.
func newHTTPHandler(server *sdk.Server, token []byte,
	session_timeout time.Duration, logger *slog.Logger) http.Handler {
	want := sha256.Sum256(token)
	verifier := func(ctx context.Context, presented string,
		req *http.Request) (*auth.TokenInfo, error) {
		got := sha256.Sum256([]byte(presented))
		if subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
			return nil, auth.ErrInvalidToken
		}
		// One token per process, so every caller is the same user.
		return &auth.TokenInfo{UserID: "token"}, nil
	}

	mcp_handler := sdk.NewStreamableHTTPHandler(
		func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{
			SessionTimeout: session_timeout,
			Logger:         logger,
			// The SDK refuses requests that reach a loopback address
			// with another Host header, against DNS rebinding: a web
			// page making a browser call an unauthenticated local
			// server. Every request here needs the bearer token,
			// which such a page does not have, and fromBrowser
			// refuses browser requests; a reverse proxy in front of
			// 127.0.0.1 sends its public Host header.
			DisableLocalhostProtection: true,
		})

	protected := auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
		// Our tokens do not expire; they last as long as the file.
		AllowMissingExpiration: true,
	})(mcp_handler)

	mux := http.NewServeMux()
	mux.Handle(HTTPPath, protected)
	rejected := &rejectLog{logger: logger}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(remoteAddrHeader, r.RemoteAddr)
		rec := &statusRecorder{ResponseWriter: w}
		if fromBrowser(r) {
			http.Error(rec, "Forbidden: requests from web pages are not accepted",
				http.StatusForbidden)
		} else {
			mux.ServeHTTP(rec, r)
		}
		if rec.status == http.StatusUnauthorized || rec.status == http.StatusForbidden {
			rejected.log(r, rec.status)
		}
	})
}

// rejectLog logs refused requests, but at most rejectLogMax a
// minute, so that a flood of them can't fill the --log file's disk.
// The ones it leaves out are counted in a line with the next one it
// logs.
type rejectLog struct {
	mu      sync.Mutex
	logger  *slog.Logger
	window  time.Time
	logged  int
	skipped int
}

const rejectLogMax = 10

func (self *rejectLog) log(r *http.Request, status int) {
	self.mu.Lock()
	defer self.mu.Unlock()
	now := time.Now()
	if now.Sub(self.window) >= time.Minute {
		if self.skipped > 0 {
			self.logger.Warn("rejected requests not logged",
				"count", self.skipped, "since", self.window)
		}
		self.window, self.logged, self.skipped = now, 0, 0
	}
	if self.logged >= rejectLogMax {
		self.skipped++
		return
	}
	self.logged++
	self.logger.Warn("rejected request", "remote", r.RemoteAddr,
		"method", r.Method, "path", r.URL.Path, "status", status)
}

// fromBrowser is true for requests a web page made. Browsers add
// Origin to the POST requests pages send, and Sec-Fetch-Site to every
// request in current browsers; MCP clients such as Claude Code send
// neither. Refusing them stops a page from reaching the MCP through
// the browser, by DNS rebinding or otherwise, whatever its Host
// header says: a second guard besides the token.
//
// Sec-Fetch-Site "none" means the user, not a page, started the
// request, and Chromium's own network stack (which Electron apps can
// use) may send it, so it doesn't count; net/http's
// CrossOriginProtection treats it the same way.
func fromBrowser(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return r.Header.Get("Origin") != "" || (site != "" && site != "none")
}

func isLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}

// statusRecorder remembers the status code so rejected requests can
// be logged. It passes Flush through: event streams need it.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (self *statusRecorder) WriteHeader(code int) {
	if self.status == 0 {
		self.status = code
	}
	self.ResponseWriter.WriteHeader(code)
}

func (self *statusRecorder) Flush() {
	if f, ok := self.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (self *statusRecorder) Unwrap() http.ResponseWriter {
	return self.ResponseWriter
}

// callerAttrs names the session and, over HTTP, the caller's
// address, for the tool call's log line. Over stdio there is neither.
func callerAttrs(req *sdk.CallToolRequest) []any {
	if req == nil {
		return nil
	}
	var attrs []any
	if req.Session != nil && req.Session.ID() != "" {
		attrs = append(attrs, "session", req.Session.ID())
	}
	if req.Extra != nil && req.Extra.Header != nil {
		if remote := req.Extra.Header.Get(remoteAddrHeader); remote != "" {
			attrs = append(attrs, "remote", remote)
		}
	}
	return attrs
}
