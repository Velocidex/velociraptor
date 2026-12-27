package repository_test

import (
	"fmt"
	"os"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/vfilter"

	_ "www.velocidex.com/golang/velociraptor/vql/filesystem"
	_ "www.velocidex.com/golang/velociraptor/vql/functions"
	_ "www.velocidex.com/golang/velociraptor/vql/parsers"
)

// Run the real recursion callback without relying on the CI runner's disk.
func (self *PluginTestSuite) TestSSHPrivateKeyFilters() {
	definition, err := os.ReadFile("../../artifacts/definitions/Linux/Ssh/PrivateKeys.yaml")
	self.Require().NoError(err)
	key, err := os.ReadFile("../../artifacts/testdata/files/keys/UnencryptedRSAKeyPair.pem")
	self.Require().NoError(err)

	fs := accessors.NewVirtualFilesystemAccessor(accessors.MustNewLinuxOSPath("/"))
	for dir, major := range map[string]int{"/home": 8, "/proc": 8, "/remote": 999} {
		path := accessors.MustNewLinuxOSPath(dir)
		fs.SetVirtualDirectory(path, &accessors.VirtualFileInfo{
			IsDir_: true, Data_: ordereddict.NewDict().Set("DevMajor", major),
		})
		fs.SetVirtualFileInfo(&accessors.VirtualFileInfo{
			Path: path.Append("key.pem"), RawData: key,
		})
	}

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	self.Require().NoError(err)
	scope := manager.BuildScope(services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NullACLManager{},
		Repository: self.LoadArtifacts(string(definition)),
	})
	defer scope.Close()
	accessors.GetManager(scope).Register(accessors.DescribeAccessor(
		fs, accessors.AccessorDescriptor{Name: "auto"}))

	for _, test := range []struct {
		args string
		want []string
	}{
		{"", []string{"/home/key.pem"}},
		{", LocalFilesystemOnly=FALSE", []string{"/home/key.pem", "/remote/key.pem"}},
		{", ExcludePathRegex='^/unused'", []string{"/home/key.pem", "/proc/key.pem"}},
	} {
		query, err := vfilter.Parse(
			"SELECT OSPath FROM Artifact.Linux.Ssh.PrivateKeys(KeyGlobs='/*/*.pem'" + test.args + ")")
		self.Require().NoError(err)
		var got []string
		for row := range query.Eval(self.Ctx, scope) {
			path, _ := scope.Associative(row, "OSPath")
			got = append(got, fmt.Sprint(path))
		}
		self.ElementsMatch(test.want, got, test.args)
	}
}
