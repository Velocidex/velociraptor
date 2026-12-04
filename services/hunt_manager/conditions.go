package hunt_manager

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/Velocidex/ordereddict"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
)

type metadataMatcher struct {
	key   string
	regex *regexp.Regexp
}

// ConditionMatcher checks a client against the OS, hostname and
// metadata parts of a hunt condition. It does not check labels: the
// hunt manager asks the labeler and the hunt estimate reads the
// label index.
type ConditionMatcher struct {
	os       api_proto.HuntOsCondition_OS
	hostname *regexp.Regexp
	metadata []metadataMatcher
}

// NewConditionMatcher compiles the expressions in the condition. It
// fails when one of them is not a valid regular expression, so it
// also validates a condition before the hunt is stored.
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

// NeedsClientInfo reports whether MatchOS or MatchHostname can
// reject a client, so callers can skip reading the client record.
func (self *ConditionMatcher) NeedsClientInfo() bool {
	return self.hostname != nil ||
		self.os != api_proto.HuntOsCondition_ALL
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

func (self *ConditionMatcher) HasMetadata() bool {
	return len(self.metadata) > 0
}

// MatchMetadata passes if every metadata condition matches. A key
// the client does not have is matched as an empty value, so ^$
// selects the clients without that key.
func (self *ConditionMatcher) MatchMetadata(metadata *ordereddict.Dict) bool {
	for _, item := range self.metadata {
		value := ""
		if metadata != nil {
			value_any, pres := metadata.Get(item.key)
			if pres && !utils.IsNil(value_any) {
				value = utils.ToString(value_any)
			}
		}

		if !item.regex.MatchString(value) {
			return false
		}
	}
	return true
}
