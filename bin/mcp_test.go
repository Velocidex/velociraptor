package main_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	main "www.velocidex.com/golang/velociraptor/bin"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

var mcpTestCases = []struct {
	name string
	req  string
}{
	{"Initialize", `{"jsonrpc": "2.0", "id": 1, "method": "initialize",
      "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                 "clientInfo": {"name": "mcp_test", "version": "1"}}}`},
	{"Initialized", `{"jsonrpc": "2.0", "method": "notifications/initialized"}`},
	{"List tools (read tier)", `{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}`},
	{"Unknown client is a tool error", `{"jsonrpc": "2.0", "id": 3,
      "method": "tools/call", "params": {"name": "get_client",
      "arguments": {"client_id": "C.0000000000000000"}}}`},
	{"Missing artifact is a tool error", `{"jsonrpc": "2.0", "id": 4,
      "method": "tools/call", "params": {"name": "get_artifact",
      "arguments": {"name": "No.Such.Artifact"}}}`},
}

// The server version changes with every release.
var mcpVersionRegex = regexp.MustCompile(`"version": "[^"]+"`)

// End to end test of the mcp server against a real API server.
// NOTE: For this test to work, ensure the frontend is running and
// point VELOCIRAPTOR_API_CONFIG at an API client config with the
// reader role:
// velociraptor config api_client --name mcp-test --role reader api.yaml
func TestMCPServer(t *testing.T) {
	api_config := os.Getenv("VELOCIRAPTOR_API_CONFIG")
	if api_config == "" {
		t.Skip("Test skipped because VELOCIRAPTOR_API_CONFIG is not defined. Set up an API client config and server and try again.")
	}
	binary, _ := SetupTest(t)

	ctx, cancel := main.Install_sig_handler()
	defer cancel()

	ctx, cancel = context.WithTimeout(ctx, time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, binary,
		"--api_config", api_config, "mcp")
	stdin, err := command.StdinPipe()
	require.NoError(t, err)
	stdout, err := command.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, command.Start())
	defer func() {
		_ = stdin.Close()
		_ = command.Wait()
	}()

	// MCP over stdio is one JSON message per line.
	replies := bufio.NewScanner(stdout)
	replies.Buffer(make([]byte, 1024*1024), 1024*1024)

	golden := ""
	for idx, tc := range mcpTestCases {
		var req map[string]any
		require.NoError(t, json.Unmarshal([]byte(tc.req), &req))
		line, _ := json.Marshal(req)
		_, err := stdin.Write(append(line, '\n'))
		require.NoError(t, err)

		golden += fmt.Sprintf("\nTest Case %d %v:\n%s\n\n",
			idx+1, tc.name, line)

		// Notifications have no reply.
		if _, ok := req["id"]; !ok {
			continue
		}
		require.True(t, replies.Scan(), "no reply to %v", tc.name)

		var reply any
		require.NoError(t, json.Unmarshal(replies.Bytes(), &reply))
		pretty, _ := json.MarshalIndent(reply, "", " ")
		golden += mcpVersionRegex.ReplaceAllString(
			string(pretty), `"version": "VERSION"`) + "\n"
	}

	goldie.Assert(t, "TestMCPServer", []byte(golden))
}
