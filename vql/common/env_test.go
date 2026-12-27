package common

import (
	"context"
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
)

func TestShadowedEnvBlocksGitHubTokens(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_secret_github_token")
	t.Setenv("GH_TOKEN", "ghp_secret_gh_token")
	t.Setenv("VELOCIRAPTOR_TEST_PUBLIC_VAR", "public_value")

	scope := vql_subsystem.MakeScope()
	defer scope.Close()
	scope.SetContext(vql_subsystem.ACL_MANAGER_VAR, acl_managers.NullACLManager{})
	ctx := context.Background()

	t.Run("environ function denies shadowed tokens case-insensitively", func(t *testing.T) {
		fn := EnvFunction{}
		for _, blocked := range []string{"GITHUB_TOKEN", "GH_TOKEN", "github_token", "gh_token"} {
			res := fn.Call(ctx, scope, ordereddict.NewDict().Set("var", blocked))
			assert.Equal(t, false, res, "expected %s to be shadowed", blocked)
		}

		res := fn.Call(ctx, scope, ordereddict.NewDict().Set("var", "VELOCIRAPTOR_TEST_PUBLIC_VAR"))
		assert.Equal(t, "public_value", res)
	})

	t.Run("environ plugin hides shadowed tokens in full dump and explicit vars", func(t *testing.T) {
		plugin := EnvPlugin{}

		// Unfiltered environ() dump
		var rows []*ordereddict.Dict
		for row := range plugin.Call(ctx, scope, ordereddict.NewDict()) {
			d, ok := row.(*ordereddict.Dict)
			require.True(t, ok)
			rows = append(rows, d)
		}
		require.Len(t, rows, 1)
		_, hasGithub := rows[0].Get("GITHUB_TOKEN")
		_, hasGh := rows[0].Get("GH_TOKEN")
		val, hasPublic := rows[0].Get("VELOCIRAPTOR_TEST_PUBLIC_VAR")
		assert.False(t, hasGithub)
		assert.False(t, hasGh)
		assert.True(t, hasPublic)
		assert.Equal(t, "public_value", val)

		// Explicit vars request
		rows = nil
		args := ordereddict.NewDict().Set("vars", []string{
			"GITHUB_TOKEN",
			"GH_TOKEN",
			"VELOCIRAPTOR_TEST_PUBLIC_VAR",
		})
		for row := range plugin.Call(ctx, scope, args) {
			d, ok := row.(*ordereddict.Dict)
			require.True(t, ok)
			rows = append(rows, d)
		}
		require.Len(t, rows, 1)
		_, hasGithub = rows[0].Get("GITHUB_TOKEN")
		_, hasGh = rows[0].Get("GH_TOKEN")
		val, hasPublic = rows[0].Get("VELOCIRAPTOR_TEST_PUBLIC_VAR")
		assert.False(t, hasGithub)
		assert.False(t, hasGh)
		assert.True(t, hasPublic)
		assert.Equal(t, "public_value", val)
	})
}
