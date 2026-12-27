package mock

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
)

/* A Mock accessor to add to tests.

To use define the new mock filesystem:

LET FS <= dict(
  `/var/tmp/foo.txt`=dict(
    content="Content of file"
    data=dict(DevMajor=8)))

LET og_manager <= mock_filesystem(FS=FS, accessor="auto")

   .... run test

// Restore the manager
LET `$device_manager` <= og_manager

*/

type MockFilesystemArgs struct {
	FS       *ordereddict.Dict `vfilter:"required,field=fs,doc=The filesystem to mock."`
	Accessor []string          `vfilter:"required,field=accessor,doc=One or more accessors to bind the mock filesystem on."`
}

type FSFileInfo struct {
	Content string            `json:"content,omitempty"`
	Size    int64             `json:"size,omitempty"`
	Atime   time.Time         `json:"atime,omitempty"`
	Mtime   time.Time         `json:"mtime,omitempty"`
	Ctime   time.Time         `json:"ctime,omitempty"`
	Btime   time.Time         `json:"btime,omitempty"`
	Data    *ordereddict.Dict `json:"data,omitempty"`
	IsDir   bool              `json:"is_dir,omitempty"`
}

type FSRepresentation map[string]FSFileInfo

func (self *FSRepresentation) Parse(from *ordereddict.Dict) error {
	serialized, err := from.MarshalJSON()
	if err != nil {
		return err
	}

	return json.Unmarshal(serialized, self)
}

type MockFilesystem struct{}

func (self *MockFilesystem) Call(ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) vfilter.Any {

	defer vql_subsystem.RegisterMonitor(ctx, "mock_filesystem", args)()

	arg := &MockFilesystemArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("mock_filesystem: %s", err.Error())
		return vfilter.Null{}
	}

	fs_spec, err := parseFileSystem(arg.FS)
	if err != nil {
		scope.Log("mock_filesystem: %s", err.Error())
		return vfilter.Null{}
	}

	fs := accessors.NewVirtualFilesystemAccessor(accessors.MustNewLinuxOSPath("/"))
	for path, fileinfo := range fs_spec {
		if fileinfo.IsDir {
			fs.SetVirtualDirectory(accessors.MustNewLinuxOSPath(path), &accessors.VirtualFileInfo{
				IsDir_: true, Data_: fileinfo.Data,
			})
		} else {
			fs.SetVirtualFileInfo(&accessors.VirtualFileInfo{
				Path:    accessors.MustNewLinuxOSPath(path),
				Data_:   fileinfo.Data,
				Size_:   fileinfo.Size,
				Atime_:  fileinfo.Atime,
				Mtime_:  fileinfo.Mtime,
				Ctime_:  fileinfo.Ctime,
				Btime_:  fileinfo.Btime,
				RawData: []byte(fileinfo.Content),
			})

		}
	}

	og_manager := accessors.GetManager(scope).Copy()
	manager := accessors.GetManager(scope)
	for _, accessor := range arg.Accessor {
		manager.Register(accessors.DescribeAccessor(
			fs, accessors.AccessorDescriptor{Name: accessor}))
	}

	return og_manager
}

func parseFileSystem(in *ordereddict.Dict) (FSRepresentation, error) {
	var tmp_fs, fs FSRepresentation
	err := tmp_fs.Parse(in)
	if err != nil {
		return nil, err
	}

	err = fs.Parse(in)
	if err != nil {
		return nil, err
	}

	// Fill intermediate directories.
	for path, fileinfo := range tmp_fs {
		pathspec := accessors.MustNewLinuxOSPath(path)
		fs.ensureDirs(pathspec.Dirname(), FSFileInfo{
			Data:  fileinfo.Data,
			IsDir: true,
		})
	}

	return fs, nil
}

func (self FSRepresentation) ensureDirs(dir *accessors.OSPath, template FSFileInfo) {
	if len(dir.Components) == 0 {
		return
	}

	path := dir.String()
	_, pres := self[path]
	if pres {
		return
	}

	self[path] = template
	self.ensureDirs(dir.Dirname(), template)
}

func (self MockFilesystem) Info(scope vfilter.Scope,
	type_map *vfilter.TypeMap) *vfilter.FunctionInfo {
	return &vfilter.FunctionInfo{
		Name:     "mock_filesystem",
		Doc:      "Mock the filesystem - used for tests.",
		ArgType:  type_map.AddType(scope, &MockFilesystemArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Build(),
	}
}

func init() {
	vql_subsystem.RegisterFunction(&MockFilesystem{})
}
