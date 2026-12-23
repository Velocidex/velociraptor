package acl_managers

import (
	"fmt"
	"sync"

	"www.velocidex.com/golang/velociraptor/acls"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
)

var (
	lockedDownError = fmt.Errorf("%w: Server locked down", acls.PermissionDenied)
)

// ServerACLManager is used when running server side VQL to control
// ACLs on various VQL plugins.
type ServerACLManager struct {
	principal string

	// The original identity. If the identify was switched using the
	// query() plugin, we retain the original principal for some
	// further ACL decisions.
	original_principal string

	// Cache principal's token for each org_id
	mu         sync.Mutex
	config_obj *config_proto.Config
	TokenCache map[string]*acl_proto.ApiClientACL
}

func (self *ServerACLManager) GetPrincipal() string {
	return self.principal
}

func (self *ServerACLManager) GetOriginalPrincipal() string {
	return self.original_principal
}

// Check against the lockdown token if available. If there is no
// lockdown token (i.e. we are not in lockdown mode) we allow this
// request and further checks are performed.
func (self *ServerACLManager) handleLockdown(
	permissions []acls.ACL_PERMISSION) (bool, error) {
	// Not in lockdown mode, permit access
	lockdown_token := acls.LockdownToken()

	if lockdown_token == nil {
		return true, nil
	}

	// If any of the permissions are denied by the lockdown token then
	// block access.
	for _, perm := range permissions {
		// Lockdown permissions subtract from user permission so if
		// the lockdown token has a permission, this means reject the
		// operation.
		ok, err := services.CheckAccessWithToken(lockdown_token, perm)
		if err == nil && ok {
			return false, lockedDownError
		}
	}

	// If we get here all permissions are allowed.
	return true, nil
}

// Token must have *ALL* the specified permissions.
func (self *ServerACLManager) CheckAccess(
	permissions ...acls.ACL_PERMISSION) (bool, error) {

	// Check against the lockdown token and immediately reject
	// permission
	allowed, err := self.handleLockdown(permissions)
	if err != nil || !allowed {
		return false, err
	}

	self.mu.Lock()
	config_obj := self.config_obj
	org_id := self.config_obj.OrgId
	self.mu.Unlock()

	// If the principal is the super user we allow them everything.
	if utils.IsSuperuser(config_obj, self.original_principal) {
		return true, nil
	}

	// Check access against the policy
	policy, err := self.GetPolicyInOrg(org_id)
	if err != nil {
		// If policy is missing then permission denied.
		return false, acls.PermissionDenied
	}

	for _, permission := range permissions {
		// The ORG_ADMIN permission is only meaningful when evaluated
		// against the root org. It can not be transferred via
		// impersonation.
		if permission == acls.ORG_ADMIN {
			org_manager, err := services.GetOrgManager()
			if err != nil {
				return false, err
			}

			root_config_obj, err := org_manager.GetOrgConfig(services.ROOT_ORG_ID)
			if err != nil {
				return false, err
			}

			root_policy, err := services.GetEffectivePolicy(
				root_config_obj, self.original_principal)
			if err != nil {
				return false, acls.PermissionDenied
			}

			ok, err := services.CheckAccessWithToken(root_policy, acls.ORG_ADMIN)
			if !ok || err != nil {
				return false, acls.PermissionDenied
			}
			continue
		}

		// Other permissions are checked against the calling org.
		ok, err := services.CheckAccessWithToken(policy, permission)
		if !ok || err != nil {
			return false, acls.PermissionDenied
		}
	}

	return true, nil
}

func (self *ServerACLManager) GetPolicyInOrg(org_id string) (*acl_proto.ApiClientACL, error) {
	self.mu.Lock()
	policy, pres := self.TokenCache[org_id]
	self.mu.Unlock()
	if pres && policy != nil {
		return policy, nil
	}

	org_manager, err := services.GetOrgManager()
	if err != nil {
		return nil, err
	}

	org_config_obj, err := org_manager.GetOrgConfig(org_id)
	if err != nil {
		return nil, err
	}

	policy, err = services.GetEffectivePolicy(org_config_obj, self.principal)
	if err != nil {
		return nil, err
	}

	self.mu.Lock()
	self.TokenCache[org_id] = policy
	self.mu.Unlock()

	return policy, nil
}

func (self *ServerACLManager) CheckAccessInOrg(
	org_id string, permissions ...acls.ACL_PERMISSION) (bool, error) {
	policy, err := self.GetPolicyInOrg(org_id)
	if err != nil {
		return false, err
	}
	for _, permission := range permissions {
		// ORG_ADMIN is only meaningful in the root org.
		if permission == acls.ORG_ADMIN {
			policy, err = self.GetPolicyInOrg(services.ROOT_ORG_ID)
			if err != nil {
				return false, err
			}

			ok, err := services.CheckAccessWithToken(policy, acls.ORG_ADMIN)
			if !ok || err != nil {
				return ok, err
			}
			continue
		}
		ok, err := services.CheckAccessWithToken(policy, permission)
		if !ok || err != nil {
			return ok, err
		}
	}

	return true, nil
}

func (self *ServerACLManager) CheckAccessWithArgs(
	permission acls.ACL_PERMISSION, args ...string) (bool, error) {

	self.mu.Lock()
	org_id := self.config_obj.OrgId
	self.mu.Unlock()

	policy, err := self.GetPolicyInOrg(org_id)
	if err != nil {
		return false, err
	}

	return services.CheckAccessWithToken(policy, permission, args...)
}

func NewServerACLManager(
	config_obj *config_proto.Config,
	principal string) vql_subsystem.ACLManager {
	return &ServerACLManager{
		principal:          principal,
		original_principal: principal,
		config_obj:         config_obj,
		TokenCache:         make(map[string]*acl_proto.ApiClientACL),
	}
}

func NewDelegatedServerACLManager(
	config_obj *config_proto.Config,
	original_principal, principal string) vql_subsystem.ACLManager {
	return &ServerACLManager{
		principal:          principal,
		original_principal: original_principal,
		config_obj:         config_obj,
		TokenCache:         make(map[string]*acl_proto.ApiClientACL),
	}
}
