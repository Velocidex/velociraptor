package users

import (
	"context"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type WhoAmIFunctionArgs struct {
	Original bool `vfilter:"optional,field=original,doc=Report the original username (before impersonation)."`
}
type WhoAmIFunction struct{}

func (self *WhoAmIFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &WhoAmIFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("whoami: %s", err)
		return vfilter.Null{}
	}

	if arg.Original {
		return vql_subsystem.GetOriginalPrincipal(scope)
	}

	return vql_subsystem.GetPrincipal(scope)
}

func (self WhoAmIFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "whoami",
		Doc:      "Returns the username that is running the query.",
		ArgType:  type_map.AddType(scope, &WhoAmIFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
		Version:  2,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&WhoAmIFunction{})
}
