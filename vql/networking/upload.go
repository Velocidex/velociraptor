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
package networking

import (
	"context"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/accessors/file"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/artifacts"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/uploads"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/functions"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

// We also offer a VQL function to manage the upload.
// Example: select upload(file=FullPath) from glob(globs="/bin/*")

type UploadFunctionArgs struct {
	File     *accessors.OSPath `vfilter:"required,field=file,doc=The file to upload"`
	Name     *accessors.OSPath `vfilter:"optional,field=name,doc=The name of the file that should be stored on the server"`
	Accessor string            `vfilter:"optional,field=accessor,doc=The accessor to use"`
	Mtime    vfilter.Any       `vfilter:"optional,field=mtime,doc=Modified time to record"`
	Atime    vfilter.Any       `vfilter:"optional,field=atime,doc=Access time to record"`
	Ctime    vfilter.Any       `vfilter:"optional,field=ctime,doc=Change time to record"`
	Btime    vfilter.Any       `vfilter:"optional,field=btime,doc=Birth time to record"`
}

type UploadFunction struct{}

func (self *UploadFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	defer vql_subsystem.RegisterMonitor(ctx, "upload", args)()

	uploader, ok := artifacts.GetUploader(scope)
	if !ok {
		scope.Log("upload: Uploader not configured.")
		return vfilter.Null{}
	}

	arg := &UploadFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("upload: %v", err)
		return vfilter.Null{}
	}

	if arg.File == nil {
		return vfilter.Null{}
	}

	accessor_name := arg.Accessor
	if accessor_name == "" {
		accessor_name = "auto"
	}

	accessor, err := accessors.GetAccessor(accessor_name, scope)
	if err != nil {
		scope.Log("upload: %v", err)
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}

	file, err := accessor.OpenWithOSPath(arg.File)
	if err != nil {
		scope.Log("upload: Unable to open %s: %s",
			arg.File, err.Error())
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}
	defer file.Close()

	stat, err := accessor.LstatWithOSPath(arg.File)
	if err != nil {
		scope.Log("upload: Unable to stat %s: %v",
			arg.File, err)
		return vfilter.Null{}
	}

	mtime, err := functions.TimeFromAny(ctx, scope, arg.Mtime)
	if err != nil {
		mtime = stat.ModTime()
	}

	atime, _ := functions.TimeFromAny(ctx, scope, arg.Atime)
	ctime, _ := functions.TimeFromAny(ctx, scope, arg.Ctime)
	btime, _ := functions.TimeFromAny(ctx, scope, arg.Btime)

	upload_response, err := uploader.Upload(
		ctx, scope, arg.File,
		accessor_name,
		arg.Name,
		stat.Size(), // Expected size.
		mtime, atime, ctime, btime, stat.Mode(),
		file)
	if err != nil {
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}
	return upload_response.AsDict()
}

func (self UploadFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name: "upload",
		Doc: "Upload a file to the upload service. For a Velociraptor " +
			"client this will upload the file into the flow and store " +
			"it in the server's file store.",
		ArgType:  type_map.AddType(scope, &UploadFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.FILESYSTEM_READ).Build(),
		Version:  3,
	}
}

type UploadDirectoryFunctionArgs struct {
	File       *accessors.OSPath `vfilter:"required,field=file,doc=The file to upload"`
	Name       *accessors.OSPath `vfilter:"optional,field=name,doc=Filename to be stored within the output directory"`
	Accessor   string            `vfilter:"optional,field=accessor,doc=The accessor to use"`
	OutputPath string            `vfilter:"required,field=output,doc=An output directory to store files in."`

	Mtime vfilter.Any `vfilter:"optional,field=mtime,doc=Modified time to set the output file."`
	Atime vfilter.Any `vfilter:"optional,field=atime,doc=Access time to set the output file."`
	Ctime vfilter.Any `vfilter:"optional,field=ctime,doc=Change time to set the output file."`
	Btime vfilter.Any `vfilter:"optional,field=btime,doc=Birth time to set the output file."`
}

type UploadDirectoryFunction struct{}

