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
	"log/slog"
	"net/http"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPPath is where the MCP endpoint is served.
const HTTPPath = "/mcp"

// remoteAddrHeader carries the caller's address from the HTTP layer
// to the tool calls' log line. It is always overwritten with the
// connection's address, so a client cannot set it.
const remoteAddrHeader = "X-Velociraptor-Mcp-Remote-Addr"

// rejectLog logs refused requests, but at most rejectLogMax a
// minute, so that a flood of them can't fill the disk. The ones it
// leaves out are counted in a line with the next one it logs.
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
// header says: a second guard besides the client certificate.
//
// Sec-Fetch-Site "none" means the user, not a page, started the
// request, and Chromium's own network stack (which Electron apps can
// use) may send it, so it doesn't count; net/http's
// CrossOriginProtection treats it the same way.
func fromBrowser(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return r.Header.Get("Origin") != "" || (site != "" && site != "none")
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
