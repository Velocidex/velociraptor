package golang

import (
	"context"
	"testing"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/actions"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func TestProfileQueries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	scope := vql_subsystem.MakeScope()
	scope.SetContext(vql_subsystem.ACL_MANAGER_VAR, acl_managers.NullACLManager{})
	defer scope.Close()

	query := "SELECT * FROM info() -- TestProfileQueries"
	entry := actions.QueryLog.AddQuery(query)
	defer entry.Close()

	var found *ordereddict.Dict
	for row := range (&ProfilePlugin{}).Call(ctx, scope,
		ordereddict.NewDict().Set("queries", true)) {
		dict, ok := row.(*ordereddict.Dict)
		if !ok {
			continue
		}
		q, _ := dict.GetString("Query")
		if q == query {
			found = dict
		}
	}

	if found == nil {
		t.Fatalf("profile(queries=TRUE) did not return the running query")
	}

	profile, _ := found.GetString("Profile")
	assert.Equal(t, "RecentQueries", profile)

	status, _ := found.GetString("Status")
	assert.Equal(t, "RUNNING", status)

	_, pres := found.Get("Started")
	assert.True(t, pres)
}
