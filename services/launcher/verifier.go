package launcher

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alecthomas/participle/v2"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	"www.velocidex.com/golang/velociraptor/artifacts/assets"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/paths/artifact_modes"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"
)

var (
	api_description = &ApiDescription{}
)

type Suppression struct {
	Name    string
	Subject string

	subjectRegex *regexp.Regexp
}

type QueryDesc struct {
	Pos   vfilter.RangePosition
	Query *vfilter.VQL
}

// Contains the result of the static analysis.
type AnalysisState struct {
	// The entire artifact text
	Artifact string

	// Jus the name if it is known
	ArtifactName    string
	TopLevelQueries []*QueryDesc
	Callsites       []vfilter.CallSite
	FailedToParse   bool

	Permissions []string
	Errors      []*VerifierError
	Warnings    []*VerifierError

	// Keep track of existing definitions in LET queries.
	Definitions  map[string]vfilter.DefinitionSite
	Suppressions []Suppression
}

func (self *AnalysisState) SetError(
	name string, message string, args ...interface{}) {
	if self.matchSuppression(name, args...) {
		return
	}
	self.Errors = append(self.Errors, &VerifierError{
		Name:    name,
		Message: message,
		Args:    args,
	})
}

func (self *AnalysisState) Debug() string {
	res := []string{fmt.Sprintf("Analysis State %v:\nTopLevelQueries:",
		self.Artifact)}

	scope := vql_subsystem.MakeScope()

	for _, desc := range self.TopLevelQueries {
		query := vfilter.FormatToString(scope, desc.Query)
		if len(query) > 100 {
			query = query[:100] + " ..."
		}
		res = append(res, fmt.Sprintf("(%d,%d)-(%d,%d) %s",
			desc.Pos.Pos.Line, desc.Pos.Pos.Column,
			desc.Pos.EndPos.Line, desc.Pos.EndPos.Column,
			query))
	}

	res = append(res, "Definitions:")
	for _, key := range utils.Sort(self.Definitions) {
		desc := self.Definitions[key]
		res = append(res, fmt.Sprintf("(%d,%d)-(%d,%d) %s (%s)",
			desc.Pos.Pos.Line, desc.Pos.Pos.Column,
			desc.Pos.EndPos.Line, desc.Pos.EndPos.Column,
			desc.Name, desc.Type))
	}

	res = append(res, "Callsites:")
	for _, desc := range self.Callsites {
		res = append(res, fmt.Sprintf("(%d,%d)-(%d,%d) %s (%s)",
			desc.Pos.Pos.Line, desc.Pos.Pos.Column,
			desc.Pos.EndPos.Line, desc.Pos.EndPos.Column,
			desc.Name, desc.Type))
		for _, arg := range desc.Args {
			res = append(res, fmt.Sprintf("   (%d,%d)-(%d,%d) %s",
				arg.Pos.Pos.Line, arg.Pos.Pos.Column,
				arg.Pos.EndPos.Line, arg.Pos.EndPos.Column,
				arg.Name))
		}
	}

	return strings.Join(res, "\n")
}
func (self *AnalysisState) AnalyseCall(
	callsite vfilter.CallSite, desc CallDescriptor) {
	self.Permissions = append(self.Permissions, desc.Permissions...)
}

func (self *AnalysisState) AnalyseArtifactRequiredPermissions(
	artifact *artifacts_proto.Artifact) {
	artifact_mode := artifact_modes.ModeNameToMode(artifact.Type)

	var implied_permissions []string
	message := REQUIRED_PERMISSIONS_MSG

	switch artifact_mode {
	case artifact_modes.MODE_CLIENT, artifact_modes.MODE_CLIENT_EVENT:
		// When a user runs an artifact on a client they implicitly
		// have these permissions.
		implied_permissions = []string{
			"FILESYSTEM_READ", "MACHINE_STATE",
		}

		// The artifact writer can also declare which permission are
		// safely controlled.
		implied_permissions = append(implied_permissions,
			artifact.ImpliedPermissions...)

	case artifact_modes.MODE_SERVER, artifact_modes.MODE_SERVER_EVENT:
		// Server artifacts run with the ACLs of the calling user, so
		// a missing permission fails the query at runtime. Nothing
		// is implied: declaring all the permissions used allows the
		// GUI to warn the user before they schedule the artifact.
		message = REQUIRED_PERMISSIONS_SERVER_MSG

	default:
		return
	}

	// Permissions required by the artifact are checked by the server
	// before the artifact is scheduled.
	implied_permissions = append(implied_permissions,
		artifact.RequiredPermissions...)

	// Now go over all the permissions used by the artifact an warn
	// about all permissions that are not required
	for _, perm := range utils.DeduplicateStringSlice(self.Permissions) {
		if !utils.InString(implied_permissions, perm) {
			emitWarning(
				self.ArtifactName,
				REQUIRED_PERMISSIONS,
				vfilter.RangePosition{},
				self,
				message, perm)
		}
	}
}

