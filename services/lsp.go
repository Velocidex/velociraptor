package services

import (
	"context"

	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
)

func GetLSPServer(config_obj *config_proto.Config) (LSPServer, error) {
	org_manager, err := GetOrgManager()
	if err != nil {
		return nil, err
	}

	return org_manager.Services(config_obj.OrgId).LSPServer()
}

type LSPServer interface {
	// LSP dispatches a language server operation on behalf of the
	// authenticated principal. The principal scopes the server side
	// document store so one API user can not see or modify another
	// user's open documents.
	LSP(ctx context.Context, principal string,
		in *api_proto.LSPRequest) (*api_proto.LSPResponse, error)
}
