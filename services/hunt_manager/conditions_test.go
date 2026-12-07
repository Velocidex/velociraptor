package hunt_manager_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/services/hunt_manager"
)

func TestConditionMatcherEmpty(t *testing.T) {
	for _, condition := range []*api_proto.HuntCondition{
		nil,
		{},
		{Os: &api_proto.HuntOsCondition{}},
	} {
		matcher, err := hunt_manager.NewConditionMatcher(condition)
		assert.NoError(t, err)

		assert.False(t, matcher.NeedsClientInfo())
		assert.True(t, matcher.MatchOS(""))
		assert.True(t, matcher.MatchOS("linux"))
		assert.True(t, matcher.MatchHostname("", ""))
		assert.True(t, matcher.MatchMetadata(nil))
		assert.True(t, matcher.MatchClientInfo(&actions_proto.ClientInfo{}))
	}
}

func TestConditionMatcherOS(t *testing.T) {
	for _, test_case := range []struct {
		os      api_proto.HuntOsCondition_OS
		matches string
	}{
		{api_proto.HuntOsCondition_WINDOWS, "windows"},
		{api_proto.HuntOsCondition_LINUX, "linux"},
		{api_proto.HuntOsCondition_OSX, "darwin"},
	} {
		matcher, err := hunt_manager.NewConditionMatcher(
			&api_proto.HuntCondition{
				Os: &api_proto.HuntOsCondition{Os: test_case.os},
			})
		assert.NoError(t, err)
		assert.True(t, matcher.NeedsClientInfo())

		for _, system := range []string{"windows", "linux", "darwin", ""} {
			assert.Equal(t, system == test_case.matches,
				matcher.MatchOS(system), "%v on %q", test_case.os, system)
		}
	}
}

func TestConditionMatcherHostname(t *testing.T) {
	matcher, err := hunt_manager.NewConditionMatcher(
		&api_proto.HuntCondition{HostnameRegex: `^dc[0-9]+\.example\.com$|^web`})
	assert.NoError(t, err)
	assert.True(t, matcher.NeedsClientInfo())

	for _, test_case := range []struct {
		hostname, fqdn string
		matches        bool
	}{
		// Either name can match, in any case.
		{"WEB01", "", true},
		{"dc01", "DC01.Example.com", true},
		{"", "dc01.example.com", true},

		{"dc01", "dc01.other.com", false},
		{"myweb", "", false},

		// Not interrogated yet.
		{"", "", false},
	} {
		assert.Equal(t, test_case.matches,
			matcher.MatchHostname(test_case.hostname, test_case.fqdn),
			"%q %q", test_case.hostname, test_case.fqdn)
	}

	// A client without a hostname does not match, whatever the
	// expression accepts.
	matcher, err = hunt_manager.NewConditionMatcher(
		&api_proto.HuntCondition{HostnameRegex: ".*"})
	assert.NoError(t, err)
	assert.False(t, matcher.MatchHostname("", ""))
	assert.True(t, matcher.MatchHostname("anything", ""))
}

func TestConditionMatcherMetadata(t *testing.T) {
	matcher, err := hunt_manager.NewConditionMatcher(
		&api_proto.HuntCondition{
			Metadata: []*api_proto.HuntMetadataCondition{
				{Key: "department", Regex: "^finance$"},
				{Key: "site", Regex: "london|paris"},
				{Key: "ticket", Regex: "^$"},
			},
		})
	assert.NoError(t, err)
	assert.True(t, matcher.NeedsClientInfo())

	for _, test_case := range []struct {
		metadata map[string]string
		matches  bool
	}{
		{map[string]string{
			"department": "Finance",
			"site":       "Paris office"}, true},

		// Every condition has to match.
		{map[string]string{
			"department": "Finance",
			"site":       "Berlin"}, false},
		{map[string]string{
			"department": "Finance team",
			"site":       "London"}, false},

		// A missing key is an empty value.
		{map[string]string{
			"department": "Finance"}, false},
		{map[string]string{
			"department": "finance",
			"site":       "london",
			"ticket":     "INC-1"}, false},
		{map[string]string{
			"department": "finance",
			"site":       "london",
			"ticket":     ""}, true},

		{map[string]string{}, false},
		{nil, false},
	} {
		assert.Equal(t, test_case.matches,
			matcher.MatchMetadata(test_case.metadata),
			"%v", test_case.metadata)
	}

	assert.True(t, matcher.MatchClientInfo(&actions_proto.ClientInfo{
		Metadata: map[string]string{
			"department": "finance",
			"site":       "london",
		},
	}))
}

// Only the indexed metadata keys are in the client record, so a hunt
// condition can not use any other key.
func TestValidateHuntCondition(t *testing.T) {
	config_obj := &config_proto.Config{
		Defaults: &config_proto.Defaults{
			IndexedClientMetadata: []string{"department"},
		},
	}

	_, err := hunt_manager.ValidateHuntCondition(config_obj,
		&api_proto.HuntCondition{
			Metadata: []*api_proto.HuntMetadataCondition{
				{Key: "department", Regex: "finance"}},
		})
	assert.NoError(t, err)

	// No condition, or one without metadata, needs no index.
	for _, condition := range []*api_proto.HuntCondition{
		nil, {HostnameRegex: "^dc"},
	} {
		_, err = hunt_manager.ValidateHuntCondition(
			&config_proto.Config{}, condition)
		assert.NoError(t, err)
	}

	// Keys are matched exactly, as the client record stores them.
	for _, key := range []string{"site", "Department"} {
		_, err = hunt_manager.ValidateHuntCondition(config_obj,
			&api_proto.HuntCondition{
				Metadata: []*api_proto.HuntMetadataCondition{
					{Key: key, Regex: "x"}},
			})
		assert.Error(t, err, key)
		assert.Contains(t, err.Error(), "indexed_client_metadata")
	}

	// The regex is still checked.
	_, err = hunt_manager.ValidateHuntCondition(config_obj,
		&api_proto.HuntCondition{
			Metadata: []*api_proto.HuntMetadataCondition{
				{Key: "department", Regex: "("}},
		})
	assert.Error(t, err)

	// No indexed keys at all.
	_, err = hunt_manager.ValidateHuntCondition(&config_proto.Config{},
		&api_proto.HuntCondition{
			Metadata: []*api_proto.HuntMetadataCondition{
				{Key: "department", Regex: "x"}},
		})
	assert.Error(t, err)
}

func TestConditionMatcherInvalid(t *testing.T) {
	for _, condition := range []*api_proto.HuntCondition{
		{HostnameRegex: "dc["},
		{Metadata: []*api_proto.HuntMetadataCondition{
			{Key: "department", Regex: "("}}},
		{Metadata: []*api_proto.HuntMetadataCondition{
			{Regex: "finance"}}},
	} {
		_, err := hunt_manager.NewConditionMatcher(condition)
		assert.Error(t, err)
	}
}