func (self *UploadDirectoryFunction) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	defer vql_subsystem.RegisterMonitor(ctx, "upload_directory", args)()

	arg := &UploadDirectoryFunctionArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("upload_directory: %s", err.Error())
		return vfilter.Null{}
	}

	// Make sure we are allowed to write there.
	output_path, err := file.CheckPath(arg.OutputPath)
	if err != nil {
		scope.Log("upload_directory: %v", err)
		return vfilter.Null{}
	}

	uploader := &uploads.FileBasedUploader{
		UploadDir: output_path,
	}

	if arg.File == nil {
		return vfilter.Null{}
	}

	// We are going to write on the filesystem.
	err = vql_subsystem.CheckAccess(scope, acls.FILESYSTEM_WRITE)
	if err != nil {
		scope.Log("upload_directory: %s", err)
		return vfilter.Null{}
	}

	accessor, err := accessors.GetAccessor(arg.Accessor, scope)
	if err != nil {
		scope.Log("upload_directory: %v", err)
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}

	file, err := accessor.OpenWithOSPath(arg.File)
	if err != nil {
		scope.Log("upload_directory: Unable to open %s: %s",
			arg.File.String(), err.Error())
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}
	defer file.Close()

	stat, err := accessor.LstatWithOSPath(arg.File)
	if err != nil {
		scope.Log("upload_directory: Unable to stat %s: %v",
			arg.File.String(), err)
		return vfilter.Null{}
	}

	if stat.IsDir() {
		return vfilter.Null{}
	}

	// Stat only has a single time.
	mtime, err := functions.TimeFromAny(ctx, scope, arg.Mtime)
	if err != nil {
		mtime = stat.ModTime()
	}

	atime, _ := functions.TimeFromAny(ctx, scope, arg.Atime)
	ctime, _ := functions.TimeFromAny(ctx, scope, arg.Ctime)
	btime, _ := functions.TimeFromAny(ctx, scope, arg.Btime)

	upload_response, err := uploader.Upload(
		ctx, scope, arg.File,
		arg.Accessor,
		arg.Name,
		stat.Size(), // Expected size.
		mtime, atime, ctime, btime, stat.Mode(),
		file)
	if err != nil {
		return &uploads.UploadResponse{
			Error: err.Error(),
		}
	}
	return upload_response
}

func (self UploadDirectoryFunction) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "upload_directory",
		Doc:      "Upload a file to an upload directory. The final filename will be the output directory path followed by the filename path.",
		ArgType:  type_map.AddType(scope, &UploadDirectoryFunctionArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(acls.FILESYSTEM_WRITE).Build(),
	}
}

type UploadPathArgs struct {
	Upload   *ordereddict.Dict `vfilter:"required,field=upload,doc=The upload record as returned by the upload() function"`
	FlowId   string            `vfilter:"optional,field=flow_id,doc=An optional flow id hint"`
	ClientId string            `vfilter:"optional,field=client_id,doc=An optional client ID hint"`
}

type UploadPath struct{}

func (self *UploadPath) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	defer vql_subsystem.RegisterMonitor(ctx, "upload_path", args)()

	arg := &UploadPathArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("upload_path: %v", err)
		return vfilter.Null{}
	}

	uploader, _ := arg.Upload.GetString("Uploader")
	switch uploader {
	case constants.ClientUploaderName:
		return self.parseClient(scope, arg)

		// These uploaders store the full filestore path in the
		// components
	case constants.NotebookUploaderName,
		constants.FileStoreUploaderName:
		return self.parseFilestore(scope, arg)

	}
	return vfilter.Null{}
}

// get the filestore path from the entire components list.
func (self *UploadPath) parseFilestore(
	scope vfilter.Scope, arg *UploadPathArgs) vfilter.Any {
	components, _ := arg.Upload.GetStrings("Components")

	res, _ := accessors.NewFileStorePath("")
	return res.Append(components...)
}

// Get the filestore path from the client uploader result. The
// client's uploader runs independently of the server so has no idea
// where the server will store the file. The server combines
// additional information like client id and flow id to determine the
// final storage location. This function encapsulates this
// knowledge. The flow id and client id may be given explicitly as a
// hint, or they may be fetched from the scope environment (which will
// be present when running in the flow notebook).
func (self *UploadPath) parseClient(
	scope vfilter.Scope, arg *UploadPathArgs) vfilter.Any {

	accessor, _ := arg.Upload.GetString("Accessor")
	components, _ := arg.Upload.GetStrings("Components")
	flow_id := arg.FlowId
	if flow_id == "" {
		flow_id_any, pres := scope.Resolve("FlowId")
		if pres {
			flow_id_str, ok := flow_id_any.(string)
			if ok {
				flow_id = flow_id_str
			}
		}
	}
	if flow_id == "" {
		scope.Log("upload_path: flow id must be specified for Client Uploader")
		return vfilter.Null{}
	}

	client_id := arg.ClientId
	if client_id == "" {
		client_id_any, pres := scope.Resolve("ClientId")
		if pres {
			client_id_str, ok := client_id_any.(string)
			if ok {
				client_id = client_id_str
			}
		}
	}
	if client_id == "" {
		scope.Log("upload_path: client id must be specified for Client Uploader")
		return vfilter.Null{}
	}

	res, _ := accessors.NewFileStorePath("")
	return res.Append("clients", client_id, "collections",
		flow_id, "uploads", accessor).
		Append(components...)
}

func (self UploadPath) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "upload_path",
		Doc:      "Derive the filestore path to the upload.",
		ArgType:  type_map.AddType(scope, &UploadPathArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
		Version:  1,
	}
}

func init() {
	vql_subsystem.RegisterFunction(&UploadPath{})
	vql_subsystem.RegisterFunction(&UploadFunction{})
	vql_subsystem.RegisterFunction(&UploadDirectoryFunction{})
}
