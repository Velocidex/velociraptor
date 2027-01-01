package acl_manager

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"www.velocidex.com/golang/velociraptor/acls"
	acl_proto "www.velocidex.com/golang/velociraptor/acls/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/grpc_client"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
)

type RemoteACLManager struct {
	mu sync.Mutex

	// Cache the effective policy for each principal in this org for 60 sec.
	ctx        context.Context
	cache      map[string]*_CachedACLObject
	config_obj *config_proto.Config
	org_record *api_proto.OrgRecord

	refresh_duration time.Duration
}

func NewRemoteACLManager(
	ctx context.Context,
	org_record *api_proto.OrgRecord,
	config_obj *config_proto.Config) (services.ACLManager, error) {
	refresh_duration := time.Duration(300 * time.Second)
	if config_obj.Defaults != nil &&
		config_obj.Defaults.AclLruTimeoutSec > 0 {
		refresh_duration = time.Duration(
			config_obj.Defaults.AclLruTimeoutSec) * time.Second
	}

	self := &RemoteACLManager{
		ctx:              ctx,
		config_obj:       config_obj,
		org_record:       org_record,
		cache:            make(map[string]*_CachedACLObject),
		refresh_duration: refresh_duration,
	}

	return self, nil
}

// GetEffectivePolicy expands any roles in the policy object to
// produce a simple object.
func (self *RemoteACLManager) GetEffectivePolicy(
	config_obj *config_proto.Config,
	principal string) (*acl_proto.ApiClientACL, error) {

	// The server identity is special - it means the user is an admin.
	if utils.IsSuperuser(config_obj, principal) {
		return &acl_proto.ApiClientACL{SuperUser: true}, nil
	}

	policy, err := self.GetPolicy(config_obj, principal)
	if err != nil {
		return nil, err
	}

	err = acls.GetRolePermissions(config_obj, policy.Roles, policy)
	if err != nil {
		return nil, err
	}

	return policy, nil
}

func (self *RemoteACLManager) GetPolicy(
	config_obj *config_proto.Config,
	principal string) (*acl_proto.ApiClientACL, error) {

	self.mu.Lock()
	defer self.mu.Unlock()

	now := utils.GetTime().Now()
	lower_user_name := utils.ToLower(principal)
	cache, pres := self.cache[lower_user_name]
	if pres && cache.timestamp.Add(self.refresh_duration).After(now) {
		return proto.Clone(cache.policy).(*acl_proto.ApiClientACL), nil
	}

	// Make an API call to the remote org to fill the cache with the
	api_client, closer, err := grpc_client.Factory.GetAPIClientForOrgRedirect(
		self.ctx, self.config_obj)
	if err != nil {
		return nil, err
	}
	defer closer()

	// Impersonate this call from the principal. It will only work if
	// the principal already has permission on the remote server.
	new_md := metadata.New(map[string]string{
		constants.GRPC_MD_USER:   principal,
		constants.GRPC_MD_ORG_ID: self.org_record.RedirectedOrgId,
	})

	call_ctx := metadata.NewOutgoingContext(self.ctx, new_md)

	// Find out the user's policy in the remote org and cache it locally for a bit.
	resp, err := api_client.GetUserRoles(call_ctx, &api_proto.UserRequest{
		Name: principal,
		Org:  self.org_record.RedirectedOrgId,
	})
	if err != nil {
		return nil, err
	}

	acl_obj := ParseACLProto(resp)
	self.cache[lower_user_name] = &_CachedACLObject{
		policy:    acl_obj,
		username:  principal,
		timestamp: utils.GetTime().Now(),
	}

	// Return a copy to keep the cache pristine
	return proto.Clone(acl_obj).(*acl_proto.ApiClientACL), nil
}

// This ACL manager is read only.
func (self *RemoteACLManager) SetPolicy(
	config_obj *config_proto.Config,
	principal, username string, acl_obj *acl_proto.ApiClientACL) error {

	self.mu.Lock()
	defer self.mu.Unlock()

	lower_user_name := utils.ToLower(username)
	delete(self.cache, lower_user_name)

	// Find out the user's policy in the remote org and cache it locally for a bit.
	api_client, closer, err := grpc_client.Factory.GetAPIClientForOrgRedirect(
		self.ctx, self.config_obj)
	if err != nil {
		return err
	}
	defer closer()

	// Impersonate this call from the principal. It will only work if
	// the principal already has permission on the remote server.
	new_md := metadata.New(map[string]string{
		constants.GRPC_MD_USER:   principal,
		constants.GRPC_MD_ORG_ID: self.org_record.RedirectedOrgId,
	})
	call_ctx := metadata.NewOutgoingContext(self.ctx, new_md)

	_, err = api_client.SetUserRoles(call_ctx, &api_proto.UserRoles{
		Name:        username,
		Org:         self.org_record.RedirectedOrgId,
		Roles:       acl_obj.Roles,
		Permissions: acls.DescribePermissions(acl_obj),
	})
	return err
}

func (self *RemoteACLManager) CheckAccess(
	config_obj *config_proto.Config,
	principal string,
	permissions ...acls.ACL_PERMISSION) (bool, error) {

	acl_obj, err := self.GetEffectivePolicy(config_obj, principal)
	if err != nil {
		// A missing ACL means no privs
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}

	for _, permission := range permissions {
		ok, err := services.CheckAccessWithToken(acl_obj, permission)
		if !ok || err != nil {
			return ok, err
		}
	}

	return true, nil
}

// This is a read only ACL Manager
func (self *RemoteACLManager) GrantRoles(
	config_obj *config_proto.Config,
	principal, username string,
	roles []string) error {
	return utils.NotImplementedError
}

func ParseACLProto(in *api_proto.UserRoles) *acl_proto.ApiClientACL {
	res := &acl_proto.ApiClientACL{
		Roles: in.Roles,
	}

	value := reflect.Indirect(reflect.ValueOf(res))
	value_type := value.Type()
	for i := 0; i < value_type.NumField(); i++ {
		field := value_type.Field(i)
		if !field.IsExported() {
			continue
		}

		if field.Type.Kind() != reflect.Bool {
			continue
		}

		field_name := strings.ToUpper(strings.Split(field.Tag.Get("json"), ",")[0])
		if utils.InString(in.Permissions, field_name) {
			old_value := value.FieldByName(field.Name)
			old_value.SetBool(true)
		}
	}

	return res
}
