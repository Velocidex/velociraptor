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
package server

import (
	"compress/gzip"
	"context"
	"os"
	"strings"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/accessors/file"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type CompressArgs struct {
	Path     *accessors.OSPath `vfilter:"required,field=path,doc=A path to compress"`
	Accessor string            `vfilter:"optional,field=accessor,doc=Accessor (e.g. ntfs,file)"`
	Output   string            `vfilter:"required,field=output,doc=A path to write the output - default is the path with a .gz extension"`
}

type Compress struct{}

func (self *Compress) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	arg := &CompressArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("compress: %s", err.Error())
		return vfilter.Null{}
	}

	accessor, err := accessors.GetAccessor(arg.Accessor, scope)
	if err != nil {
		scope.Log("compress: %s", err.Error())
		return vfilter.Null{}
	}

	fd, err := accessor.OpenWithOSPath(arg.Path)
	if err != nil {
		scope.Log("compress: %v", err)
		return vfilter.Null{}
	}
	defer fd.Close()

	out_fd, err := file.OpenFileForWriting(scope, arg.Output,
		file.TRUCATE_FILE_FLAGS, file.DEFAULT_PERMISSION)
	if err != nil {
		scope.Log("compress: %v", err)
		return vfilter.Null{}
	}
	defer out_fd.Close()

	zw := gzip.NewWriter(out_fd)
	defer zw.Close()

	zw.Name = strings.Join(arg.Path.Components, "/")

	_, err = utils.Copy(ctx, zw, fd)
	if err != nil {
		scope.Log("compress: %v", err)
		err2 := os.Remove(arg.Output)
		if err2 != nil {
			scope.Log("compress: cleaning up %v (%v)", err2, err)
		}
		return vfilter.Null{}
	}

	return out_fd.Name()
}

func (self Compress) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "compress",
		Doc:      "Compress a file in the server's FileStore. ",
		ArgType:  type_map.AddType(scope, &CompressArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.FILESYSTEM_WRITE, acls.FILESYSTEM_READ).Build(),
		Version:  2,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&Compress{})
}
