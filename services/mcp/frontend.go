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

// The MCP service in the frontend. Unlike velociraptor mcp, which
// runs as one API user for whoever holds its token, it serves many
// users at once: each caller is the Velociraptor user its client
// certificate is pinned to (the api package works that out), and
// every API call runs as that user through the gateway connection.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/utils"
)

// ParseTiers reads the tiers to enable beyond read, as --enable or
// the MCP config's enable list gives them.
func ParseTiers(list []string) (map[string]bool, error) {
	tiers := map[string]bool{TierRead: true}
	for _, item := range list {
		for _, t := range strings.Split(item, ",") {
			t = strings.TrimSpace(strings.ToLower(t))
			switch t {
			case "":
			case TierCollect, TierHunt, TierQuery, TierServer:
				tiers[t] = true
			default:
				return nil, fmt.Errorf("unknown tier %q (known: %s, %s, %s, %s)", t,
					TierCollect, TierHunt, TierQuery, TierServer)
			}
		}
	}
	return tiers, nil
}

// OptionsFromConfig makes the MCP service's options from the server
// config's MCP section. The warning is CheckTiers's, for the log.
func OptionsFromConfig(cfg *config_proto.MCPConfig, version string) (
	opts Options, warning string, err error) {
	tiers, err := ParseTiers(cfg.Enable)
	if err != nil {
		return opts, "", fmt.Errorf("MCP.enable: %w", err)
	}
	warning, err = CheckTiersFor(ConfigSettings, tiers, cfg.AllowQueryWithCollect)
	if err != nil {
		return opts, "", err
	}
	opts = Options{
		Tiers:                        tiers,
		Version:                      version,
		CollectMaxRows:               cfg.CollectMaxRows,
		CollectMaxUploadBytes:        cfg.CollectMaxUploadBytes,
		CollectTimeout:               cfg.CollectTimeout,
		CollectCPULimit:              cfg.CollectCpuLimit,
		CallTimeout:                  time.Duration(cfg.CallTimeout) * time.Second,
		ForceWithoutConfirmation:     cfg.ForceWithoutConfirmation,
		StartHuntWithoutConfirmation: cfg.StartHuntWithoutConfirmation,
		AllowQueryWithCollect:        cfg.AllowQueryWithCollect,
		Settings:                     ConfigSettings,
	}
	return opts.withDefaults(), warning, nil
}

// userConn stamps one user and org on every call made through the
// gateway connection, as the GUI's gateway does for the signed-in user.
// It works below the API client, so no call can leave it out: one that
// did would run as the gateway itself.
type userConn struct {
	conn grpc.ClientConnInterface
	user string
	org  string
}

func (self userConn) withUser(ctx context.Context) context.Context {
	// Replace, never add to, whatever the context already carries:
	// the server takes the first value.
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(constants.GRPC_MD_USER, utils.Quote(self.user))
	md.Set(constants.GRPC_MD_ORG_ID, utils.NormalizedOrgId(self.org))
	return metadata.NewOutgoingContext(ctx, md)
}

func (self userConn) Invoke(ctx context.Context, method string,
	args, reply any, opts ...grpc.CallOption) error {
	return self.conn.Invoke(self.withUser(ctx), method, args, reply, opts...)
}

func (self userConn) NewStream(ctx context.Context, desc *grpc.StreamDesc,
	method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	return self.conn.NewStream(self.withUser(ctx), desc, method, opts...)
}

// AsUser is an API client whose every call runs as user, in org ("" or
// "root" for the root org). gateway must be a connection made with the
// gateway's identity (GRPC_GW): the API server takes the user and org
// from the call only from the gateway.
func AsUser(gateway grpc.ClientConnInterface, user, org string) api_proto.APIClient {
	return api_proto.NewAPIClient(userConn{conn: gateway, user: user, org: org})
}

// Identify says which Velociraptor user made a request, and whether
// that user may use the MCP service in org. A refusal comes with the
// HTTP status to send and a reason the caller may see.
type Identify func(r *http.Request, org string) (user string, status int, err error)

// orgFromPath gives the org the path of a request names: HTTPPath is the
// root org, HTTPPath/<org id> another one.
func orgFromPath(path string) (org string, ok bool) {
	if path == HTTPPath {
		return "root", true
	}
	org, found := strings.CutPrefix(path, HTTPPath+"/")
	if !found || !validOrgID(org) {
		return "", false
	}
	return utils.NormalizedOrgId(org), true
}

