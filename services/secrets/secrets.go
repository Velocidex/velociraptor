package secrets

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/Velocidex/ttlcache/v2"
	"google.golang.org/protobuf/proto"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/datastore"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/utils/yaml"
	"www.velocidex.com/golang/vfilter"
)

type SecretDefinition struct {
	*api_proto.SecretDefinition

	verifierLambda *vfilter.Lambda
}

func (self *SecretDefinition) Clone() *SecretDefinition {
	return &SecretDefinition{
		SecretDefinition: proto.Clone(self.SecretDefinition).(*api_proto.SecretDefinition),
		verifierLambda:   self.verifierLambda,
	}
}

func NewSecretDefinition(definition *api_proto.SecretDefinition) (
	*SecretDefinition, error) {

	// an empty verifier means all secret formats are accepted.
	verifier := definition.Verifier
	if verifier == "" {
		verifier = "x=>TRUE"
	}

	lambda, err := vfilter.ParseLambda(verifier)
	if err != nil {
		return nil, fmt.Errorf("Invalid verifier lambda: %w", err)
	}

	return &SecretDefinition{
		SecretDefinition: definition,
		verifierLambda:   lambda,
	}, nil
}

func SecretLRUKey(type_name, name string) string {
	return type_name + "/" + name
}

func NewSecret(type_name, name string,
	secret *ordereddict.Dict) *services.Secret {
	result := &services.Secret{
		Secret: &api_proto.Secret{
			Name:     name,
			TypeName: type_name,
			Secret:   make(map[string]string),
		},
		Data: secret,
	}

	for _, i := range secret.Items() {
		v_str, ok := i.Value.(string)
		if ok {
			result.Secret.Secret[i.Key] = v_str
		}
	}

	return result
}

type SecretsService struct {
	mu sync.Mutex

	// These are fixed and initialized in initialize.go
	definitions map[string]*SecretDefinition
	secrets_lru *ttlcache.Cache

	config_obj *config_proto.Config

	// A reference to the root org's secret manager for delegation.
	parent *SecretsService
}

func (self *SecretsService) getSecretDefinition(
	ctx context.Context, type_name string) (*SecretDefinition, error) {
	definition, pres := self.definitions[type_name]
	if !pres {
		return nil, fmt.Errorf("SecretDefinition %v not found: %w",
			type_name, utils.NotFoundError)
	}

	return definition, nil
}

func (self *SecretsService) getSecret(
	ctx context.Context, type_name, secret_name string,
	requesting_org string) (*services.Secret, error) {

	result, err := self.loadSecret(ctx, type_name, secret_name)
	if err != nil {
		return nil, err
	}

	// This is a cross org request - check if it is allowed
	if requesting_org != self.config_obj.OrgId &&
		!result.VisibleToAllOrgs &&
		!utils.InString(result.Orgs, requesting_org) {
		return nil, utils.Wrap(utils.PermissionDenied,
			"Secret %v not allowed to be accessed from org %v",
			secret_name, requesting_org)
	}

	// Give up an immutable copy of the secret
	return result, nil
}

func (self *SecretsService) loadSecret(
	ctx context.Context, type_name, secret_name string) (
	*services.Secret, error) {
	secret, err := self.secrets_lru.Get(SecretLRUKey(type_name, secret_name))
	if err == nil && secret != nil {
		sec, ok := secret.(*services.Secret)
		if ok {
			copy := &services.Secret{
				Data:   sec.Data.Copy(),
				Secret: proto.Clone(sec.Secret).(*api_proto.Secret),
			}
			return copy, nil
		}
	}

	db, err := datastore.GetDB(self.config_obj)
	if err != nil {
		return nil, err
	}

	secret_path_manager := paths.SecretsPathManager{}
	secret_proto := &api_proto.Secret{}
	err = db.GetSubject(self.config_obj,
		secret_path_manager.Secret(type_name, secret_name),
		secret_proto)

	// If we don't have the secret ourselves, but we have a delegate
	// manager, we can call them to try and resolve the secret.
	if self.parent != nil && utils.IsNotFound(err) {
		return self.parent.getSecret(ctx, type_name, secret_name, self.config_obj.OrgId)
	}

	if err != nil {
		return nil, utils.Wrap(err, "Secret Not Found")
	}

	result, err := NewSecretFromProto(ctx, self.config_obj, secret_proto)
	if err != nil {
		return nil, err
	}

	// Add to the lru
	self.secrets_lru.Set(SecretLRUKey(type_name, secret_name), result)

	copy := &services.Secret{
		Data:   result.Data.Copy(),
		Secret: proto.Clone(result.Secret).(*api_proto.Secret),
	}
	return copy, nil
}

