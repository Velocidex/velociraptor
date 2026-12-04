package hunt_manager_test

import (
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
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
		assert.False(t, matcher.HasMetadata())
		assert.True(t, matcher.MatchOS(""))
		assert.True(t, matcher.MatchOS("linux"))
		assert.True(t, matcher.MatchHostname("", ""))
		assert.True(t, matcher.MatchMetadata(nil))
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
	assert.True(t, matcher.HasMetadata())
	assert.False(t, matcher.NeedsClientInfo())

	for _, test_case := range []struct {
		metadata *ordereddict.Dict
		matches  bool
	}{
		{ordereddict.NewDict().
			Set("department", "Finance").
			Set("site", "Paris office"), true},

		// Every condition has to match.
		{ordereddict.NewDict().
			Set("department", "Finance").
			Set("site", "Berlin"), false},
		{ordereddict.NewDict().
			Set("department", "Finance team").
			Set("site", "London"), false},

		// A missing key is an empty value.
		{ordereddict.NewDict().
			Set("department", "Finance"), false},
		{ordereddict.NewDict().
			Set("department", "finance").
			Set("site", "london").
			Set("ticket", "INC-1"), false},
		{ordereddict.NewDict().
			Set("department", "finance").
			Set("site", "london").
			Set("ticket", ""), true},

		{ordereddict.NewDict(), false},
		{nil, false},
	} {
		assert.Equal(t, test_case.matches,
			matcher.MatchMetadata(test_case.metadata),
			"%v", test_case.metadata)
	}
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
