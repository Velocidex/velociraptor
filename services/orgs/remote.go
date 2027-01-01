package orgs

import (
	"context"
	"sync"

	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/acl_manager"
	"www.velocidex.com/golang/velociraptor/utils"
)

// The remote service container is used for remote orgs.
type RemoteServiceContainer struct {
	ctx        context.Context
	config_obj *config_proto.Config
	org_record *api_proto.OrgRecord

	mu          sync.Mutex
	acl_manager services.ACLManager
}

func (self *RemoteServiceContainer) FrontendManager() (services.FrontendManager, error) {
	return nil, utils.NotImplementedError
}

func (self *RemoteServiceContainer) Journal() (services.JournalService, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) ClientInfoManager() (services.ClientInfoManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Indexer() (services.Indexer, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) BroadcastService() (services.BroadcastService, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Inventory() (services.Inventory, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) VFSService() (services.VFSService, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Labeler() (services.Labeler, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) RepositoryManager() (services.RepositoryManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) HuntDispatcher() (services.IHuntDispatcher, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Launcher() (services.Launcher, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) NotebookManager() (services.NotebookManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) ClientEventManager() (services.ClientEventTable, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) ServerEventManager() (services.ServerEventManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) ServerArtifactRunner() (services.ServerArtifactRunner, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Notifier() (services.Notifier, error) {
	return nil, utils.NotImplementedError
}

func (self *RemoteServiceContainer) ACLManager() (services.ACLManager, error) {
	self.mu.Lock()
	defer self.mu.Unlock()

	if self.acl_manager == nil {
		res, err := acl_manager.NewRemoteACLManager(
			self.ctx, self.org_record, self.config_obj)
		if err != nil {
			return nil, err
		}
		self.acl_manager = res
	}

	return self.acl_manager, nil
}
func (self *RemoteServiceContainer) AuditManager() (services.AuditManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) Scheduler() (services.Scheduler, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) SecretsService() (services.SecretsService, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) BackupService() (services.BackupService, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) ExportManager() (services.ExportManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) DocManager() (services.DocManager, error) {
	return nil, utils.NotImplementedError
}
func (self *RemoteServiceContainer) LSPServer() (services.LSPServer, error) {
	return nil, utils.NotImplementedError
}
