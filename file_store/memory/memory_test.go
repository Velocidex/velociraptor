package memory_test

import (
	"testing"

	"github.com/stretchr/testify/suite"
	"www.velocidex.com/golang/velociraptor/config"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/memory"
	"www.velocidex.com/golang/velociraptor/file_store/path_specs"
	"www.velocidex.com/golang/velociraptor/file_store/tests"
)

type MemoryTestSuite struct {
	*tests.FileStoreTestSuite

	file_store *memory.MemoryFileStore
}

func (self *MemoryTestSuite) SetupTest() {
	self.file_store.Clear()
}

func TestMemoeyFileStore(t *testing.T) {
	config_obj := config.GetDefaultConfig()
	file_store_factory := memory.NewMemoryFileStore(config_obj)

	file_store.OverrideFilestoreImplementation(config_obj, file_store_factory)

	suite.Run(t, &MemoryTestSuite{
		FileStoreTestSuite: tests.NewFileStoreTestSuite(config_obj, file_store_factory),
		file_store:         file_store_factory,
	})
}

func (self *MemoryTestSuite) TestMoveRemovesSourcePath() {
	src := path_specs.NewSafeFilestorePath("staging")
	dest := path_specs.NewSafeFilestorePath("live")
	writer, err := self.file_store.WriteFile(src)
	self.Require().NoError(err)
	self.Require().NoError(writer.Close())
	self.Require().NoError(self.file_store.Move(src, dest))

	self.Equal(self.file_store.Data.Keys(), self.file_store.Paths.Keys())
	self.Require().Len(self.file_store.Paths.Keys(), 1)
	self.Equal(dest, self.file_store.Paths.Items()[0].Value)
}
