package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/actions"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/executor/throttler"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vql/orgs"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
	"www.velocidex.com/golang/vfilter/types"
	"www.velocidex.com/golang/vfilter/utils/dict"
)

type QueryPluginArgs struct {
	Query           vfilter.Any       `vfilter:"required,field=query,doc=A VQL Query to parse and execute."`
	Env             *ordereddict.Dict `vfilter:"optional,field=env,doc=A dict of args to insert into the scope."`
	CopyEnv         []string          `vfilter:"optional,field=copy_env,doc=A list of variables in the current scope that will be copied into the new scope."`
	CpuLimit        float64           `vfilter:"optional,field=cpu_limit,doc=Average CPU usage in percent of a core."`
	IopsLimit       float64           `vfilter:"optional,field=iops_limit,doc=Average IOPs to target."`
	Timeout         float64           `vfilter:"optional,field=timeout,doc=Cancel the query after this many seconds"`
	ProgressTimeout float64           `vfilter:"optional,field=progress_timeout,doc=If no progress is detected in this many seconds, we terminate the query and output debugging information"`
	OrgId           string            `vfilter:"optional,field=org_id,doc=If specified, the query will run in the specified org space (Use 'root' to refer to the root org)"`
	Principal       string            `vfilter:"optional,field=runas,doc=If specified, the query will run as the specified user"`
	InheritScope    bool              `vfilter:"optional,field=inherit,doc=If specified we inherit the scope instead of building a new one."`
	ExitCB          *vfilter.Lambda   `vfilter:"optional,field=exit,doc=A callback to consider each row. When the callback returns TRUE the query is aborted"`
}

type QueryPlugin struct{}

