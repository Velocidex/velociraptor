package acl_manager

import (
	"testing"

	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

func TestParseACLProto(t *testing.T) {
	in := &api_proto.UserRoles{
		Roles:       []string{"investigator", "reader"},
		Permissions: []string{"LABEL_CLIENTS"},
	}
	out := ParseACLProto(in)
	goldie.Assert(t, "TestParseACLProto", json.MustMarshalIndent(out))
}
