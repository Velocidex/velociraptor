package mcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
)

func getPolicy(t *testing.T, api *fakeAPI, opts Options) PolicyOut {
	t.Helper()
	res, err := connect(t, api, opts).CallTool(context.Background(),
		&sdk.CallToolParams{Name: "get_policy"})
	require.NoError(t, err)
	require.False(t, res.IsError, toolText(t, res))
	data, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	var out PolicyOut
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

func enabledTiers(p PolicyOut) []string {
	on := []string{}
	for _, tier := range p.Tiers {
		if tier.Enabled {
			on = append(on, tier.Name)
		}
	}
	return on
}

// With no flags, only the read tier is on, force and start_hunt ask
// the user, the query tier may not collect, and the limits are the
// defaults.
func TestPolicyDefaults(t *testing.T) {
	p := getPolicy(t, newFake(), Options{})

	assert.Equal(t, []string{TierRead}, enabledTiers(p))
	assert.Len(t, p.Tiers, 5)
	assert.True(t, p.Confirmations.Force)
	assert.True(t, p.Confirmations.StartHunt)
	assert.False(t, p.QueryUserMayCollect)

	assert.Equal(t, Limits{
		MaxPageRows:           200,
		MaxReplyBytes:         24 * 1024,
		CollectMaxRows:        10000,
		CollectMaxUploadBytes: 100 * 1024 * 1024,
		CollectTimeoutSeconds: 600,
		CollectCPULimit:       50,
		CallTimeoutSeconds:    60,
	}, p.Limits)

	assert.Equal(t, "mcp-test", p.User)
	assert.Equal(t, []string{"ANY_QUERY", "READ_RESULTS"}, p.Permissions)
	assert.Contains(t, p.Note, "both this MCP server's settings and the user's permissions")
}

// Every flag the operator sets shows up.
func TestPolicyFollowsOptions(t *testing.T) {
	api := newFake()
	api.permissions = &acl_proto.ApiClientACL{
		Roles: []string{"investigator"}, ReadResults: true,
		CollectClient: true, LabelClients: true, StartHunt: true}
	p := getPolicy(t, api, Options{
		Tiers: map[string]bool{TierCollect: true, TierHunt: true,
			TierQuery: true, TierServer: true},
		ForceWithoutConfirmation:     true,
		StartHuntWithoutConfirmation: true,
		AllowQueryWithCollect:        true,
		MaxPageRows:                  7,
		CallTimeout:                  90 * time.Second,
	})

	assert.Equal(t, []string{TierRead, TierCollect, TierHunt, TierQuery, TierServer},
		enabledTiers(p))
	assert.False(t, p.Confirmations.Force)
	assert.False(t, p.Confirmations.StartHunt)
	assert.True(t, p.QueryUserMayCollect)
	assert.Equal(t, uint64(7), p.Limits.MaxPageRows)
	assert.Equal(t, 90.0, p.Limits.CallTimeoutSeconds)

	assert.Equal(t, []string{"investigator"}, p.Roles)
	// Named as artifacts' required_permissions name them: the field is
	// label_clients, the permission LABEL_CLIENT.
	assert.Equal(t, []string{"READ_RESULTS", "LABEL_CLIENT", "COLLECT_CLIENT", "START_HUNT"},
		p.Permissions)
}

// A server that is down still leaves this MCP server's own settings
// worth reading: the call works and the note says what is missing.
func TestPolicyServerDown(t *testing.T) {
	api := newFake()
	api.down = true
	p := getPolicy(t, api, Options{})

	assert.Equal(t, []string{TierRead}, enabledTiers(p))
	assert.Empty(t, p.User)
	assert.Empty(t, p.Permissions)
	assert.Contains(t, p.Note, "Could not ask the Velociraptor server")
	assert.Contains(t, p.Note, "connection refused")
}

// The server's own identity gets a policy of super_user alone, as
// GetEffectivePolicy gives it: that is every permission, not none.
func TestPolicySuperuser(t *testing.T) {
	api := newFake()
	api.permissions = &acl_proto.ApiClientACL{SuperUser: true}
	p := getPolicy(t, api, Options{})

	assert.Equal(t, []string{"SUPER_USER"}, p.Permissions)
	assert.Contains(t, p.Note, "passes every permission check")
}

func TestPolicyNoPermissions(t *testing.T) {
	api := newFake()
	api.noPermissions = true
	p := getPolicy(t, api, Options{})

	assert.Equal(t, "mcp-test", p.User)
	assert.Empty(t, p.Permissions)
	assert.Contains(t, p.Note, "did not say what the user may do")
}