// Finalize the state.
func (self *AnalysisState) Done() {
	self.Permissions = utils.Sort(utils.DeduplicateStringSlice(
		self.Permissions))
}

func NewAnalysisState(artifact string) *AnalysisState {
	return &AnalysisState{
		Artifact:    artifact,
		Definitions: make(map[string]vfilter.DefinitionSite),
	}
}

type Required bool

type CallDescriptor struct {
	ArgsRequired map[string]Required
	Permissions  []string

	FreeFormArgs bool
}

func (self *CallDescriptor) SetPermissions(api *api_proto.Completion) {
	if api.Metadata != nil {
		perms, pres := api.Metadata["permissions"]
		if pres {
			self.Permissions = strings.Split(perms, ",")
		}
	}
}

func NewCallDescriptor(api *api_proto.Completion) CallDescriptor {
	res := &CallDescriptor{
		ArgsRequired: make(map[string]Required),
		FreeFormArgs: api.FreeFormArgs,
	}

	res.SetPermissions(api)
	return *res
}

type ApiDescription struct {
	functions map[string]CallDescriptor
	plugins   map[string]CallDescriptor
}

func (self *ApiDescription) init() error {
	// Initialize if needed
	if self.functions == nil || self.plugins == nil {
		self.functions = make(map[string]CallDescriptor)
		self.plugins = make(map[string]CallDescriptor)

		apis, err := assets.LoadApiDescription()
		if err != nil {
			return err
		}

		for _, api := range apis {
			if api.Type == "Function" {
				desc := NewCallDescriptor(api)

				// Ignore ** kwargs type of call.
				desc.ArgsRequired["**"] = Required(false)
				for _, arg := range api.Args {
					desc.ArgsRequired[arg.Name] = Required(arg.Required)
				}
				self.functions[api.Name] = desc
			}
			if api.Type == "Plugin" {
				desc := NewCallDescriptor(api)

				// Ignore ** kwargs type of call.
				desc.ArgsRequired["**"] = Required(false)
				for _, arg := range api.Args {
					desc.ArgsRequired[arg.Name] = Required(arg.Required)
				}
				self.plugins[api.Name] = desc
			}
		}
	}
	return nil
}

func (self *ApiDescription) verifyArtifact(
	ctx context.Context, config_obj *config_proto.Config,
	repository services.Repository, artifact_name string,
	callsite vfilter.CallSite,
	state *AnalysisState, res []error) []error {

	artifact, pres := repository.Get(ctx, config_obj, artifact_name)
	if !pres {
		return emitError(
			state.ArtifactName,
			UNKNOWN_ARTIFACT_IN_QUERY,
			callsite.Pos,
			state, res,
			UNKNOWN_ARTIFACT_IN_QUERY_MSG, artifact_name)
	}

	parameters := make(map[string]bool)

	// Some implicit parameters that are always allowed
	parameters["source"] = true
	parameters["preconditions"] = true

	for _, p := range artifact.Parameters {
		parameters[p.Name] = true
	}

	for _, arg := range callsite.Args {
		// If the artifact is called with kwargs we really have no
		// idea and we can not verify it at all - So just give up.
		if arg.Name == "**" {
			return self.checkKWArgs(state, callsite, res)
		}
		_, pres := parameters[arg.Name]
		if !pres {
			res = emitError(
				state.ArtifactName,
				UNKNOWN_PARAMETER_IN_CALL,
				arg.Pos,
				state, res,
				UNKNOWN_PARAMETER_IN_CALL_MSG,
				callsite.Name, arg.Name)
		}
	}

	// Pass any required permissions to is state, as we need to
	// specifically handle them.
	state.Permissions = append(state.Permissions,
		artifact.RequiredPermissions...)

	return res
}

// When calling a plugin with a ** kwargs we can not really do any of
// the callsite checks - We have no idea if we are calling required or
// optional args. The only check we can do is to make sure that the
// caller does not mix ** with regular args.
func (self *ApiDescription) checkKWArgs(
	state *AnalysisState, callsite vfilter.CallSite, errors []error) []error {

	for _, a := range callsite.Args {
		if a.Name == "**" {
			continue
		}

		errors = emitError(
			state.ArtifactName,
			KWARGS_MIXED_CALL,
			callsite.Pos,
			state, errors,
			KWARGS_MIXED_CALL_MSG, callsite.Name, a, callsite.Type)
	}

	return errors
}

