package utils

import (
	"strings"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
)

func GetSuperuserName(
	config_obj *config_proto.Config) string {
	if config_obj == nil ||
		config_obj.Client == nil ||
		config_obj.Client.PinnedServerName == "" {
		return constants.PinnedServerName
	}

	return config_obj.Client.PinnedServerName
}

func IsSuperuser(config_obj *config_proto.Config, principal string) bool {
	return strings.EqualFold(principal, GetSuperuserName(config_obj))
}

func IsGatewayUser(config_obj *config_proto.Config, principal string) bool {
	return strings.EqualFold(principal, GetGatewayName(config_obj))
}

// The name of the gateway certificate. This is specified in the
// GUI.gw_certificate and is populated by the sanity service.
func GetGatewayName(
	config_obj *config_proto.Config) string {
	if config_obj == nil ||
		config_obj.API == nil ||
		config_obj.API.PinnedGwName == "" {
		return constants.PinnedGwName
	}

	return config_obj.API.PinnedGwName
}

func UsernamesEqual(a, b string) bool {
	return strings.ToLower(a) == strings.ToLower(b)
}