func (self *SecretsService) AddSecret(ctx context.Context,
	scope vfilter.Scope,
	type_name, secret_name string,
	secret *ordereddict.Dict,
	principal string) error {

	secrets_definition, err := self.getSecretDefinition(ctx, type_name)
	if err != nil {
		return err
	}

	// Make sure no extra fields are specified - just drop them on the
	// floor if they are.
	for _, k := range secret.Keys() {
		if !utils.InString(secrets_definition.Fields, k) {
			secret.Delete(k)
		}
	}

	// Ensure all the fields in the template are defined.
	for _, field := range secrets_definition.Fields {
		_, pres := secret.Get(field)
		if !pres {
			secret.Set(field, "")
		}
	}

	// Check that yaml fields are valid yaml.
	for _, yaml_field := range secrets_definition.YamlFields {
		tmp := make(map[string]string)
		field_val, pres := secret.GetString(yaml_field)
		if pres {
			err := yaml.Unmarshal([]byte(field_val), &tmp)
			if err != nil {
				return fmt.Errorf("Unable to verify secret for type %v: "+
					"While verifying %v: %w", type_name, yaml_field, err)
			}
		}
	}

	// Verify the secret using the verifier
	if !scope.Bool(secrets_definition.verifierLambda.Reduce(
		ctx, scope, []vfilter.Any{secret})) {
		return fmt.Errorf("Unable to verify secret for type %v", type_name)
	}

	secret_record := NewSecret(type_name, secret_name, secret)
	err = self.setSecret(ctx, secret_record)
	if err != nil {
		return err
	}

	return services.LogAudit(ctx, self.config_obj, principal, "Secret Added",
		ordereddict.NewDict().
			Set("Name", secret_record.Name).
			Set("Type", type_name))
}

// Store the secret in datastore
func (self *SecretsService) setSecret(
	ctx context.Context, secret_record *services.Secret) error {

	db, err := datastore.GetDB(self.config_obj)
	if err != nil {
		return err
	}

	stored_secret, err := PrepareForStorage(
		ctx, self.config_obj, secret_record)
	if err != nil {
		return err
	}

	secret_path_manager := paths.SecretsPathManager{}
	err = db.SetSubject(self.config_obj,
		secret_path_manager.Secret(
			secret_record.TypeName, secret_record.Name),
		stored_secret)

	if err != nil {
		return err
	}

	return self.secrets_lru.Set(
		SecretLRUKey(secret_record.TypeName, secret_record.Name),
		secret_record)
}

func (self *SecretsService) GetSecretDefinitions(
	ctx context.Context) (result []*api_proto.SecretDefinition) {
	self.mu.Lock()
	defer self.mu.Unlock()

	db, err := datastore.GetDB(self.config_obj)
	if err != nil {
		return nil
	}

	parent_definitions := make(map[string]*api_proto.SecretDefinition)

	// Merge the root secrets if needed.
	if self.parent != nil {
		for _, def := range self.parent.GetSecretDefinitions(ctx) {
			parent_definitions[def.TypeName] = def
		}
	}

	for _, v := range self.definitions {
		def := proto.Clone(v.SecretDefinition).(*api_proto.SecretDefinition)
		result = append(result, def)

		path_manager := paths.SecretsPathManager{}
		children, err := db.ListChildren(self.config_obj,
			path_manager.SecretsDefinitionDir(v.TypeName))
		if err == nil {
			for _, c := range children {
				def.SecretNames = append(def.SecretNames, c.Base())
			}
		}
	}

	// Add any secret names defined by the parent.
	for _, def := range result {
		parent_def, pres := parent_definitions[def.TypeName]
		if !pres {
			continue
		}

		for _, parent_secret_name := range parent_def.SecretNames {
			md, err := self.parent.GetSecretMetadata(ctx,
				parent_def.TypeName, parent_secret_name)
			if err != nil {
				continue
			}

			if !md.VisibleToAllOrgs &&
				!utils.InString(md.Orgs, self.config_obj.OrgId) {
				continue
			}

			if !utils.InString(def.SecretNames, parent_secret_name) {
				def.SecretNames = append(def.SecretNames, parent_secret_name)
			}
		}

		sort.Strings(def.SecretNames)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].TypeName < result[j].TypeName
	})

	return result
}

func (self *SecretsService) deleteSecret(
	ctx context.Context, type_name, secret_name string) error {
	db, err := datastore.GetDB(self.config_obj)
	if err != nil {
		return err
	}

	_ = self.secrets_lru.Remove(SecretLRUKey(type_name, secret_name))

	secret_path_manager := paths.SecretsPathManager{}
	return db.DeleteSubject(self.config_obj,
		secret_path_manager.Secret(type_name, secret_name))
}

