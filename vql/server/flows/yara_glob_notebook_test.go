package flows_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/suite"
	"www.velocidex.com/golang/velociraptor/accessors"
	file_store_accessor "www.velocidex.com/golang/velociraptor/accessors/file_store"
	actions_proto "www.velocidex.com/golang/velociraptor/actions/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	artifact_paths "www.velocidex.com/golang/velociraptor/paths/artifacts"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/uploads"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

type YaraGlobNotebookSuite struct {
	test_utils.TestSuite
}

func (self *YaraGlobNotebookSuite) SetupTest() {
	self.ConfigObj = self.LoadConfig()
	self.ConfigObj.Services.NotebookService = true
	self.ConfigObj.Services.SchedulerService = true
	self.ConfigObj.Services.HuntManager = true
	self.ConfigObj.Services.HuntDispatcher = true
	self.TestSuite.SetupTest()
	accessors.Register(file_store_accessor.NewFileStoreFileSystemAccessor(self.ConfigObj))
}

func (self *YaraGlobNotebookSuite) seedFlow(
	client_id, flow_id, stored_name, log_line string) {
	config_obj := self.ConfigObj
	db, err := datastore.GetDB(config_obj)
	assert.NoError(self.T(), err)
	fs := file_store.GetFileStore(config_obj)
	flow_pm := paths.NewFlowPathManager(client_id, flow_id)

	hit_upload := flow_pm.GetUploadsFile("scope", stored_name, []string{stored_name})
	fd, err := fs.WriteFile(hit_upload.Path())
	assert.NoError(self.T(), err)
	_, err = fd.Write([]byte(log_line))
	assert.NoError(self.T(), err)
	assert.NoError(self.T(), fd.Close())

	empty_name := "/var/log/empty.bin-0-0"
	empty_upload := flow_pm.GetUploadsFile("scope", empty_name, []string{empty_name})
	fd2, err := fs.WriteFile(empty_upload.Path())
	assert.NoError(self.T(), err)
	assert.NoError(self.T(), fd2.Close())

	full_upload := flow_pm.GetUploadsFile(
		"file", "/var/log/access.log", []string{"var", "log", "access.log"})
	fd3, err := fs.WriteFile(full_upload.Path())
	assert.NoError(self.T(), err)
	_, err = fd3.Write([]byte("FULL FILE DATA"))
	assert.NoError(self.T(), err)
	assert.NoError(self.T(), fd3.Close())

	up_writer, err := result_sets.NewResultSetWriter(
		fs, flow_pm.UploadMetadata(), nil, utils.SyncCompleter, result_sets.TruncateMode)
	assert.NoError(self.T(), err)
	up_writer.Write(ordereddict.NewDict().
		Set("vfs_path", hit_upload.VisibleVFSPath()).
		Set("_Components", hit_upload.Path().Components()).
		Set("_accessor", "scope").
		Set("file_size", len(log_line)).
		Set("uploaded_size", len(log_line)))
	up_writer.Write(ordereddict.NewDict().
		Set("vfs_path", empty_upload.VisibleVFSPath()).
		Set("_Components", empty_upload.Path().Components()).
		Set("_accessor", "scope").
		Set("file_size", 0).
		Set("uploaded_size", 0))
	up_writer.Write(ordereddict.NewDict().
		Set("vfs_path", full_upload.VisibleVFSPath()).
		Set("_Components", full_upload.Path().Components()).
		Set("_accessor", "file").
		Set("file_size", 14).
		Set("uploaded_size", 14))
	up_writer.Close()

	art_pm := artifact_paths.NewArtifactPathManagerWithMode(
		config_obj, client_id, flow_id,
		"Generic.Detection.Yara.Glob", artifact_modes.MODE_CLIENT)
	res_writer, err := result_sets.NewResultSetWriter(
		fs, art_pm.Path(), nil, utils.SyncCompleter, result_sets.TruncateMode)
	assert.NoError(self.T(), err)
	res_writer.Write(ordereddict.NewDict().
		Set("OSPath", "/var/log/access.log").
		Set("Rule", "MasscanLog").
		Set("YaraString", "$a").
		Set("HitOffset", 0).
		Set("HitContext", (&uploads.UploadResponse{
			Path:       "String.Data",
			StoredName: stored_name,
			Accessor:   "scope",
			Components: []string{stored_name},
			Size:       uint64(len(log_line)),
			StoredSize: uint64(len(log_line)),
		}).AsDict()))
	res_writer.Write(ordereddict.NewDict().
		Set("OSPath", "/var/log/empty.bin").
		Set("Rule", "IsPE").
		Set("YaraString", "").
		Set("HitOffset", 0).
		Set("HitContext", (&uploads.UploadResponse{
			Path:       "String.Data",
			StoredName: empty_name,
			Accessor:   "scope",
			Components: []string{empty_name},
			Size:       0,
			StoredSize: 0,
		}).AsDict()))
	res_writer.Close()

	client_pm := paths.NewClientPathManager(client_id)
	assert.NoError(self.T(), db.SetSubject(config_obj, client_pm.Path(), &actions_proto.ClientInfo{
		ClientId: client_id,
	}))
	assert.NoError(self.T(), db.SetSubject(config_obj, flow_pm.Path(), &flows_proto.ArtifactCollectorContext{
		SessionId:            flow_id,
		ClientId:             client_id,
		ArtifactsWithResults: []string{"Generic.Detection.Yara.Glob"},
	}))
}