func (self QueryPlugin) Call(
	ctx context.Context,
	scope vfilter.Scope,
	args *ordereddict.Dict) <-chan vfilter.Row {
	output_chan := make(chan vfilter.Row)

	// This plugin just passes the current scope to the
	// subquery so there is no permissions check - the
	// subquery will receive the same privileges as the
	// calling query.
	arg := &QueryPluginArgs{}
	err := arg_parser.ExtractArgsWithContext(ctx, scope, args, arg)
	if err != nil {
		scope.Log("query: %v", err)
		close(output_chan)
		return output_chan
	}

	// If we are not running on the server, we need to get the
	// root config from the org manager.
	org_manager, err := services.GetOrgManager()
	if err != nil {
		scope.Log("query: %v", err)
		close(output_chan)
		return output_chan
	}

	//  This plugin can run arbitrary queries, which might need
	//  arbitrary permissions. We add the most important ones here - a
	//  noop function only used by the static analyzer.
	vql_subsystem.ImplyPermissions(acls.EXECVE, acls.FILESYSTEM_WRITE, acls.MACHINE_STATE)

	config_obj, ok := vql_subsystem.GetServerConfig(scope)
	if !ok {
		config_obj, err = org_manager.GetOrgConfig(services.ROOT_ORG_ID)
		if err != nil {
			scope.Log("query: %v", err)
			close(output_chan)
			return output_chan
		}
	}
	org_config_obj := config_obj

	original_principal := vql_subsystem.GetOriginalPrincipal(scope)
	principal := vql_subsystem.GetPrincipal(scope)

	// The superuser can switch identities completely
	if utils.IsSuperuser(org_config_obj, original_principal) {
		original_principal = principal
	}

	// Build a completely new scope to evaluate the query
	// in.
	builder := services.ScopeBuilderFromScope(scope)

	// Did the user request running in the specified org? Switch
	// orgs if so.
	if arg.OrgId != "" {
		if arg.InheritScope {
			scope.Log("query: inherit flag is specified at the same time as an org id - these options are not compatible!")
			close(output_chan)
			return output_chan
		}

		org_config_obj, err = org_manager.GetOrgConfig(arg.OrgId)
		if err != nil {
			scope.Log("query: %v", err)
			close(output_chan)
			return output_chan
		}

		// The org is redirected, we need to run the plugin remotely.
		if org_config_obj.OrgRedirected {
			// Materialize the query as a string so it can be safely
			// transported to the remote end.
			args.Update("query", vfilter.FormatToString(scope, arg.Query))
			args.Delete("org_id")
			return orgs.RedirectPluginToOrg(
				ctx, org_config_obj, scope, arg.OrgId, self, args)
		}

		// Check that the original principal is allowed to access this
		// org. We do not allow to switch orgs based on the
		// impersonated user to avoid transitory org access via
		// impersonation.
		acl_manager := acl_managers.NewDelegatedServerACLManager(
			org_config_obj, original_principal, original_principal)

		// Verify that the user actually has minimal permission in the
		// target org.
		perm, err := acl_manager.CheckAccess(acls.READ_RESULTS)
		if !perm || err != nil {
			scope.Log("ERROR:query: User %v does not have access to org %v (READ_RESULTS): %v",
				original_principal, org_config_obj.OrgId, err)
			close(output_chan)
			return output_chan
		}

		// The subscope will switch to the specified org.
		builder.Config = org_config_obj
		builder.ACLManager = acl_managers.NewDelegatedServerACLManager(org_config_obj,
			original_principal, principal)

		// Verify that the principal actually has minimal permission
		// in the target org.
		perm, err = builder.ACLManager.CheckAccess(acls.READ_RESULTS)
		if !perm || err != nil {
			scope.Log("ERROR:query: User %v does not have access to org %v (READ_RESULTS): %v",
				principal, org_config_obj.OrgId, err)
			close(output_chan)
			return output_chan
		}
	}

	if arg.Principal != "" && arg.Principal != principal {
		if utils.IsSuperuser(config_obj, arg.Principal) {
			scope.Log("ERROR:query: %v can not impersonate the superuser: %v",
				original_principal, utils.PermissionDenied)
			close(output_chan)
			return output_chan
		}

		// Impersonation is only allowed for administrator
		// users. Check the impersonation permission in the target
		// org, if the user switched orgs.
		acl_manager := acl_managers.NewDelegatedServerACLManager(
			org_config_obj, original_principal, original_principal)

		perm, err := acl_manager.CheckAccess(acls.IMPERSONATION)
		if !perm {
			if err == nil {
				err = utils.PermissionDenied
			}
			scope.Log("ERROR:query: User %v (%v) impersonation to %v (%v): %v",
				original_principal, config_obj.OrgId, arg.Principal,
				org_config_obj.OrgId, err)
			close(output_chan)
			return output_chan
		}

		// The superuser can switch identities completely
		if utils.IsSuperuser(org_config_obj, original_principal) {
			original_principal = arg.Principal
		}

		// Run as the specified user.
		builder.ACLManager = acl_managers.NewDelegatedServerACLManager(
			org_config_obj, original_principal, arg.Principal)

		// Verify that the user actually has minimal permission in the
		// target org.
		perm, err = builder.ACLManager.CheckAccess(acls.READ_RESULTS)
		if !perm || err != nil {
			scope.Log("ERROR:query: User %v does not have access to org %v (READ_RESULTS): %v",
				arg.Principal, org_config_obj.OrgId, err)
			close(output_chan)
			return output_chan
		}
	}

	go func() {
		defer close(output_chan)
		defer vql_subsystem.RegisterMonitor(ctx, "query", args)()

		local_ctx := ctx

		// Make a new scope for each artifact.
		manager, err := services.GetRepositoryManager(org_config_obj)
		if err != nil {
			scope.Log("ERROR:query: %v", err)
			return
		}

		// Make the context cancellable.
		if arg.Timeout > 0 {
			subctx, cancel := context.WithTimeout(
				ctx, time.Duration(arg.Timeout)*time.Second)
			defer cancel()

			local_ctx = subctx

		} else {
			subctx, cancel := context.WithCancel(ctx)
			defer cancel()

			local_ctx = subctx
		}

		var subscope vfilter.Scope
		if arg.InheritScope {
			subscope = scope.Copy()

		} else {
			if arg.Env == nil {
				arg.Env = ordereddict.NewDict()
			}
			for _, env := range arg.CopyEnv {
				item, pres := scope.Resolve(env)
				if pres {
					arg.Env.Set(env, item)
				}
			}
			subscope = manager.BuildScope(builder).AppendVars(arg.Env)
		}
		defer subscope.Close()

		throttler, closer := throttler.NewThrottler(
			local_ctx, subscope, org_config_obj, 0, arg.CpuLimit, arg.IopsLimit)
		if arg.ProgressTimeout > 0 {
			subctx, cancel := context.WithCancel(local_ctx)
			local_ctx = subctx

			duration := time.Duration(arg.ProgressTimeout) * time.Second
			throttler = actions.NewProgressThrottler(
				subctx, scope, cancel, throttler, duration)
			scope.Log("query: Installing a progress alarm for %v", duration)
		}
		subscope.SetThrottler(throttler)
		err = subscope.AddDestructor(closer)
		if err != nil {
			scope.Log("query: %v", err)
		}

		runQuery(local_ctx, org_config_obj, subscope, output_chan, arg.Query, arg.ExitCB)
	}()

	return output_chan

}

