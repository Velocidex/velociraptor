package api

import (
	"runtime/debug"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/logging"
)

func panicHandler(
	config_obj *config_proto.Config) func(p any) (err error) {

	return func(p any) (err error) {
		logger := logging.GetLogger(config_obj, &logging.FrontendComponent)
		logger.Error("recovered from gRPC panic: %v %v", p, string(debug.Stack()))
		return status.Errorf(codes.Internal, "internal server error")
	}
}
