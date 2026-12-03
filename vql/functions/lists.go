/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/
package functions

import (
	"context"
	"reflect"
	"strings"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
	"www.velocidex.com/golang/vfilter/types"
)

type ArrayFunctionArgs struct {
	Value vfilter.Any `vfilter:"optional,field=_,doc=If specified we initialize the array from this parameter."`
}

type ArrayFunction struct{}

func (self *ArrayFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "array", args)()

	arg := &ArrayFunctionArgs{}
	kwargs, err := arg_parser.ExtractKWArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("ERROR:alert: %v", err)
		return &vfilter.Null{}
	}

	result := []vfilter.Any{}

	if arg.Value != nil {
		value := vql_subsystem.Materialize(ctx, scope, arg.Value)

		a_value := reflect.Indirect(reflect.ValueOf(value))
		a_type := a_value.Type()
		if a_type.Kind() == reflect.Slice {
			for i := 0; i < a_value.Len(); i++ {
				result = append(result, a_value.Index(i).Interface())
			}
		} else {
			result = append(result, value)
		}
	}

	for _, i := range kwargs.Items() {
		value := vql_subsystem.Materialize(ctx, scope, i.Value)
		result = append(result, value)
	}

	return result
}

func (self ArrayFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:         "array",
		Doc:          "Create an array with all the args.",
		Metadata:     vql_subsystem.VQLMetadata().Build(),
		FreeFormArgs: true,
	}
}

type JoinFunctionArgs struct {
	Array []string `vfilter:"required,field=array,doc=The array to join"`
	Sep   string   `vfilter:"optional,field=sep,doc=The separator. Defaults to an empty string if not explicitly set"`
}

type JoinFunction struct{}

func (self *JoinFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "join", args)()
	arg := &JoinFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("join: %s", err.Error())
		return false
	}

	return strings.Join(arg.Array, arg.Sep)
}

func (self JoinFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "join",
		Doc:      "Join all the args on a separator.",
		ArgType:  type_map.AddType(scope, &JoinFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
	}
}

type LenFunctionArgs struct {
	List vfilter.Any `vfilter:"required,field=list,doc=A list of items to filter"`
}
type LenFunction struct{}

func (self *LenFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "len", args)()
	arg := &LenFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("len: %s", err.Error())
		return &vfilter.Null{}
	}

	switch t := arg.List.(type) {
	case types.Materializer:
		arg.List = t.Materialize(ctx, scope)

	case types.LazyExpr:
		arg.List = t.Reduce(ctx)
	}

	slice := reflect.ValueOf(arg.List)
	// A slice of strings. Only the following are supported
	// https://golang.org/pkg/reflect/#Value.Len
	if slice.Type().Kind() == reflect.Slice ||
		slice.Type().Kind() == reflect.Map ||
		slice.Type().Kind() == reflect.Array ||
		slice.Type().Kind() == reflect.String {
		return slice.Len()
	}

	dict, ok := arg.List.(utils.Lengther)
	if ok {
		return dict.Len()
	}

	return 0
}

func (self LenFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "len",
		Doc:      "Returns the length of an object.",
		ArgType:  type_map.AddType(scope, &LenFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
	}
}

type SliceFunctionArgs struct {
	List  vfilter.Any `vfilter:"required,field=list,doc=A list of items to slice"`
	Start uint64      `vfilter:"required,field=start,doc=Start index (0 based)"`
	End   uint64      `vfilter:"required,field=end,doc=End index (0 based)"`
}
type SliceFunction struct{}

func (self *SliceFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	defer vql_subsystem.RegisterMonitor(ctx, "slice", args)()

	arg := &SliceFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("slice: %s", err.Error())
		return &vfilter.Null{}
	}

	slice := reflect.ValueOf(arg.List)
	// A slice of strings. Only the following are supported
	// https://golang.org/pkg/reflect/#Value.Len
	if slice.Type().Kind() == reflect.Slice ||
		slice.Type().Kind() == reflect.Map ||
		slice.Type().Kind() == reflect.Array ||
		slice.Type().Kind() == reflect.String {

		if arg.End > uint64(slice.Len()) {
			arg.End = uint64(slice.Len())
		}

		if arg.Start > arg.End {
			arg.Start = arg.End
		}

		result := make([]interface{}, 0, arg.End-arg.Start)
		for i := arg.Start; i < arg.End; i++ {
			result = append(result, slice.Index(int(i)).Interface())
		}

		return result
	}

	dict, ok := arg.List.(*ordereddict.Dict)
	if ok {
		keys := dict.Keys()
		if arg.End > uint64(len(keys)) {
			arg.End = uint64(len(keys))
		}

		if arg.Start > arg.End {
			arg.Start = arg.End
		}

		result := make([]interface{}, 0, arg.End-arg.Start)
		for i := arg.Start; i < arg.End; i++ {
			result = append(result, keys[int(i)])
		}
		return result
	}

	return []vfilter.Any{}
}

func (self SliceFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "slice",
		Doc:      "Slice an array.",
		ArgType:  type_map.AddType(scope, &SliceFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
	}
}

func init() {
	vql_subsystem.RegisterFunction(&SliceFunction{})
	vql_subsystem.RegisterFunction(&ArrayFunction{})
	vql_subsystem.RegisterFunction(&JoinFunction{})
	vql_subsystem.RegisterFunction(&LenFunction{})
}
