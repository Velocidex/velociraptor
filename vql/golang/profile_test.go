package golang

import (
	"context"
	"sort"
	"testing"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/actions"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

func runProfile(t *testing.T, args *ordereddict.Dict) []*ordereddict.Dict {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scope := vql_subsystem.MakeScope()
	scope.SetContext(vql_subsystem.ACL_MANAGER_VAR, acl_managers.NullACLManager{})
	defer scope.Close()

	var res []*ordereddict.Dict
	for row := range (&ProfilePlugin{}).Call(ctx, scope, args) {
		res = append(res, vfilter.RowToDict(ctx, scope, row))
	}
	return res
}

func profileTypes(rows []*ordereddict.Dict) []string {
	seen := make(map[string]bool)
	for _, row := range rows {
		name, pres := row.GetString("Profile")
		if !pres {
			name, _ = row.GetString("Type")
		}
		seen[name] = true
	}

	res := []string{}
	for k := range seen {
		res = append(res, k)
	}
	sort.Strings(res)
	return res
}

func TestProfileRecentQueries(t *testing.T) {
	query := "SELECT * FROM info() -- TestProfileRecentQueries"
	entry := actions.QueryLog.AddQuery(query)
	defer entry.Close()

	var found *ordereddict.Dict
	for _, row := range runProfile(t, ordereddict.NewDict().
		Set("type", "RecentQueries")) {
		q, _ := row.GetString("Query")
		if q == query {
			found = row
		}
	}

	if found == nil {
		t.Fatalf("profile(type='RecentQueries') did not return the running query")
	}

	status, _ := found.GetString("Status")
	assert.Equal(t, "RUNNING", status)
}

func TestProfileTypeRegex(t *testing.T) {
	// The regex is anchored, case insensitive and may contain
	// alternatives. It selects both Go runtime profiles and profile
	// writers.
	entry := actions.QueryLog.AddQuery("SELECT * FROM info()")
	defer entry.Close()

	rows := runProfile(t, ordereddict.NewDict().
		Set("type", "heap|METRICS|recentqueries"))
	assert.Equal(t, []string{"Metrics", "RecentQueries", "heap"},
		profileTypes(rows))

	// Anchored: "routine" does not match "goroutine".
	rows = runProfile(t, ordereddict.NewDict().Set("type", "routine"))
	assert.Equal(t, []string{}, profileTypes(rows))

	// An invalid regex returns nothing.
	rows = runProfile(t, ordereddict.NewDict().Set("type", "("))
	assert.Equal(t, 0, len(rows))
}