func runQuery(
	ctx context.Context,
	config_obj *config_proto.Config,
	scope vfilter.Scope,
	output_chan chan vfilter.Row,
	query vfilter.Any,
	limit *vfilter.Lambda) {

	switch t := query.(type) {
	case string:
		runStringQuery(ctx, config_obj, scope, output_chan, t, limit)

	case vfilter.StoredQuery:
		runStoredQuery(ctx, scope, output_chan, t, limit)

	case vfilter.LazyExpr:
		runQuery(ctx, config_obj, scope, output_chan, t.ReduceWithScope(ctx, scope), limit)

	default:
		scope.Log("ERROR:query: query should be a string or subquery")
		return
	}
}

func runStoredQuery(
	ctx context.Context,
	scope vfilter.Scope,
	output_chan chan vfilter.Row,
	query vfilter.StoredQuery,
	limit *vfilter.Lambda) {

	row_chan := query.Eval(ctx, scope)
	for {
		select {
		case <-ctx.Done():
			return

		case row, ok := <-row_chan:
			if !ok {
				return
			}

			if limit != nil &&
				scope.Bool(limit.Reduce(ctx, scope, []types.Any{row})) {
				return
			}

			output_chan <- row
		}
	}
}

func runStringQuery(
	ctx context.Context,
	config_obj *config_proto.Config,
	scope vfilter.Scope,
	output_chan chan vfilter.Row,
	query_string string,
	limit *vfilter.Lambda) {

	// Parse and compile the query
	scope.Log("query: running query %v on org %v", query_string,
		utils.NormalizedOrgId(config_obj.OrgId))
	statements, err := vfilter.MultiParse(query_string)
	if err != nil {
		scope.Log("ERROR:query: %v", err)
		return
	}

	for _, vql := range statements {
		row_chan := vql.Eval(ctx, scope)
	get_rows:
		for {
			select {
			case <-ctx.Done():
				return

			case row, ok := <-row_chan:
				if !ok {
					break get_rows
				}

				if limit != nil &&
					scope.Bool(limit.Reduce(ctx, scope, []types.Any{row})) {
					return
				}

				output_chan <- row
			}
		}
	}
}

func (self QueryPlugin) Info(scope vfilter.Scope, type_map *vfilter.TypeMap) *vfilter.PluginInfo {
	return &vfilter.PluginInfo{
		Name:    "query",
		Doc:     "Evaluate a VQL query.",
		ArgType: type_map.AddType(scope, &QueryPluginArgs{}),
		Metadata: vql_subsystem.VQLMetadata().Permissions(
			acls.IMPERSONATION,

			// Generally the verifier can not see inside the command
			// to gather any required permissions, so we declare here
			// the most dangerous permissions to make sure the
			// verifier can warn about anything bad that can possibly
			// be used from here.
			acls.EXECVE,
			acls.FILESYSTEM_WRITE,
			acls.MACHINE_STATE,
		).Build(),
		Version: 2,
	}
}

func init() {
	vql_subsystem.RegisterPlugin(&QueryPlugin{})
}

func RunFunctionInOrg(
	ctx context.Context,
	scope types.Scope,
	function string,
	org_id string,
	args *ordereddict.Dict) vfilter.Any {

	pl := &QueryPlugin{}
	row_chan := pl.Call(ctx, scope, ordereddict.NewDict().
		Set("query", fmt.Sprintf("SELECT %v(`**`=Args) AS Value FROM scope()", function)).
		Set("env", ordereddict.NewDict().Set("Args", args)).
		Set("org_id", org_id))

	for {
		select {
		case <-ctx.Done():
			return vfilter.Null{}
		case row, ok := <-row_chan:
			if !ok {
				return vfilter.Null{}
			}

			res, pres := dict.RowToDict(ctx, scope, row).Get("Value")
			if !pres {
				return vfilter.Null{}
			}
			return res
		}
	}
}
