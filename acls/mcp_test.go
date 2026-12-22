package acls

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
)

// MCP round-trips through every name conversion, like the other
// permissions.
func TestMCPPermissionNames(t *testing.T) {
	assert.Equal(t, "MCP", MCP.String())
	assert.Equal(t, MCP, GetPermission("MCP"))
	assert.Equal(t, MCP, GetPermission("mcp"))

	// Not a common permission: the GUI shows it only for users who have it.
	assert.NotContains(t, ALL_PERMISSIONS, "MCP")

	token := &acl_proto.ApiClientACL{}
	require.NoError(t, SetTokenPermission(token, "mcp"))
	assert.True(t, token.Mcp)
	assert.Equal(t, []string{"MCP"}, DescribePermissions(token))
}

// No built-in role grants MCP: an admin gives it to each user meant
// for the MCP service, administrators included.
func TestNoRoleGrantsMCP(t *testing.T) {
	for _, role := range ALL_ROLES {
		token := &acl_proto.ApiClientACL{}
		require.NoError(t, GetRolePermissions(nil, []string{role}, token))
		assert.False(t, token.Mcp, role)
	}
}
