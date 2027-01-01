package hunts

import (
	"strings"
	"time"

	"github.com/Velocidex/ordereddict"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/hunt_dispatcher"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

// hunt_update() starts and stops a hunt and sets its expiry, and an
// expiry it can't use changes nothing.
func (self *TestSuite) TestHuntUpdate() {
	t := self.T()
	self.LoadArtifacts(testArtifacts...)
	scope := self.scopeAs(self.acl_manager)
	defer scope.Close()

	hunt_dispatcher.SetHuntIdForTests("H.1")
	created := (&ScheduleHuntFunction{}).Call(self.Ctx, scope, ordereddict.NewDict().
		Set("artifacts", "Test.Artifact").Set("pause", true))
	assert.NotEqual(t, vfilter.Null{}, created)

	dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)
	state := func() api_proto.Hunt_State {
		h, pres := dispatcher.GetHunt(self.Ctx, services.GetHuntOptions{}, "H.1")
		assert.True(t, pres)
		return h.State
	}
	expires := func() uint64 {
		h, _ := dispatcher.GetHunt(self.Ctx, services.GetHuntOptions{}, "H.1")
		return h.Expires
	}
	update := &UpdateHuntFunction{}

	assert.Equal(t, "H.1", update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.1").Set("start", true)))
	vtesting.WaitUntil(5*time.Second, t, func() bool {
		return state() == api_proto.Hunt_RUNNING
	})

	later := time.Now().Add(48 * time.Hour)
	assert.Equal(t, "H.1", update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.1").Set("expires", later.Unix())))
	vtesting.WaitUntil(5*time.Second, t, func() bool {
		return expires() == uint64(later.Unix())*1000000
	})

	// An expiry in the past fails before the stop is applied.
	assert.Equal(t, vfilter.Null{}, update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.1").Set("stop", true).
			Set("expires", time.Now().Add(-time.Hour).Unix())))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, api_proto.Hunt_RUNNING, state())

	assert.Equal(t, "H.1", update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.1").Set("stop", true)))
	vtesting.WaitUntil(5*time.Second, t, func() bool {
		return state() == api_proto.Hunt_STOPPED
	})
}

// hunt_update() writes its audit record before it changes anything,
// so a call that fails part way still leaves one, as ModifyHunt does.
func (self *TestSuite) TestHuntUpdateAuditsBeforeChanging() {
	t := self.T()
	self.LoadArtifacts(testArtifacts...)
	scope := self.scopeAs(self.acl_manager)
	defer scope.Close()

	// No such hunt: the labels step fails.
	assert.Equal(t, &vfilter.Null{}, (&UpdateHuntFunction{}).Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.missing").
			Set("add_labels", []string{"x"})))

	file_store := test_utils.GetMemoryFileStore(t, self.ConfigObj)
	vtesting.WaitUntil(2*time.Second, t, func() bool {
		data := file_store.DebugString()
		return strings.Contains(data, `"operation":"ModifyHunt"`) &&
			strings.Contains(data, `"hunt_id":"H.missing"`)
	})
}

// hunt() sets the hunt's client limit.
func (self *TestSuite) TestHuntClientLimit() {
	t := self.T()
	self.LoadArtifacts(testArtifacts...)
	scope := self.scopeAs(self.acl_manager)

	defer scope.Close()

	hunt_dispatcher.SetHuntIdForTests("H.2")
	created := (&ScheduleHuntFunction{}).Call(self.Ctx, scope, ordereddict.NewDict().
		Set("artifacts", "Test.Artifact").Set("pause", true).Set("client_limit", 5))
	assert.NotEqual(t, vfilter.Null{}, created)

	dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(t, err)
	h, pres := dispatcher.GetHunt(self.Ctx, services.GetHuntOptions{}, "H.2")
	assert.True(t, pres)
	assert.Equal(t, uint64(5), h.ClientLimit)
}

