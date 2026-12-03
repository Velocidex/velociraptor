package pslist

import (
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/vql"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
)

type LookupSidFunctionArgs struct {
	Sid string `vfilter:"required,field=sid,doc=A SID to lookup using LookupAccountSid "`
}

type LookupSidFunction struct{}

func (self *LookupSidFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "lookupSID",
		Doc:      "Get information about the SID.",
		ArgType:  type_map.AddType(scope, &LookupSidFunctionArgs{}),
		Metadata: vql.VQLMetadata().Permissions(acls.MACHINE_STATE).Build(),
	}
}

type UsersPlugin struct{}

func (self *UsersPlugin) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name: "users",
		Doc: "Display information about workstation local users. " +
			"This is obtained through the NetUserEnum() API.",
		Metadata: vql.VQLMetadata().Permissions(acls.MACHINE_STATE).Build(),
	}
}

func init() {
	vql_subsystem.RegisterPlugin(&UsersPlugin{})
	vql_subsystem.RegisterFunction(&LookupSidFunction{})
}
