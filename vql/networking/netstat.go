package networking

import (
	"www.velocidex.com/golang/velociraptor/acls"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	vfilter "www.velocidex.com/golang/vfilter"
)

type _NetstatPlugin struct{}

func (self _NetstatPlugin) Info(
	scope vfilter.Scope,
	type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name:    "netstat",
		Doc:     "Collect network information.",
		ArgType: type_map.AddType(scope, &NetstatArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(
			acls.MACHINE_STATE).Build(),
	}
}

func init() {
	vql_subsystem.RegisterPlugin(&_NetstatPlugin{})
}
