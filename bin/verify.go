package main

import (
	"fmt"
	"path/filepath"

	"github.com/Velocidex/ordereddict"
	errors "github.com/go-errors/errors"
	logging "www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	launcher_module "www.velocidex.com/golang/velociraptor/services/launcher"
	"www.velocidex.com/golang/velociraptor/startup"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/vfilter"
)

var (
	verify                = artifact_command.Command("verify", "Verify a set of artifacts")
	verify_args           = verify.Arg("paths", "Paths to artifact yaml files. This can also be a glob. If the path is a directory we recursively search it for `.yaml` files.").Required().Strings()
	verify_allow_override = verify.Flag("builtin", "Allow overriding of built in artifacts").Bool()
	verify_issues_only    = verify.Flag("issues_only", "If set, we only emit warning and error messages").Bool()
	verify_max_length     = verify.Flag("max_length", "Maximum length of artifact to read").Default("100000").Int64()
	verify_nowall         = verify.Flag("nowall", "If set, ignore warnings").Bool()
)

func doVerify() error {
	logging.DisableLogging()

	config_obj, err := makeDefaultConfigLoader().
		WithNullLoader().LoadAndValidate()
	if err != nil {
		return fmt.Errorf("Unable to create config: %w", err)
	}

	config_obj.Services = services.GenericToolServices()

	ctx, cancel := Install_sig_handler()
	defer cancel()

	sm, err := startup.StartToolServices(ctx, config_obj)
	if err != nil {
		return err
	}
	defer sm.Close()

	manager, err := services.GetRepositoryManager(config_obj)
	if err != nil {
		return err
	}

	logger := logging.GetLogger(config_obj, &logging.ToolComponent)

	var artifact_paths []string

	for _, artifact_path := range expandGlobs(*verify_args) {
		abs, err := filepath.Abs(artifact_path)
		if err != nil {
			logger.Error("verify: could not get absolute path for %v", artifact_path)
			continue
		}

		artifact_paths = append(artifact_paths, abs)
	}

	artifact_logger := &LogWriter{config_obj: sm.Config}
	builder := services.ScopeBuilder{
		Config:     sm.Config,
		ACLManager: acl_managers.NewRoleACLManager(sm.Config, "administrator"),
		Logger:     artifact_logger,
		Env: ordereddict.NewDict().
			Set("Artifacts", artifact_paths).
			Set("MaxLength", *verify_max_length).
			Set("DisableOverride", !*verify_allow_override),
	}

	query := `
        LET MaybeWarn(Path) = if(condition=stat(filename=Path).Size > MaxLength,
          then=log(level="ERROR", message="<red>Artifact %v larger than MaxLength %v</>: truncating artifact. Use the --max_length flag to increase artifact size limit",
                   args=[Path, MaxLength]),
          else=TRUE)

        LET Globs = SELECT if(condition=stat(filename=_value).IsDir,
                              then=_value + "/**/*.yaml",
                              else=_value) AS Glob
          FROM foreach(row=Artifacts)

		-- Load all artifacts into local repository first.
        -- This is needed to ensure imports work.
		LET Definitions <= SELECT
			OSPath.String AS Filename,
			read_file(filename=OSPath, length=MaxLength) AS Data,
			artifact_set(definition=read_file(filename=OSPath, length=MaxLength),
                         repository="local") AS Definition
		FROM glob(globs=Globs.Glob)
        WHERE NOT IsDir AND MaybeWarn(Path=OSPath)

		-- Verify artifacts from local repository
		SELECT Filename,
			verify(artifact=Data,
				   repository="local",
				   disable_override=DisableOverride) AS Result
		FROM Definitions
	`

	scope := manager.BuildScope(builder)
	defer scope.Close()

	statements, err := vfilter.MultiParse(query)
	if err != nil {
		logger.Error("verify: error passing query: %v", query)
		return err
	}

	var ret []error
	for _, vql := range statements {
		for row := range vql.Eval(sm.Ctx, scope) {
			dict := vfilter.RowToDict(ctx, scope, row)
			artifact_path, pres := dict.GetString("Filename")
			if !pres {
				continue
			}

			result, pres := dict.Get("Result")
			if !pres {
				continue
			}
			state, ok := result.(*ordereddict.Dict)
			if !ok {
				continue
			}

			analysis_errors_any, pres := state.Get("Errors")
			analysis_errors, ok := analysis_errors_any.([]*launcher_module.VerifierError)
			if ok {
				if len(analysis_errors) == 0 {
					if !*verify_issues_only {
						logger.Info("Verified %v: <green>OK</>", artifact_path)
					}
				}
				for _, err := range analysis_errors {
					logger.Error("%v: <red>%v</>", artifact_path, err)
					ret = append(ret, err)
				}
			}

			if *verify_nowall {
				continue
			}

			analysis_warnings_any, pres := state.Get("Warnings")
			if pres {
				analysis_warnings, ok := analysis_warnings_any.([]*launcher_module.VerifierError)
				if ok {
					for _, err := range analysis_warnings {
						ret = append(ret, err)
						logger.Warn("%v: %v", artifact_path, err)
					}
				}
			}
		}
	}

	if artifact_logger.Error != nil {
		ret = append(ret, artifact_logger.Error)
	}

	if len(ret) > 0 {
		for _, err := range ret {
			fmt.Printf("ERROR: %v\n", err)
		}
		return errors.New("Failed!")
	}

	return nil
}

func init() {
	command_handlers = append(command_handlers, func(command string) bool {
		switch command {
		case verify.FullCommand():
			FatalIfError(verify, doVerify)

		default:
			return false
		}
		return true
	})
}