// validOrgID keeps a path's org ID to what org IDs are made of.
func validOrgID(org string) bool {
	if org == "" || len(org) > 64 {
		return false
	}
	for _, c := range org {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// FrontendOptions configures NewFrontendHandler.
type FrontendOptions struct {
	// Tiers, limits and confirmations: the same for every user.
	Server Options

	// Works out the user of each request.
	Identify Identify

	// The gateway connection that calls run through.
	Gateway grpc.ClientConnInterface

	// Idle sessions are closed after this long.
	SessionTimeout time.Duration

	// Tool calls and refusals are logged here.
	Logger *slog.Logger
}

// NewFrontendHandler serves MCP at HTTPPath for the root org and at
// HTTPPath/<org id> for others, each request as the user Identify
// finds. Every request is identified again, so taking away a user's
// MCP permission takes effect at once. Each user has sessions of their
// own in each org: a session ID works only for the user that opened
// it, in the org it was opened in.
func NewFrontendHandler(opts FrontendOptions) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	opts.Server.Logger = logger
	rejected := &rejectLog{logger: logger}

	type userOrg struct{ user, org string }
	var mu sync.Mutex
	per_user := map[userOrg]http.Handler{}
	userHandler := func(user, org string) http.Handler {
		mu.Lock()
		defer mu.Unlock()
		key := userOrg{user: user, org: org}
		h, ok := per_user[key]
		if !ok {
			server_opts := opts.Server
			server_opts.Logger = logger.With("api_user", user, "org", org)
			api := AsUser(opts.Gateway, user, org)
			h = sdk.NewStreamableHTTPHandler(
				// Called for each new session: a fresh server, so
				// the query tier's check of the user starts over.
				func(*http.Request) *sdk.Server {
					return newServer(func() api_proto.APIClient { return api },
						server_opts)
				},
				&sdk.StreamableHTTPOptions{
					SessionTimeout: opts.SessionTimeout,
					Logger:         logger,
					// Every request presents a client certificate,
					// which a web page making a browser call a local
					// server does not have.
					DisableLocalhostProtection: true,
				})
			per_user[key] = h
		}
		return h
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(remoteAddrHeader, r.RemoteAddr)
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			if rec.status == http.StatusUnauthorized || rec.status == http.StatusForbidden {
				rejected.log(r, rec.status)
			}
		}()

		org, ok := orgFromPath(r.URL.Path)
		if !ok {
			http.NotFound(rec, r)
			return
		}
		if fromBrowser(r) {
			http.Error(rec, "Forbidden: requests from web pages are not accepted",
				http.StatusForbidden)
			return
		}

		user, status, err := opts.Identify(r, org)
		if err != nil {
			refuse(rec, r, status, err.Error(), rejected)
			return
		}

		// A new session: refuse a query tier that would run as a user
		// who can do more than the api role, before the session starts.
		if r.Method == http.MethodPost && r.Header.Get("Mcp-Session-Id") == "" &&
			opts.Server.Tiers[TierQuery] {
			check_ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			_, err := CheckQueryUserFor(check_ctx, AsUser(opts.Gateway, user, org),
				opts.Server.AllowQueryWithCollect, ConfigSettings)
			cancel()
			if err != nil {
				refuse(rec, r, http.StatusForbidden, err.Error(), rejected)
				return
			}
		}

		userHandler(user, org).ServeHTTP(rec, r)
	})
}

// refusalCode is the JSON-RPC error code of a refused request: one of
// those JSON-RPC leaves to servers.
const refusalCode = -32001

// maxRefusedBody bounds how much of a refused request is read to find
// its JSON-RPC id.
const maxRefusedBody = 64 * 1024

// refuse turns a request away. An MCP request
// is answered with a JSON-RPC error that carries the reason: AI
// clients take an HTTP 401 or 403 from an MCP server as a request to
// sign in with OAuth, which this service doesn't offer. Claude Code
// shows a 403 as "Needs authentication" and drops the reason, and
// answers a 401 by trying to register as an OAuth client. Anything
// else gets status itself.
func refuse(w http.ResponseWriter, r *http.Request, status int, reason string,
	rejected *rejectLog) {
	var msg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
	}
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(io.LimitReader(r.Body, maxRefusedBody))
		if json.Unmarshal(body, &msg) == nil && msg.JSONRPC == "2.0" && len(msg.ID) > 0 &&
			string(msg.ID) != "null" {
			reply, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"error":   map[string]any{"code": refusalCode, "message": reason},
			})
			// Sent as 200, so the handler's own log of 401 and 403
			// replies won't see it.
			rejected.log(r, status)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(reply)
			return
		}
	}
	http.Error(w, reason, status)
}