// As in the API, COLLECT_CLIENT is enough to propose a hunt (create it
// paused) and to stop one; starting one needs START_HUNT.
func (self *TestSuite) TestHuntProposerPermissions() {
	t := self.T()
	self.LoadArtifacts(testArtifacts...)
	principal := utils.GetSuperuserName(self.ConfigObj)
	assert.NoError(t, services.SetPolicy(self.ConfigObj, principal, "proposer",
		&acl_proto.ApiClientACL{CollectClient: true}))
	scope := self.scopeAs(acl_managers.NewServerACLManager(self.ConfigObj, "proposer"))
	defer scope.Close()

	create := &ScheduleHuntFunction{}
	assert.Equal(t, vfilter.Null{}, create.Call(self.Ctx, scope, ordereddict.NewDict().
		Set("artifacts", "Test.Artifact")))

	hunt_dispatcher.SetHuntIdForTests("H.P")
	assert.NotEqual(t, vfilter.Null{}, create.Call(self.Ctx, scope, ordereddict.NewDict().
		Set("artifacts", "Test.Artifact").Set("pause", true)))

	update := &UpdateHuntFunction{}
	assert.Equal(t, vfilter.Null{}, update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.P").Set("start", true)))
	assert.Equal(t, "H.P", update.Call(self.Ctx, scope,
		ordereddict.NewDict().Set("hunt_id", "H.P").Set("stop", true)))
}

// COLLECT_CLIENT is enough for a paused hunt only in the caller's own
// org: in another org named in org_id the caller needs START_HUNT
// there.
func (self *TestSuite) TestHuntProposerInOtherOrgs() {
	t := self.T()
	self.LoadArtifacts(testArtifacts...)
	org_manager, err := services.GetOrgManager()
	assert.NoError(t, err)
	_, err = org_manager.CreateNewOrg("SideOrg", "OSIDE", services.RandomNonce)
	assert.NoError(t, err)
	side_config, err := org_manager.GetOrgConfig("OSIDE")
	assert.NoError(t, err)
	side_manager, err := services.GetRepositoryManager(side_config)
	assert.NoError(t, err)
	side_repository, err := side_manager.GetGlobalRepository(side_config)
	assert.NoError(t, err)
	_, err = side_repository.LoadYaml(testArtifacts[0], services.ArtifactOptions{})
	assert.NoError(t, err)

	principal := utils.GetSuperuserName(self.ConfigObj)
	proposer := &acl_proto.ApiClientACL{CollectClient: true}
	assert.NoError(t, services.SetPolicy(self.ConfigObj, principal, "proposer", proposer))
	assert.NoError(t, services.SetPolicy(side_config, principal, "proposer", proposer))

	in_side := func(hunt_id string) bool {
		dispatcher, err := services.GetHuntDispatcher(side_config)
		assert.NoError(t, err)
		_, pres := dispatcher.GetHunt(self.Ctx, services.GetHuntOptions{}, hunt_id)
		return pres
	}
	create := func(hunt_id string) {
		// A new ACL manager each time: one caches each org's policy.
		scope := self.scopeAs(acl_managers.NewServerACLManager(self.ConfigObj, "proposer"))
		defer scope.Close()
		hunt_dispatcher.SetHuntIdForTests(hunt_id)
		(&ScheduleHuntFunction{}).Call(self.Ctx, scope, ordereddict.NewDict().
			Set("artifacts", "Test.Artifact").Set("pause", true).
			Set("org_id", []string{"OSIDE"}))
	}

	create("H.O1")
	time.Sleep(200 * time.Millisecond)
	assert.False(t, in_side("H.O1"))

	assert.NoError(t, services.SetPolicy(side_config, principal, "proposer",
		&acl_proto.ApiClientACL{CollectClient: true, StartHunt: true}))
	create("H.O2")
	vtesting.WaitUntil(5*time.Second, t, func() bool { return in_side("H.O2") })
}
