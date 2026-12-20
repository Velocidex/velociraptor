package startup

import (
	"context"

	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/executor/throttler"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/services/orgs"
	"www.velocidex.com/golang/velociraptor/utils/tempfile"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/parsers/journald"
)

// Start minimal services for tools.
func StartToolServices(
	ctx context.Context,
	config_obj *config_proto.Config) (*services.Service, error) {

	if config_obj.Services == nil {
		config_obj.Services = services.GenericToolServices()
	}

	scope := vql_subsystem.MakeScope()
	scope.SetLogger(logging.NewPlainLogger(config_obj, &logging.ToolComponent))
	tempfile.SetTempfile(config_obj)

	vql_subsystem.InstallUnimplemented(scope)
	journald.StartGlobalJournaldService(ctx, config_obj)

	sm := services.NewServiceManager(ctx, config_obj)

	err := MaybeEnforceAllowLists(config_obj)
	if err != nil {
		sm.Close()
		return nil, err
	}

	// Start throttling service
	err = sm.Start(throttler.StartStatsCollectorService)
	if err != nil {
		sm.Close()
		return nil, err
	}

	_, err = orgs.NewOrgManager(sm.Ctx, sm.Wg, config_obj)
	if err != nil {
		sm.Close()
		return nil, err
	}

	return sm, nil
}
