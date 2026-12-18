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
package filesystem

import (
	"context"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/utils/securefile"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	vfilter "www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

type SecureVerifyFileArgs struct {
	Path  *accessors.OSPath `vfilter:"required,field=path,doc=Path of the file to verify"`
	Hash  string            `vfilter:"required,field=hash,doc=Expected SHA256 hash of the file"`
	Prune bool              `vfilter:"optional,field=prune,doc=Remove the file when verification fails"`
}

type SecureVerifyFileFunction struct{}

func (self SecureVerifyFileFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "secure_verify_file", args)()

	arg := &SecureVerifyFileArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("secure_verify_file: %v", err)
		return false
	}

	if arg.Path == nil {
		scope.Log("secure_verify_file: path is required")
		return false
	}

	if arg.Prune {
		err := vql_subsystem.CheckAccess(scope, acls.FILESYSTEM_WRITE)
		if err != nil {
			scope.Log("secure_verify_file: %v", err)
			return false
		}
		pruned, err := securefile.PruneInvalidFile(arg.Path.String(), arg.Hash)
		if err != nil {
			scope.Log("secure_verify_file: %v", err)
			return false
		}
		if pruned {
			scope.Log("secure_verify_file: removed invalid cache file %v",
				arg.Path.String())
			return false
		}
	}

	err = securefile.VerifyFile(arg.Path.String(), arg.Hash)
	if err != nil {
		scope.Log("secure_verify_file: %v", err)
		return false
	}
	return true
}

func (self SecureVerifyFileFunction) Info(
	scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:    "secure_verify_file",
		Doc:     "Verify that a file is secured from unprivileged tampering and matches a SHA256 hash. With prune=TRUE, failed cache entries are removed.",
		ArgType: type_map.AddType(scope, &SecureVerifyFileArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(
			acls.FILESYSTEM_READ).Build(),
		Version: 1,
	}
}

type SecureCopyFileArgs struct {
	Filename    *accessors.OSPath `vfilter:"required,field=filename,doc=The file to copy from."`
	Destination string            `vfilter:"required,field=dest,doc=The destination file to write."`
	Hash        string            `vfilter:"required,field=hash,doc=Expected SHA256 hash of the file"`
	Executable  bool              `vfilter:"optional,field=executable,doc=Make the destination executable by its owner"`
}

type SecureCopyFileFunction struct{}

func (self SecureCopyFileFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {
	defer vql_subsystem.RegisterMonitor(ctx, "secure_copy_file", args)()

	arg := &SecureCopyFileArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("secure_copy_file: %v", err)
		return vfilter.Null{}
	}

	if arg.Filename == nil {
		scope.Log("secure_copy_file: filename is required")
		return vfilter.Null{}
	}

	dest, err := securefile.SecureCopy(
		arg.Filename.String(), arg.Destination, arg.Hash, arg.Executable)
	if err != nil {
		scope.Log("secure_copy_file: %v", err)
		return vfilter.Null{}
	}
	return dest
}

func (self SecureCopyFileFunction) Info(
	scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:    "secure_copy_file",
		Doc:     "Atomically copy a file after verifying its SHA256 hash and security attributes.",
		ArgType: type_map.AddType(scope, &SecureCopyFileArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(
			acls.FILESYSTEM_WRITE, acls.FILESYSTEM_READ).Build(),
		Version: 1,
	}
}

func init() {
	vql_subsystem.RegisterFunction(SecureVerifyFileFunction{})
	vql_subsystem.RegisterFunction(SecureCopyFileFunction{})
}
