package downloads

import (
	"context"
	"io/ioutil"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/suite"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/file_store/path_specs"
	"www.velocidex.com/golang/velociraptor/file_store/test_utils"
	flows_proto "www.velocidex.com/golang/velociraptor/flows/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/reporting"
	"www.velocidex.com/golang/velociraptor/result_sets"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/hunt_dispatcher"
	"www.velocidex.com/golang/velociraptor/services/scheduler"
	"www.velocidex.com/golang/velociraptor/third_party/zip"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/server/clients"
	"www.velocidex.com/golang/velociraptor/vql/server/hunts"
	"www.velocidex.com/golang/velociraptor/vql/tools/collector"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
	"www.velocidex.com/golang/vfilter"

	_ "www.velocidex.com/golang/velociraptor/accessors/data"
	_ "www.velocidex.com/golang/velociraptor/accessors/file"
	_ "www.velocidex.com/golang/velociraptor/accessors/ntfs"
	_ "www.velocidex.com/golang/velociraptor/vql/protocols"
)

type TestSuite struct {
	test_utils.TestSuite
	client_id string

	acl_manager vql_subsystem.ACLManager
}

func (self *TestSuite) SetupTest() {
	self.ConfigObj = self.LoadConfig()
	self.ConfigObj.Services.HuntDispatcher = true
	self.ConfigObj.Services.HuntManager = true
	self.ConfigObj.Services.ServerArtifacts = true
	self.ConfigObj.Services.SchedulerService = true
	self.ConfigObj.Services.VfsService = true

	self.LoadArtifactsIntoConfig([]string{`
name: Custom.TestArtifactUpload
type: CLIENT
sources:
- query: SELECT * FROM info()
`, `
name: Server.Audit.Logs
type: SERVER_EVENT
`, `
name: TestArtifact
type: SERVER
sources:
- query: |
    SELECT "Hello" AS Col, pathspec(parse="/bin/ls", path_type="linux") AS OSPath,
      upload(accessor="data", file="Some Data", name="test.txt") AS Upload1,
      upload(accessor="data", file="Some Other Data", name="test2.txt") AS Upload2
    FROM scope()
`})

	self.TestSuite.SetupTest()

	Clock = utils.NewMockClock(time.Unix(1602103388, 0))
	reporting.Clock = Clock

	// Create an administrator user
	principal := utils.GetSuperuserName(self.ConfigObj)
	err := services.GrantRoles(self.ConfigObj, principal,
		"admin", []string{"administrator"})
	assert.NoError(self.T(), err)

	self.acl_manager = acl_managers.NewServerACLManager(
		self.ConfigObj, "admin")

	self.CreateClient(self.client_id)
}