func (self *ApiDescription) verifySymbol(
	callsite vfilter.CallSite,
	state *AnalysisState,
	res []error) []error {

	// Ignore some well known plugins that can be accessed as a symbol
	switch callsite.Name {
	case "Artifact":
		return res
	}

	// Check if the symbol is masking a plugin, function or LET
	// definition
	symbol_type := "plugin"
	_, pres := self.plugins[callsite.Name]
	if !pres {
		symbol_type = "function"
		_, pres = self.functions[callsite.Name]
		if !pres {
			symbol_type = "LET definition"
			var def vfilter.DefinitionSite
			def, pres = state.Definitions[callsite.Name]
			// If the definition is not a function definition it is ok
			// to call it directly.
			if pres && def.Args == nil {
				pres = false
			}
		}
	}

	if pres {
		emitWarning(
			state.ArtifactName,
			SYMBOL_MASK_WARN,
			callsite.Pos,
			state, SYMBOL_MASK_WARN_MSG, callsite.Name, symbol_type)
	}

	return res
}

func (self *ApiDescription) verifyLETCall(
	callsite vfilter.CallSite, state *AnalysisState, res []error) []error {
	// Handle LET definitions
	desc, pres := state.Definitions[callsite.Name]
	if !pres {
		return emitError(
			state.ArtifactName,
			UNKNOWN_PLUGIN,
			callsite.Pos,
			state, res,
			UNKNOWN_PLUGIN_MSG,
			callsite.Name, callsite.Type)
	}

	if desc.Args == nil && callsite.Args != nil {
		res = emitError(
			state.Artifact,
			CALL_AS_FUNCTION,
			callsite.Pos,
			state, res,
			CALL_AS_FUNCTION_MSG, callsite.Name)
	}

	for _, arg := range callsite.Args {
		if arg.Name == "**" {
			res = self.checkKWArgs(state, callsite, res)
			break
		}

		// The callsite is calling some unknown
		// parameter.
		if !hasArg(desc.Args, arg.Name) {
			res = emitError(
				state.ArtifactName,
				INVALID_ARG,
				arg.Pos,
				state, res,
				INVALID_ARG_FOR_DEFINITION_MSG,
				arg.Name,
				callsite.Name)
		}
	}

	// Now check if any of the required args are missing
	for _, arg := range desc.Args {
		// The arg has a default so the caller does not have
		// to specify it.
		if utils.InString(desc.Defaults, arg.Name) {
			continue
		}

		// The definition parameter is missing from the
		// caller's args - this is required so we need to
		// error.
		if !hasArg(callsite.Args, arg.Name) {
			res = emitError(
				state.ArtifactName,
				REQUIRED_ARG_MISSING,
				arg.Pos,
				state, res,
				REQUIRED_ARG_MISSING_MSG,
				arg.Name, callsite.Name)
		}
	}

	return res
}

func (self *ApiDescription) verifyPluginCall(
	callsite vfilter.CallSite,
	state *AnalysisState,
	descriptor_lookup map[string]CallDescriptor,
	res []error) []error {
	desc, pres := descriptor_lookup[callsite.Name]
	if !pres {
		return self.verifyLETCall(callsite, state, res)
	}
	// Plugin is found as a regular plugin.

	state.AnalyseCall(callsite, desc)

	for _, arg := range callsite.Args {
		if arg.Name == "**" {
			return self.checkKWArgs(state, callsite, res)
		}

		// If the plugin accepts FreeFormArgs we can call it
		// with any arg but otherwise we can only use a
		// required arg.
		if !desc.FreeFormArgs {
			_, pres := desc.ArgsRequired[arg.Name]
			if !pres {
				res = emitError(
					state.ArtifactName,
					INVALID_ARG,
					arg.Pos,
					state, res,
					INVALID_ARG_FOR_PLUGIN_MSG,
					arg.Name, callsite.Type, callsite.Name)
			}
		}
	}

	// Now check if any of the required args are missing
	for arg, required := range desc.ArgsRequired {
		if bool(required) && !hasArg(callsite.Args, arg) {
			res = emitError(
				state.ArtifactName,
				REQUIRED_ARG_MISSING,
				callsite.Pos,
				state, res,
				REQUIRED_ARG_MISSING_FOR_PLUGIN_MSG,
				arg, callsite.Type, callsite.Name)
		}
	}
	return res
}

