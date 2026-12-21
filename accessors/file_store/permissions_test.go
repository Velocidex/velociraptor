package file_store_test

import (
	"testing"

	"www.velocidex.com/golang/velociraptor/accessors"
	file_store_accessor "www.velocidex.com/golang/velociraptor/accessors/file_store"
	fs_accessor "www.velocidex.com/golang/velociraptor/accessors/file_store"
	"www.velocidex.com/golang/velociraptor/config"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/path_specs"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/services/sanity"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

func TestFSAccessorSecurity(t *testing.T) {
	config_obj := config.GetDefaultConfig()
	sanity_service := &sanity.SanityChecks{}

	// No security set - everything is allowed.
	config_obj.Security = &config_proto.Security{
		DeniedFsAccessorPrefix: []string{
			"XXXXX",
		},
	}

	sanity_service.CheckSecuritySettings(config_obj)

	assert.NoError(t, fs_accessor.IsFileAccessible(paths.BACKUPS_ROOT.AddChild("File"), ""))
	assert.NoError(t, fs_accessor.IsFileAccessible(paths.PUBLIC_ROOT.AddChild("C.123"), ""))

	// Block access to sensitive locations
	config_obj.Security = &config_proto.Security{
		DeniedFsAccessorPrefix: []string{
			"backups",
			"config",
		},
	}

	sanity_service.CheckSecuritySettings(config_obj)

	// Make sure we treat files with empty components correcrly.
	filename1 := path_specs.NewUnsafeFilestorePath("backups", "file")
	assert.Error(t, fs_accessor.IsFileAccessible(filename1, ""))

	filename2 := path_specs.NewUnsafeFilestorePath("", "backups", "file")
	assert.Error(t, fs_accessor.IsFileAccessible(filename2, ""))

	// Both pathspecs actually end up in the same filepath
	db, err := datastore.GetDB(config_obj)
	assert.NoError(t, err)
	assert.Equal(t,
		datastore.AsFilestoreFilename(db, config_obj, filename1),
		datastore.AsFilestoreFilename(db, config_obj, filename2))

	// Check permission filtering within the DeniedFsAccessorPrefix
	assert.Error(t, fs_accessor.IsFileAccessible(
		paths.BACKUPS_ROOT.AddChild("File"), ""))
	assert.NoError(t, fs_accessor.IsFileAccessible(
		paths.PUBLIC_ROOT.AddChild("C.123"), ""))
	assert.NoError(t, fs_accessor.IsFileAccessible(
		paths.DOWNLOADS_ROOT.AddChild("C.123", "somefile.zip"), ""))

	// Case insensitive
	assert.Error(t, fs_accessor.IsFileAccessible(
		path_specs.NewUnsafeFilestorePath("Backups", "File"), ""))
}

func (self *FSAccessorTest) TestUnicodePaths() {
	// Block access to sensitive locations
	self.ConfigObj.Security = &config_proto.Security{
		DeniedFsAccessorPrefix: []string{
			"backups",
			"config",
		},
	}

	sanity_service := &sanity.SanityChecks{}
	sanity_service.CheckSecuritySettings(self.ConfigObj)

	file_store_factory := file_store.GetFileStore(self.ConfigObj)
	filename := path_specs.FromGenericComponentList([]string{"Backups", "Test.txt"})
	w, err := file_store_factory.WriteFile(filename)
	assert.NoError(self.T(), err)
	_, _ = w.Write([]byte("Hello"))
	w.Close()

	for _, test_path := range []string{
		"/Backups/Test.txt",
		"/backups/Test.txt",
		"/Backupſ/Test.txt",
	} {
		accessor := file_store_accessor.NewFileStoreFileSystemAccessor(self.ConfigObj)
		path, err := accessors.NewGenericOSPath(test_path)
		assert.NoError(self.T(), err)
		_, err = accessor.OpenWithOSPath(path)
		assert.Error(self.T(), err)
		assert.ErrorContains(self.T(), err, "No access to filesystem path")
	}
}