func (self *TestSuite) TestExportCollectionServerArtifact() {
	defer utils.MockTime(utils.NewMockClock(time.Unix(10, 10)))()
	defer utils.SetFlowIdForTests("F.1234")()

	// Wait for the server artifact workers to register. Otherwise the
	// scheduler sleeps until one is free, which advances the mock clock
	// and changes every timestamp in the golden file.
	scheduler_service, err := services.GetSchedulerService(self.ConfigObj)
	assert.NoError(self.T(), err)
	vtesting.WaitUntil(5*time.Second, self.T(), func() bool {
		return scheduler_service.(*scheduler.Scheduler).AvailableWorkers() > 0
	})

	manager, _ := services.GetRepositoryManager(self.ConfigObj)
	repository, err := manager.GetGlobalRepository(self.ConfigObj)
	assert.NoError(self.T(), err)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx, self.ConfigObj,
		self.acl_manager,
		repository, &flows_proto.ArtifactCollectorArgs{
			Artifacts: []string{"TestArtifact"},
			Creator:   utils.GetSuperuserName(self.ConfigObj),
			ClientId:  constants.VELOCIRAPTOR_SERVER_CLIENT_ID,
		}, utils.SyncCompleter)
	assert.NoError(self.T(), err)

	// Wait here until the collection is completed.
	vtesting.WaitUntil(time.Second*5, self.T(), func() bool {
		flow, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			constants.VELOCIRAPTOR_SERVER_CLIENT_ID, flow_id)
		assert.NoError(self.T(), err)

		return flow.Context.State == flows_proto.ArtifactCollectorContext_FINISHED
	})

	// Now create a download of this collection.
	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        ordereddict.NewDict(),
	}

	ctx := self.Ctx
	scope := manager.BuildScope(builder)

	// Now create the download export. The plugin returns a filestore
	// pathspec to the created download file.
	result := (&CreateFlowDownload{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", constants.VELOCIRAPTOR_SERVER_CLIENT_ID).
			Set("flow_id", flow_id).
			Set("wait", true).
			Set("format", "csv").
			Set("expand_sparse", false).
			Set("name", "Test"))

	// A zip file was created
	path_spec, ok := result.(*path_specs.FSPathSpec)
	assert.True(self.T(), ok)

	file_details, err := openZipFile(self.ConfigObj, scope, path_spec)
	assert.NoError(self.T(), err)

	// Make sure the collection is
	goldie.Assert(self.T(), "TestExportCollectionServerArtifact",
		json.MustMarshalIndent(file_details))
}

func (self *TestSuite) TestExportCollectionWithoutUploads() {
	defer utils.MockTime(utils.NewMockClock(time.Unix(10, 10)))()
	defer utils.SetFlowIdForTests("F.1235")()

	repository := self.LoadArtifacts(`
name: TestArtifactNoUploads
type: SERVER
sources:
- query: SELECT "Hello" AS Col FROM scope()
`)

	launcher, err := services.GetLauncher(self.ConfigObj)
	assert.NoError(self.T(), err)

	flow_id, err := launcher.ScheduleArtifactCollection(self.Ctx, self.ConfigObj,
		self.acl_manager,
		repository, &flows_proto.ArtifactCollectorArgs{
			Artifacts: []string{"TestArtifactNoUploads"},
			Creator:   utils.GetSuperuserName(self.ConfigObj),
			ClientId:  constants.VELOCIRAPTOR_SERVER_CLIENT_ID,
		}, utils.SyncCompleter)
	assert.NoError(self.T(), err)

	vtesting.WaitUntil(time.Second*5, self.T(), func() bool {
		flow, err := launcher.GetFlowDetails(
			self.Ctx, self.ConfigObj, services.GetFlowOptions{},
			constants.VELOCIRAPTOR_SERVER_CLIENT_ID, flow_id)
		assert.NoError(self.T(), err)

		return flow.Context.State == flows_proto.ArtifactCollectorContext_FINISHED
	})

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        ordereddict.NewDict(),
	}
	manager, _ := services.GetRepositoryManager(self.ConfigObj)
	scope := manager.BuildScope(builder)

	flow_path_manager := paths.NewFlowPathManager(
		constants.VELOCIRAPTOR_SERVER_CLIENT_ID, flow_id)
	file_store_factory := file_store.GetFileStore(self.ConfigObj)

	// Confirm uploads.json does not exist for this flow.
	_, err = result_sets.NewResultSetReader(
		file_store_factory, flow_path_manager.UploadMetadata())
	assert.Error(self.T(), err)

	// Calling downloadFlowToZip directly without uploads.json must succeed.
	test_zip_path := path_specs.NewFilestorePath("tmp", "no_uploads.zip")
	fd, err := file_store_factory.WriteFileWithCompletion(
		test_zip_path, utils.SyncCompleter)
	assert.NoError(self.T(), err)
	container, err := reporting.NewContainerFromWriter(
		test_zip_path.String(), self.ConfigObj, fd, "",
		reporting.DEFAULT_COMPRESSION, reporting.NO_METADATA)
	assert.NoError(self.T(), err)
	defer file_store_factory.Delete(test_zip_path)

	err = downloadFlowToZip(self.Ctx, scope, self.ConfigObj,
		reporting.ContainerFormatJson, constants.VELOCIRAPTOR_SERVER_CLIENT_ID,
		path_specs.NewFilestorePath(), flow_id, false, container)
	close_err := container.Close()
	assert.NoError(self.T(), err)
	assert.NoError(self.T(), close_err)

	// Also test deleting logs.json (missing logs and uploads).
	assert.NoError(self.T(), result_sets.DeleteResultSet(
		file_store_factory, flow_path_manager.Log()))

	// CreateFlowDownload must also produce a valid zip with results/.
	result := (&CreateFlowDownload{}).Call(self.Ctx, scope,
		ordereddict.NewDict().
			Set("client_id", constants.VELOCIRAPTOR_SERVER_CLIENT_ID).
			Set("flow_id", flow_id).
			Set("wait", true).
			Set("format", "csv").
			Set("expand_sparse", false).
			Set("name", "TestNoUploads"))

	path_spec, ok := result.(*path_specs.FSPathSpec)
	assert.True(self.T(), ok)

	file_details, err := openZipFile(self.ConfigObj, scope, path_spec)
	assert.NoError(self.T(), err)
	_, has_context := file_details.Get("collection_context.json")
	assert.True(self.T(), has_context)
	_, has_results := file_details.Get("results/TestArtifactNoUploads.json")
	assert.True(self.T(), has_results)
}

