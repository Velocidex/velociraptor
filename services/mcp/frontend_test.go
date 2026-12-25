package mcp

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

// Every call runs as the connection's user, in its org unless the
// call names another.
func TestLocalBackendKeepsTheUser(t *testing.T) {
	backend := LocalBackend("alice", "O123")
	assert.Equal(t, localVQL{org_id: "O123", principal: "alice"}, backend(""))
	assert.Equal(t, localVQL{org_id: "O456", principal: "alice"}, backend("O456"))
}

func TestOrgFromPath(t *testing.T) {
	for path, want := range map[string]string{
		"/mcp": "root", "/mcp/root": "root", "/mcp/O123": "O123", "/mcp/O_a-1": "O_a-1",
	} {
		org, ok := orgFromPath(path)
		assert.True(t, ok, path)
		assert.Equal(t, want, org, path)
	}
	for _, path := range []string{"/", "/mcpx", "/mcp/", "/mcp/O1/x", "/mcp/..",
		"/mcp/O%2F1", "/mcp/O 1", "/other/O1"} {
		_, ok := orgFromPath(path)
		assert.False(t, ok, path)
	}
}

func TestParseTiersAndOptions(t *testing.T) {
	tiers, err := ParseTiers([]string{"collect, HUNT", "query"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{TierRead: true, TierCollect: true,
		TierHunt: true, TierQuery: true}, tiers)

	_, err = ParseTiers([]string{"collect,admin"})
	assert.ErrorContains(t, err, `unknown tier "admin"`)

	// The query tier with one that collects needs the override, and
	// the refusal names the config's fields, not the flags of
	// velociraptor mcp.
	_, _, err = OptionsFromConfig(&config_proto.MCPConfig{
		Enable: []string{"query", "collect"}}, "test")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MCP.enable query with collect")
	assert.Contains(t, err.Error(), "set MCP.allow_query_with_collect to allow this anyway")
	assert.NotContains(t, err.Error(), "--")

	opts, _, err := OptionsFromConfig(&config_proto.MCPConfig{
		Enable: []string{"collect"}, CollectMaxRows: 5, CallTimeout: 7}, "test")
	require.NoError(t, err)
	assert.True(t, opts.Tiers[TierCollect])
	assert.Equal(t, uint64(5), opts.CollectMaxRows)
	assert.Equal(t, "7s", opts.CallTimeout.String())
	// Unset limits get the defaults.
	assert.Equal(t, uint64(600), opts.CollectTimeout)
}

// noOrgsWithoutMCP is a user with mcp in every org it is in.
func noOrgsWithoutMCP(context.Context) ([]string, error) { return nil, nil }

// A query user with more than the api role is refused in the config's
// terms too.
func TestQueryUserRefusalNamesConfig(t *testing.T) {
	api := newFake()
	api.permissions = &acl_proto.ApiClientACL{AnyQuery: true, CollectClient: true}
	_, err := CheckQueryUserFor(context.Background(), fakeBackendFor(api), false, ConfigSettings, noOrgsWithoutMCP)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MCP.enable query: user mcp-test has more than the api role")
	assert.Contains(t, err.Error(), "Give users of the query tier only the api role")
	assert.Contains(t, err.Error(), "set MCP.allow_query_with_collect")
	assert.NotContains(t, err.Error(), "--allow")
}

// A session whose query user check can't finish still starts, but
// the warning saying why run_vql will refuse goes to the log.
func TestFrontendLogsTheQueryUserWarning(t *testing.T) {
	api := newFake()
	api.noPermissions = true
	var log bytes.Buffer
	handler := NewFrontendHandler(FrontendOptions{
		Server: Options{Tiers: map[string]bool{TierQuery: true}},
		Identify: func(r *http.Request, org string) (string, int, error) {
			return "mcp-test", 0, nil
		},
		Backend: func(user, org string) Backend { return fakeBackendFor(api) },
		Logger:  slog.New(slog.NewTextHandler(&log, nil)),
	})

	req := httptest.NewRequest(http.MethodPost, HTTPPath, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{`+
			`"protocolVersion":"2025-06-18","capabilities":{},`+
			`"clientInfo":{"name":"test","version":"1"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, log.String(), "could not check what the user may do")
	assert.Contains(t, log.String(), "api_user=mcp-test")
}
