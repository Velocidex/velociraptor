package hunts

import (
	"context"
	"github.com/Velocidex/ordereddict"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

// hunt_estimate() counts what hunt() with the same targeting
// arguments would reach, as the GUI's estimate does.
func (self *TestSuite) TestHuntEstimate() {
	t := self.T()

	client_info_manager, err := services.GetClientInfoManager(self.ConfigObj)
	assert.NoError(t, err)
	labeler := services.GetLabeler(self.ConfigObj)

	for _, client := range []struct {
		client_id, system, hostname string
		labels                      []string
		department                  string
	}{
		{"C.1001", "windows", "dc01", []string{"Servers"}, "Finance"},
		{"C.1002", "windows", "web01", []string{"Servers"}, ""},
		{"C.1003", "linux", "dc02", []string{"Servers", "Quarantine"}, ""},
		{"C.1004", "windows", "dc03", nil, "Sales"},
	} {
		err = client_info_manager.Set(self.Ctx, &services.ClientInfo{
			ClientInfo: &actions_proto.ClientInfo{
				ClientId: client.client_id,
				System:   client.system,
				Hostname: client.hostname,
			}})
		assert.NoError(t, err)
		for _, label := range client.labels {
			err = labeler.SetClientLabel(
				self.Ctx, self.ConfigObj, client.client_id, label)
			assert.NoError(t, err)
		}
		if client.department != "" {
			err = client_info_manager.SetMetadata(self.Ctx, client.client_id,
				ordereddict.NewDict().Set("department", client.department),
				"admin")
			assert.NoError(t, err)
		}
	}

	indexer, err := services.GetIndexer(self.ConfigObj)
	assert.NoError(t, err)
	assert.NoError(t, indexer.RebuildIndex(self.Ctx, self.ConfigObj))

	scope := self.scopeAs(self.acl_manager)
	defer scope.Close()

	function := &HuntEstimateFunction{}
	for _, tc := range []struct {
		name     string
		args     *ordereddict.Dict
		expected uint64
	}{
		{"everything", ordereddict.NewDict(), 4},
		{"windows", ordereddict.NewDict().Set("os", "windows"), 3},
		{"servers", ordereddict.NewDict().Set("include_labels", []string{"Servers"}), 3},
		{"servers, not quarantined", ordereddict.NewDict().
			Set("include_labels", []string{"Servers"}).
			Set("exclude_labels", []string{"Quarantine"}), 2},
		{"windows dc", ordereddict.NewDict().
			Set("os", "windows").Set("hostname_regex", "^dc"), 2},
		{"metadata", ordereddict.NewDict().
			Set("metadata", ordereddict.NewDict().Set("department", "finance|sales")), 2},
	} {
		assert.Equal(t, tc.expected, function.Call(self.Ctx, scope, tc.args), tc.name)
	}

	// A bad condition or a user who can't read results gives nothing.
	for _, args := range []*ordereddict.Dict{
		ordereddict.NewDict().Set("os", "beos"),
		ordereddict.NewDict().Set("hostname_regex", "dc["),
	} {
		assert.Equal(t, vfilter.Null{}, function.Call(self.Ctx, scope, args))
	}

	nobody := self.scopeAs(
		acl_managers.NewServerACLManager(self.ConfigObj, "nobody"))
	defer nobody.Close()
	assert.Equal(t, vfilter.Null{},
		function.Call(self.Ctx, nobody, ordereddict.NewDict()))
}

// Each regex in a list must match, as each condition of a hunt must.
func (self *TestSuite) TestMetadataRegexList() {
	t := self.T()
	metadata := func(value interface{}) []string {
		condition, err := huntCondition(nil, nil, "", "",
			ordereddict.NewDict().Set("site", value))
		assert.NoError(t, err)
		result := []string{}
		for _, m := range condition.Metadata {
			assert.Equal(t, "site", m.Key)
			result = append(result, m.Regex)
		}
		return result
	}
	assert.Equal(t, []string{"^eu", "prod$"}, metadata([]interface{}{"^eu", "prod$"}))
	assert.Equal(t, []string{"^eu"}, metadata("^eu"))
	assert.Equal(t, 1, len(metadata(nil)))

	// No condition is dropped: the hunt would reach more clients.
	assert.Equal(t, []string{"^eu", "5"}, metadata([]interface{}{"^eu", int64(5)}))
	assert.Equal(t, []string{"5", "6"}, metadata([]interface{}{int64(5), int64(6)}))
	for _, value := range []interface{}{
		[]interface{}{},
		[]interface{}{"^eu", nil},
		[]interface{}{"^eu", vfilter.Null{}},
		[]interface{}{"^eu", ordereddict.NewDict()},
	} {
		_, err := huntCondition(nil, nil, "", "",
			ordereddict.NewDict().Set("site", value))
		assert.Error(t, err)
	}
}

// An estimate cut short is no answer, not a count that is too low.
func (self *TestSuite) TestHuntEstimateOutOfTime() {
	scope := self.scopeAs(acl_managers.NullACLManager{})
	defer scope.Close()

	ctx, cancel := context.WithCancel(self.Ctx)
	cancel()
	assert.Equal(self.T(), vfilter.Null{},
		(&HuntEstimateFunction{}).Call(ctx, scope, ordereddict.NewDict()))
}

func (self *TestSuite) scopeAs(acl_manager vql_subsystem.ACLManager) vfilter.Scope {
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)
	return manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_manager,
		Logger: logging.NewPlainLogger(
			self.ConfigObj, &logging.FrontendComponent),
		Env: ordereddict.NewDict(),
	})
}