func (self *ApiDescription) VerifyCallSite(
	ctx context.Context, config_obj *config_proto.Config,
	repository services.Repository,
	callsite vfilter.CallSite,
	state *AnalysisState) (res []error) {

	err := self.init()
	if err != nil {
		return []error{err}
	}

	if strings.HasPrefix(callsite.Name, "Artifact.") {
		artifact_name := strings.TrimPrefix(callsite.Name, "Artifact.")
		return self.verifyArtifact(ctx, config_obj,
			repository, artifact_name, callsite, state, res)
	}

	// If the callsite contains a . we have no idea what it
	// means. Assume this is not an error. It may be a starlark
	// module for example.
	if strings.Contains(callsite.Name, ".") {
		return nil
	}

	if callsite.Type == "plugin" {
		return self.verifyPluginCall(callsite, state, self.plugins, res)
	}

	if callsite.Type == "function" {
		return self.verifyPluginCall(callsite, state, self.functions, res)
	}

	if callsite.Type == "symbol" {
		return self.verifySymbol(callsite, state, res)
	}

	return res

}

// Run additional validation on the VQL to ensure it is valid.
func VerifyVQL(ctx context.Context, config_obj *config_proto.Config,
	query string, repository services.Repository,
	state *AnalysisState) (res []error) {

	scope := vql_subsystem.MakeScope()

	vqls, err := vfilter.MultiParse(query)
	if err != nil {
		// We failed to parse completely.
		state.FailedToParse = true
		return []error{err}
	}

	// In VQL sometimes it is possible to use definition defined after
	// the place of use. We therefore make two passes - one to find
	// the definition the second pass we check for use. We may not
	// find callsite that will fail at runtime but we assume they are
	// available.
	for _, vql := range vqls {
		// Visit the VQL looking for plugin callsites.
		visitor := vfilter.NewVisitor(scope, vfilter.CollectDefinitionSites)
		visitor.Visit(vql)

		for _, def := range visitor.Definitions {
			state.Definitions[def.Name] = def
		}
	}

	for _, vql := range vqls {
		// Visit the VQL looking for plugin callsites.
		visitor := vfilter.NewVisitor(scope, vfilter.CollectCallSites)
		visitor.Visit(vql)

		// Keep a copy of all the callsites
		state.Callsites = append(state.Callsites, visitor.CallSites...)
		state.TopLevelQueries = append(state.TopLevelQueries, &QueryDesc{
			Query: vql,
			Pos: vfilter.RangePosition{
				Pos:    vql.Pos,
				EndPos: vql.EndPos,
			}})

		for _, cs := range visitor.CallSites {
			res = append(res, api_description.VerifyCallSite(
				ctx, config_obj, repository, cs, state)...)
		}
	}

	return res
}

var VQLPaths = []string{
	"sources.[].query",
	"export",
	"precondition",
	"sources.[].precondition",
}

func VerifyArtifact(
	ctx context.Context, config_obj *config_proto.Config,
	repository services.Repository,
	artifact *artifacts_proto.Artifact,
	state *AnalysisState) {

	scope := vql_subsystem.MakeScope()

	// First gather all the suppressions from all comments in VQL
	// sections in this artifact.
	gatherSuppressions(scope, state, artifact)

	preamble := ""
	for _, imp := range artifact.Imports {
		dep, pres := repository.Get(ctx, config_obj, imp)
		if !pres {
			state.SetError(
				INVALID_IMPORT, INVALID_IMPORT_MSG,
				imp, artifact.Name)
		} else {
			if dep.Export == "" {
				state.SetError(
					INVALID_IMPORT, INVALID_IMPORT_NO_EXPORT_MSG,
					imp, artifact.Name)

			} else {
				preamble += dep.Export
			}
		}
	}

	if artifact.Precondition != "" {
		for _, err := range VerifyVQL(ctx, config_obj,
			artifact.Precondition, repository, state) {
			state.SetError(
				ARTIFACT_VQL_ERROR, ARTIFACT_VQL_PRECOND_MSG,
				artifact.Name, err)
		}
	}

	if artifact.Export != "" {
		for _, err := range VerifyVQL(ctx, config_obj,
			preamble+artifact.Export, repository, state) {
			state.SetError(
				ARTIFACT_VQL_ERROR, ARTIFACT_VQL_EXPORT_MSG,
				artifact.Name, err)
		}

		preamble += artifact.Export
	}

	for _, s := range artifact.Sources {
		name := artifact.Name
		if s.Name != "" {
			name += "/" + s.Name
		}

		if s.Query != "" {
			dependency := make(map[string]int)

			query := preamble + s.Query

			// The export section if it exists is injection prior to
			// any query.
			err := GetQueryDependencies(ctx, config_obj,
				repository, query, 0, dependency)
			if err != nil {
				state.SetError(
					ARTIFACT_VQL_ERROR, ARTIFACT_VQL_QUERY_MSG,
					name, err)
				continue
			}

			// Now check for broken callsites
			for _, err := range VerifyVQL(ctx, config_obj,
				query, repository, state) {
				state.SetError(
					ARTIFACT_VQL_ERROR, ARTIFACT_VQL_QUERY_MSG, name, err)
			}
		}

		if s.Precondition != "" {
			for _, err := range VerifyVQL(ctx, config_obj,
				s.Precondition, repository, state) {
				state.SetError(ARTIFACT_VQL_ERROR,
					ARTIFACT_VQL_PRECOND_MSG, name, err)
			}
		}
	}

	state.AnalyseArtifactRequiredPermissions(artifact)

	state.Done()
}