// First import a collection from a zip file to create a
// collection. Then we export the collection back into zip files to
// test the export functionality.
func (self *TestSuite) TestExportCollection1() {
	manager, _ := services.GetRepositoryManager(self.ConfigObj)

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        ordereddict.NewDict(),
	}

	ctx := self.Ctx
	scope := manager.BuildScope(builder)

	import_file_path, err := filepath.Abs("fixtures/export.zip")
	assert.NoError(self.T(), err)

	result := collector.ImportCollectionFunction{}.Call(ctx, scope,
		ordereddict.NewDict().
			// Set a fixed client id to keep it predictable
			Set("client_id", self.client_id).
			Set("hostname", "MyNewHost").
			Set("filename", import_file_path))
	context, ok := result.(*flows_proto.ArtifactCollectorContext)
	assert.True(self.T(), ok)
	assert.Equal(self.T(), uint64(11), context.TotalUploadedBytes)

	// Now create the download export. The plugin returns a filestore
	// pathspec to the created download file.
	result = (&CreateFlowDownload{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", context.ClientId).
			Set("flow_id", context.SessionId).
			Set("wait", true).
			Set("expand_sparse", false).
			Set("name", "Test"))

	// A zip file was created
	path_spec, ok := result.(*path_specs.FSPathSpec)
	assert.True(self.T(), ok)

	assert.Equal(self.T(),
		"fs:/downloads/"+self.client_id+"/F.1234/Test.zip", path_spec.String())

	// Now inspect the zip file
	file_details, err := openZipFile(self.ConfigObj, scope, path_spec)
	assert.NoError(self.T(), err)

	// Ensure the zip file contains the sparse file and index as well
	// as unsparse.
	file_content, _ := file_details.GetString(
		"uploads/data/file.txt")
	assert.Equal(self.T(), "hello world", file_content)

	file_content, _ = file_details.GetString(
		"uploads/sparse/C%3A/file.sparse.txt")
	assert.Equal(self.T(), "This bit", file_content)

	// Make sure we have an index file
	_, pres := file_details.Get("uploads/sparse/C%3A/file.sparse.txt.idx")
	assert.True(self.T(), pres)

	// Now create the download export with sparse files expanded.
	result = (&CreateFlowDownload{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", context.ClientId).
			Set("flow_id", context.SessionId).
			Set("wait", true).
			Set("expand_sparse", true).
			Set("name", "TestExpanded"))

	// A zip file was created
	path_spec, ok = result.(*path_specs.FSPathSpec)
	assert.True(self.T(), ok)

	assert.Equal(self.T(),
		"fs:/downloads/"+self.client_id+"/F.1234/TestExpanded.zip", path_spec.String())

	// Now inspect the zip file
	file_details, err = openZipFile(self.ConfigObj, scope, path_spec)
	assert.NoError(self.T(), err)

	file_content, _ = file_details.GetString(
		"uploads/sparse/C%3A/file.sparse.txt")
	// File should have a zero padded region between 5 and 10 bytes
	assert.Equal(self.T(), "This \x00\x00\x00\x00\x00bit", file_content)

	// No idx file is emitted because we expanded all files.
	_, pres = file_details.Get("uploads/sparse/C%3A/file.sparse.txt.idx")
	assert.True(self.T(), !pres)

	uploads_json, pres := file_details.Get("uploads.json")
	assert.True(self.T(), pres)

	goldie.Assert(self.T(), "TestExportCollectionUploads",
		json.MustMarshalIndent(uploads_json))
}

func (self *TestSuite) TestExportCollectionWithPassword() {
	manager, _ := services.GetRepositoryManager(self.ConfigObj)

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        ordereddict.NewDict(),
	}

	ctx := self.Ctx
	scope := manager.BuildScope(builder)

	import_file_path, err := filepath.Abs("fixtures/export.zip")
	assert.NoError(self.T(), err)

	result := collector.ImportCollectionFunction{}.Call(ctx, scope,
		ordereddict.NewDict().
			// Set a fixed client id to keep it predictable
			Set("client_id", self.client_id).
			Set("hostname", "MyNewHost").
			Set("filename", import_file_path))
	context, ok := result.(*flows_proto.ArtifactCollectorContext)
	assert.True(self.T(), ok)
	assert.Equal(self.T(), uint64(11), context.TotalUploadedBytes)

	// Now create the download export. The plugin returns a filestore
	// pathspec to the created download file.
	result = (&CreateFlowDownload{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", context.ClientId).
			Set("flow_id", context.SessionId).
			Set("wait", true).
			Set("password", "password").
			Set("expand_sparse", false).
			Set("name", "Test"))

	// A zip file was created
	path_spec, ok := result.(*path_specs.FSPathSpec)
	assert.True(self.T(), ok)

	assert.Equal(self.T(),
		"fs:/downloads/"+self.client_id+"/F.1234/Test.zip", path_spec.String())

	// Now inspect the zip file
	_, err = openZipFile(self.ConfigObj, scope, path_spec)
	assert.Error(self.T(), err)
	assert.ErrorContains(self.T(), err, "zip: invalid password")
}

func (self *TestSuite) TestExportHunt() {
	closer := utils.MockTime(utils.NewMockClock(time.Unix(10, 10)))
	defer closer()

	// Operate on a different client
	self.client_id = "C.1235"

	manager, _ := services.GetRepositoryManager(self.ConfigObj)

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: self.acl_manager,
		Logger:     logging.NewPlainLogger(self.ConfigObj, &logging.FrontendComponent),
		Env:        ordereddict.NewDict(),
	}

	ctx := context.Background()
	scope := manager.BuildScope(builder)

	import_file_path, err := filepath.Abs("fixtures/export.zip")
	assert.NoError(self.T(), err)

	// Create a new client
	result := (&clients.NewClientFunction{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", self.client_id).
			Set("hostname", "TestClient"))

	client_info := result.(*ordereddict.Dict)
	client_id, _ := client_info.Get("client_id")
	assert.Equal(self.T(), self.client_id, client_id)

	result = collector.ImportCollectionFunction{}.Call(ctx, scope,
		ordereddict.NewDict().
			// Set a fixed client id to keep it predictable
			Set("client_id", self.client_id).
			Set("hostname", "MyNewHost").
			Set("filename", import_file_path))
	context, ok := result.(*flows_proto.ArtifactCollectorContext)
	assert.True(self.T(), ok)
	assert.Equal(self.T(), uint64(11), context.TotalUploadedBytes)

	flow_id := context.SessionId

	hunt_dispatcher.SetHuntIdForTests("H.123")

	// Create a hunt and add the flow to it.
	result = (&hunts.ScheduleHuntFunction{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("artifacts", "Custom.TestArtifactUpload").
			Set("pause", true))

	hunt_id, pres := result.(*ordereddict.Dict).GetString("HuntId")
	assert.True(self.T(), pres && hunt_id != "")

	// Now add the collection to the hunt.
	result = (&hunts.AddToHuntFunction{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("client_id", self.client_id).
			Set("hunt_id", hunt_id).
			Set("flow_id", flow_id))

	assert.Equal(self.T(), self.client_id, result.(string))

	disp, err := services.GetHuntDispatcher(self.ConfigObj)
	assert.NoError(self.T(), err)

	// Wait some time for the hunt to be added.
	vtesting.WaitUntil(time.Second*5, self.T(), func() bool {
		_, total_rows, _ := disp.GetFlows(
			ctx, self.ConfigObj,
			services.FlowSearchOptions{BasicInformation: true}, scope,
			hunt_id, 0)
		return total_rows == 1
	})

	err = disp.Refresh(ctx, self.ConfigObj, hunt_dispatcher.FORCE_REFRESH)
	assert.NoError(self.T(), err)

	err = datastore.FlushDatastore(self.ConfigObj)
	assert.NoError(self.T(), err)

	time.Sleep(500 * time.Millisecond)

	// Now create a hunt download export.
	result = (&CreateHuntDownload{}).Call(ctx, scope,
		ordereddict.NewDict().
			Set("hunt_id", hunt_id).
			Set("base", "HuntExport").
			// Test the CSV production
			Set("format", "csv").
			Set("wait", true))

	download_pathspec := result.(*path_specs.FSPathSpec)
	assert.Equal(self.T(), "/downloads/hunts/H.123/HuntExportH.123.zip",
		download_pathspec.AsClientPath())

	// Now inspect the zip file
	file_details, err := openZipFile(self.ConfigObj, scope, download_pathspec)
	assert.NoError(self.T(), err)

	goldie.Assert(self.T(), "TestExportHunt",
		json.MustMarshalIndent(file_details))
}

func TestDownloadsPlugin(t *testing.T) {
	suite.Run(t, &TestSuite{
		client_id: "C.1234",
	})
}

// Read the entire zip file for inspection.
func openZipFile(
	config_obj *config_proto.Config,
	scope vfilter.Scope,
	src api.FSPathSpec) (*ordereddict.Dict, error) {
	file_store_factory := file_store.GetFileStore(config_obj)

	// When we exit from here we make sure to remove this file to
	// cleanup
	defer file_store_factory.Delete(src)

	reader, err := file_store_factory.ReadFile(src)
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	file_info, err := reader.Stat()
	if err != nil {
		return nil, err
	}

	result := ordereddict.NewDict()

	r, err := zip.NewReader(utils.MakeReaderAtter(reader), file_info.Size())
	if err != nil {
		return nil, err
	}

	// Sort files for comparison stability.
	sort.Slice(r.File, func(i, j int) bool {
		return r.File[i].Name < r.File[j].Name
	})

	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		serialized, err := ioutil.ReadAll(rc)
		if err != nil {
			return nil, err
		}

		if strings.HasSuffix(f.Name, "csv") {
			result.Set(f.Name, strings.Split(string(serialized), "\n"))
			continue
		}

		// Either JSON array or JSONL
		rows, err := utils.ParseJsonToDicts(serialized)
		if err == nil {
			result.Set(f.Name, rows)
			continue
		}

		if serialized[0] == '{' {
			item, err := utils.ParseJsonToObject(serialized)
			if err == nil {
				result.Set(f.Name, item)
			}
			continue
		}

		result.Set(f.Name, string(serialized))
	}

	return result, nil
}