func (self *SecretsService) ModifySecret(ctx context.Context,
	request *api_proto.ModifySecretRequest,
	principal string) error {

	if request.Delete {
		err := self.deleteSecret(ctx, request.TypeName, request.Name)
		if err != nil {
			return err
		}
		return services.LogAudit(ctx, self.config_obj, principal, "Secret Deleted",
			ordereddict.NewDict().
				Set("Name", request.Name))
	}

	secret_record, err := self.getSecret(ctx,
		request.TypeName, request.Name, self.config_obj.OrgId)
	if err != nil {
		return err
	}

	users := ordereddict.NewDict()
	for _, user := range secret_record.Users {
		users.Set(user, 1)
	}

	for _, user := range request.RemoveUsers {
		users.Delete(user)
	}

	for _, user := range request.AddUsers {
		users.Set(user, 1)
	}

	secret_record.Users = users.Keys()

	// Only allow orgs to be set by the root org - since secrets are
	// inherited from the root org, the root org admin is the only one
	// allowed to share them with the different orgs.
	if utils.IsRootOrg(self.config_obj.OrgId) {
		orgs := ordereddict.NewDict()
		for _, org := range secret_record.Orgs {
			orgs.Set(org, 1)
		}

		for _, org := range request.RemoveOrgs {
			orgs.Delete(org)
		}

		for _, org := range request.AddOrgs {
			orgs.Set(org, 1)
		}
		secret_record.Orgs = orgs.Keys()
		secret_record.VisibleToAllOrgs = request.VisibleToAllOrgs

	} else {
		secret_record.Orgs = nil
		secret_record.VisibleToAllOrgs = false
	}

	err = self.setSecret(ctx, secret_record)
	if err != nil {
		return err
	}
	return services.LogAudit(ctx, self.config_obj, principal, "Secret Modified",
		ordereddict.NewDict().
			Set("Name", request.Name).
			Set("Modification", request))

}

func (self *SecretsService) GetSecret(ctx context.Context,
	principal, type_name, secret_name string) (*services.Secret, error) {

	secret_record, err := self.getSecret(ctx,
		type_name, secret_name, self.config_obj.OrgId)
	if err != nil {
		return nil, err
	}

	for _, u := range secret_record.Users {
		if u == principal {
			return secret_record, nil
		}
	}

	return nil, fmt.Errorf("Permission Denied accessing secret %v", secret_name)
}

// Returns a redacted version of the secret.
func (self *SecretsService) GetSecretMetadata(ctx context.Context,
	type_name, secret_name string) (*services.Secret, error) {

	secret_record, err := self.getSecret(ctx,
		type_name, secret_name, self.config_obj.OrgId)
	if err != nil {
		return nil, err
	}

	// For non root orgs hide the other orgs that this secret may be
	// shared with.
	if !utils.IsRootOrg(self.config_obj.OrgId) {
		secret_record.Orgs = nil
	}

	return &services.Secret{
		Secret: &api_proto.Secret{
			TypeName: secret_record.TypeName,
			Name:     secret_record.Name,

			// Do not return any actual secrets
			Secret:           nil,
			Users:            secret_record.Users,
			Orgs:             secret_record.Orgs,
			VisibleToAllOrgs: secret_record.VisibleToAllOrgs,
		}}, nil
}

func NewSecretsService(
	ctx context.Context,
	wg *sync.WaitGroup,
	config_obj *config_proto.Config) (services.SecretsService, error) {

	result := &SecretsService{
		definitions: buildInitialSecretDefinitions(),
		secrets_lru: ttlcache.NewCache(),
		config_obj:  config_obj,
	}

	// For child orgs, set the parent to be the root org secrets
	// manager.
	if !utils.IsRootOrg(config_obj.OrgId) {
		org_manager, err := services.GetOrgManager()
		if err != nil {
			return nil, err
		}

		root_config_obj, err := org_manager.GetOrgConfig(services.ROOT_ORG_ID)
		if err != nil {
			return nil, err
		}

		root_secrets_manager, err := services.GetSecretsService(root_config_obj)
		if err != nil {
			return nil, err
		}

		// We need to make private calls to the root secrets manager
		// so we can get the full secret details.
		private_manager, ok := root_secrets_manager.(*SecretsService)
		if ok {
			result.parent = private_manager
		}
	}

	result.secrets_lru.SetCacheSizeLimit(100)
	_ = result.secrets_lru.SetTTL(time.Minute)
	result.secrets_lru.SkipTTLExtensionOnHit(true)

	go func() {
		<-ctx.Done()
		result.secrets_lru.Close()
	}()

	return result, nil
}