func (self *YaraGlobNotebookSuite) runVQL(template string, env *ordereddict.Dict) []*ordereddict.Dict {
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)
	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NullACLManager{},
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        env,
	}
	scope := manager.BuildScope(builder)
	defer scope.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	multi, err := vfilter.MultiParse(template)
	assert.NoError(self.T(), err)

	var rows []*ordereddict.Dict
	for _, stmt := range multi {
		for row := range stmt.Eval(ctx, scope) {
			if d, ok := row.(*ordereddict.Dict); ok {
				rows = append(rows, d)
			}
		}
	}
	return rows
}

func (self *YaraGlobNotebookSuite) TestYaraGlobNotebookSuggestion() {
	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	globPath := filepath.Join(
		"..", "..", "..", "artifacts", "definitions",
		"Generic", "Detection", "Yara", "Glob.yaml")
	yamlBytes, err := os.ReadFile(globPath)
	assert.NoError(self.T(), err)

	repo, err := manager.GetGlobalRepository(self.ConfigObj)
	assert.NoError(self.T(), err)
	art, err := repo.LoadYaml(string(yamlBytes), services.ArtifactOptions{})
	assert.NoError(self.T(), err)
	assert.True(self.T(), len(art.Sources) > 0)
	assert.True(self.T(), len(art.Sources[0].Notebook) > 0)

	template := art.Sources[0].Notebook[0].Template
	assert.Equal(self.T(), "vql_suggestion", art.Sources[0].Notebook[0].Type)

	line1 := `170.238.36.21 - - [29/Dec/2019:00:09:47 +1000] "GET / HTTP/1.0" 401 691 "-" "masscan/1.0"`
	line2 := `159.203.83.217 - - [29/Dec/2019:10:28:43 +1000] "GET / HTTP/1.0" 401 691 "-" "masscan/1.0"`

	// Seed two clients with the same stored_name to verify hunt disambiguation.
	self.seedFlow("C.1111111111111111", "F.1111", "/var/log/access.log-0-0", line1)
	self.seedFlow("C.2222222222222222", "F.2222", "/var/log/access.log-0-0", line2)

	// Flow notebook mode.
	flowRows := self.runVQL(template, ordereddict.NewDict().
		Set("ClientId", "C.1111111111111111").
		Set("FlowId", "F.1111").
		Set("ArtifactName", "Generic.Detection.Yara.Glob"))
	assert.Equal(self.T(), 2, len(flowRows))
	txt, _ := flowRows[0].GetString("HitContextText")
	assert.Equal(self.T(), line1, txt)
	txt2, _ := flowRows[1].Get("HitContextText")
	assert.True(self.T(), utils.IsNil(txt2), fmt.Sprintf("expected nil for 0-byte upload, got %#v", txt2))

	// Hunt notebook mode.
	fs := file_store.GetFileStore(self.ConfigObj)
	hunt_dispatcher, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(self.T(), err)
	hunt, err := hunt_dispatcher.CreateHunt(
		context.Background(), self.ConfigObj, acl_managers.NullACLManager{},
		&api_proto.Hunt{
			Creator:         "admin",
			HuntDescription: "Yara log hunt",
			StartRequest: &flows_proto.ArtifactCollectorArgs{
				Artifacts: []string{"Generic.Detection.Yara.Glob"},
			},
		})
	assert.NoError(self.T(), err)

	hunt_pm := paths.NewHuntPathManager(hunt.HuntId)
	hc_writer, err := result_sets.NewResultSetWriter(
		fs, hunt_pm.Clients(), nil, utils.SyncCompleter, result_sets.TruncateMode)
	assert.NoError(self.T(), err)
	hc_writer.Write(ordereddict.NewDict().
		Set("ClientId", "C.1111111111111111").
		Set("FlowId", "F.1111"))
	hc_writer.Write(ordereddict.NewDict().
		Set("ClientId", "C.2222222222222222").
		Set("FlowId", "F.2222"))
	hc_writer.Close()

	huntRows := self.runVQL(template, ordereddict.NewDict().
		Set("HuntId", hunt.HuntId).
		Set("ArtifactName", "Generic.Detection.Yara.Glob"))
	assert.Equal(self.T(), 4, len(huntRows))

	got := map[string]string{}
	for _, r := range huntRows {
		cid, _ := r.GetString("ClientId")
		rule, _ := r.GetString("Rule")
		tval, _ := r.GetString("HitContextText")
		got[cid+":"+rule] = tval
	}
	assert.Equal(self.T(), line1, got["C.1111111111111111:MasscanLog"])
	assert.Equal(self.T(), line2, got["C.2222222222222222:MasscanLog"])
	assert.Equal(self.T(), "", got["C.1111111111111111:IsPE"])
	assert.Equal(self.T(), "", got["C.2222222222222222:IsPE"])
}

func TestYaraGlobNotebookSuggestion(t *testing.T) {
	suite.Run(t, &YaraGlobNotebookSuite{})
}