// Gather the different suppressions in different areas of the
// artifact. NOTE: Suppressions declared in any section of the
// artifact apply to the entire artifact.
func gatherSuppressions(
	scope types.Scope, state *AnalysisState, artifact *artifacts_proto.Artifact) {

	gatherSuppressionFromQuery(scope, state, artifact.Precondition)
	gatherSuppressionFromQuery(scope, state, artifact.Export)
	for _, s := range artifact.Sources {
		gatherSuppressionFromQuery(scope, state, s.Precondition)
		gatherSuppressionFromQuery(scope, state, s.Query)
	}
}

func gatherSuppressionFromQuery(
	scope types.Scope, state *AnalysisState, query string) {

	if query == "" {
		return
	}

	vqls, err := vfilter.MultiParseWithComments(query)
	if err != nil {
		return
	}

	for _, vql := range vqls {
		// Visit the VQL looking for plugin callsites.
		visitor := vfilter.NewVisitor(scope, vfilter.CollectComments)
		visitor.Visit(vql)

		state.ParseSuppressions(visitor.Comments)
	}
}

func emitError(
	// The name of the artifact
	target string,

	// The name of the error.
	name string,
	pos vfilter.RangePosition,
	state *AnalysisState,
	res []error,
	message string,
	args ...interface{}) []error {

	if state.matchSuppression(name, args...) {
		return res
	}

	return append(res, &VerifierError{
		Name:    name,
		Message: message,
		Args:    args,
		Pos:     pos,
	})
}

func emitWarning(
	target string,
	name string,
	pos vfilter.RangePosition,
	state *AnalysisState,
	message string,
	args ...interface{}) {
	if state.matchSuppression(name, args...) {
		return
	}

	state.Warnings = append(state.Warnings,
		&VerifierError{
			Target:  target,
			Name:    name,
			Message: message,
			Args:    args,
			Pos:     pos,
		})
}

type VerifierError struct {
	Target  string
	Name    string
	Message string
	Args    []interface{}
	Pos     vfilter.RangePosition
}

func (self *VerifierError) AsProto() *api_proto.VerifierError {
	res := &api_proto.VerifierError{
		Name:    self.Name,
		Message: self.Message,
	}

	for _, arg := range self.Args {
		res.Args = append(res.Args, utils.ToString(arg))
	}

	return res
}

func (self *VerifierError) Error() string {
	target_prefix := ""
	if self.Target != "" {
		target_prefix = self.Target + ": "
	}

	prefix := fmt.Sprintf("%s(%d,%d) %s: ",
		target_prefix,
		self.Pos.Pos.Line,
		self.Pos.Pos.Column, self.Name)
	suffix := fmt.Sprintf(self.Message, self.Args...)

	return prefix + suffix
}

// NewVerifierError makes an error VerifyVQL gave into a VerifierError.
// Syntax errors carry the position of the offending token.
func NewVerifierError(err error) *VerifierError {
	res, ok := err.(*VerifierError)
	if ok {
		return res
	}

	res = &VerifierError{
		Name:    GENERIC_ERROR,
		Message: err.Error(),
	}

	var parse_err participle.Error
	if errors.As(err, &parse_err) {
		pos := parse_err.Position()
		res.Pos = vfilter.RangePosition{Pos: pos, EndPos: pos}

		// The unadorned message is cleaner than the wrapped string
		// which contains a source snippet.
		res.Message = parse_err.Message()
	}
	return res
}

func hasArg(args []vfilter.ArgDesc, name string) bool {
	for _, a := range args {
		if a.Name == name {
			return true
		}
	}
	return false
}
