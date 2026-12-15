package file

import (
	"os"

	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
)

const (
	TRUCATE_FILE_FLAGS = utils.TRUCATE_FILE_FLAGS
	APPEND_FILE_FLAGS  = utils.APPEND_FILE_FLAGS

	DEFAULT_PERMISSION = utils.DEFAULT_PERMISSION
)

// Create the output file after checking that the query may write
// there.
func OpenFileForWriting(scope vfilter.Scope, path string,
	flags int, permissions os.FileMode) (*os.File, error) {
	err := vql_subsystem.CheckAccess(scope, acls.FILESYSTEM_WRITE)
	if err != nil {
		return nil, err
	}

	path, err = CheckPath(path)
	if err != nil {
		return nil, err
	}

	if flags == 0 {
		flags = TRUCATE_FILE_FLAGS
	}

	return os.OpenFile(path, flags, permissions)
}

func CreateIntermediateDirectories(scope vfilter.Scope,
	path string, dir_permissions os.FileMode) error {
	err := vql_subsystem.CheckAccess(scope, acls.FILESYSTEM_WRITE)
	if err != nil {
		return err
	}

	path, err = CheckPath(path)
	if err != nil {
		return err
	}

	return os.MkdirAll(path, dir_permissions)
}
