package hunt_manager

import (
	"errors"
	"fmt"
	"regexp"

	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/services"
)

type metadataMatcher struct {
	key   string
	regex *regexp.Regexp
}

// ConditionMatcher checks a client against the OS, hostname and
// metadata parts of a hunt condition. All three come from the client
// record, which is held in memory. It does not check labels: the hunt
// manager asks the labeler and the hunt estimate reads the label
// index.
type ConditionMatcher struct {
	os       api_proto.HuntOsCondition_OS
	hostname *regexp.Regexp
	metadata []metadataMatcher
}

// NewConditionMatcher compiles the expressions in the condition. It
// fails when one of them is not a valid regular expression.
func NewConditionMatcher(
	condition *api_proto.HuntCondition) (*ConditionMatcher, error) {
	result := &ConditionMatcher{}
	if condition == nil {
		return result, nil
	}

	result.os = condition.GetOs().GetOs()

	if condition.HostnameRegex != "" {
		re, err := compileConditionRegex(condition.HostnameRegex)
		if err != nil {
			return nil, fmt.Errorf("Invalid hostname condition %q: %w",
				condition.HostnameRegex, err)
		}
		result.hostname = re
	}

	for _, item := range condition.Metadata {
		if item.Key == "" {
			return nil, errors.New("Metadata condition without a key")
		}

		re, err := compileConditionRegex(item.Regex)
		if err != nil {
			return nil, fmt.Errorf("Invalid metadata condition %v=%q: %w",
				item.Key, item.Regex, err)
		}
		result.metadata = append(result.metadata, metadataMatcher{
			key:   item.Key,
			regex: re,
		})
	}

	return result, nil
}

// ValidateHuntCondition is NewConditionMatcher for a new hunt or an
// estimate. It also rejects metadata keys that are not listed in
// Defaults.indexed_client_metadata. Only those keys are kept in the
// client record, and reading any other key would cost a datastore
// read for every client the hunt manager checks.
func ValidateHuntCondition(
	config_obj *config_proto.Config,
	condition *api_proto.HuntCondition) (*ConditionMatcher, error) {

	indexed := make(map[string]bool)
	if config_obj.Defaults != nil {
		for _, key := range config_obj.Defaults.IndexedClientMetadata {
			indexed[key] = true
		}
	}

	for _, item := range condition.GetMetadata() {
		if item.Key != "" && !indexed[item.Key] {
			return nil, fmt.Errorf(
				"Metadata condition on %q: only the keys in "+
					"Defaults.indexed_client_metadata can be used in "+
					"a hunt condition", item.Key)
		}
	}

	return NewConditionMatcher(condition)
}

// Hunt conditions match like the VQL =~ operator: case insensitive
// and not anchored.
func compileConditionRegex(expression string) (*regexp.Regexp, error) {
	return regexp.Compile("(?i)" + expression)
}

// MatchOS takes the System field of the client record.
func (self *ConditionMatcher) MatchOS(system string) bool {
	switch self.os {
	case api_proto.HuntOsCondition_WINDOWS:
		return services.NewClientOS(system) == services.Windows
	case api_proto.HuntOsCondition_LINUX:
		return services.NewClientOS(system) == services.Linux
	case api_proto.HuntOsCondition_OSX:
		return services.NewClientOS(system) == services.MacOS
	}
	return true
}

// NeedsClientInfo reports whether the matcher can reject a client, so
// callers can skip reading the client record.
func (self *ConditionMatcher) NeedsClientInfo() bool {
	return self.hostname != nil ||
		self.os != api_proto.HuntOsCondition_ALL ||
		len(self.metadata) > 0
}

// MatchHostname passes if the expression matches either name. Both
// are empty until the client is interrogated. Such a client never
// matches, even if the expression accepts an empty string. The hunt
// manager checks it again after the interrogation.
func (self *ConditionMatcher) MatchHostname(hostname, fqdn string) bool {
	if self.hostname == nil {
		return true
	}
	if hostname == "" && fqdn == "" {
		return false
	}
	return self.hostname.MatchString(hostname) ||
		self.hostname.MatchString(fqdn)
}

// MatchMetadata takes the Metadata field of the client record, which
// holds the indexed keys. It passes if every metadata condition
// matches. A key the client does not have is matched as an empty
// value, so ^$ selects the clients without that key.
func (self *ConditionMatcher) MatchMetadata(metadata map[string]string) bool {
	for _, item := range self.metadata {
		if !item.regex.MatchString(metadata[item.key]) {
			return false
		}
	}
	return true
}

// MatchClientInfo applies MatchOS, MatchHostname and MatchMetadata to
// a client record.
func (self *ConditionMatcher) MatchClientInfo(
	record *actions_proto.ClientInfo) bool {
	return self.MatchOS(record.System) &&
		self.MatchHostname(record.Hostname, record.Fqdn) &&
		self.MatchMetadata(record.Metadata)
}
