package hunts

import (
	"time"

	"github.com/Velocidex/ordereddict"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/hunt_dispatcher"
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
	assert.NoError(t, services.SetPolicy(self.ConfigObj, "proposer",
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
