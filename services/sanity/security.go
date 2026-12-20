package sanity

import (
	"fmt"
	"regexp"
	"runtime"

	"www.velocidex.com/golang/velociraptor/accessors"
	"www.velocidex.com/golang/velociraptor/accessors/file"
	"www.velocidex.com/golang/velociraptor/accessors/file_store"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/vql/common"
)

var (
	ClientSelfLabelRegex *regexp.Regexp
)

func (self *SanityChecks) CheckSecuritySettings(
	config_obj *config_proto.Config) error {

	if config_obj.Security == nil {
		config_obj.Security = &config_proto.Security{}
	}

	case_insensitive := false
	// On windows we must use case insensitive match.
	if runtime.GOOS == "windows" {
		case_insensitive = true
	}

	var allowed_tree, denied_tree *utils.PrefixTree

	if len(config_obj.Security.AllowedFileAccessorPrefix) > 0 {
		allowed_tree = utils.NewPrefixTree(case_insensitive)
		for _, allowed := range config_obj.Security.AllowedFileAccessorPrefix {
			full_path, err := accessors.NewNativePath(allowed)
			if err != nil {
				continue
			}

			allowed_tree.Add(full_path.Components)
		}
	}

	// Always use case insensitive deny paths - it is better to be
	// overly cautious in rejecting paths.
	if len(config_obj.Security.DeniedFileAccessorPrefix) > 0 {
		denied_tree = utils.NewPrefixTree(utils.CaseInsensitivePrefix)
		for _, denied := range config_obj.Security.DeniedFileAccessorPrefix {
			full_path, err := accessors.NewNativePath(denied)
			if err != nil {
				continue
			}

			denied_tree.Add(full_path.Components)
		}
	}

	// Clear the initial state
	file.SetPrefixes(allowed_tree, denied_tree)

	// Now handle the fs accessor
	allowed_tree = nil
	denied_tree = nil

	// Load default set of FS accessor prefixes
	if len(config_obj.Security.AllowedFsAccessorPrefix) > 0 {
		allowed_tree = utils.NewPrefixTree(case_insensitive)
		for _, allowed := range config_obj.Security.AllowedFsAccessorPrefix {
			full_path, err := accessors.NewFileStorePath(allowed)
			if err != nil {
				continue
			}

			allowed_tree.Add(full_path.Components)
		}
	}

	// Enforce a minimum set of paths denied to the accessor.
	denied_prefixes := config_obj.Security.DeniedFsAccessorPrefix
	if len(denied_prefixes) == 0 {
		denied_prefixes = []string{
			"acl",
			"backups",
			"config",
			"orgs",
			"secrets",
			"users",
			"clients/server/metadata",
		}
	}

	// Always use case insensitive deny prefixes.
	denied_tree = utils.NewPrefixTree(utils.CaseInsensitivePrefix)
	for _, denied := range denied_prefixes {
		full_path, err := accessors.NewFileStorePath(denied)
		if err != nil {
			continue
		}
		denied_tree.Add(full_path.Components)
	}

	file_store.SetPrefixes(allowed_tree, denied_tree)

	// Populate any additional environ vars that need to be shadowed.
	common.ShadowedEnv = append(common.ShadowedEnv,
		config_obj.Security.ShadowedEnvVars...)

	// Are clients allowd to label themselves?
	if len(config_obj.Security.ClientSelfLabelsRegex) > 0 {
		var err error
		ClientSelfLabelRegex, err = regexp.Compile(config_obj.Security.ClientSelfLabelsRegex)
		if err != nil {
			return fmt.Errorf(
				"While compiling regex for Security.client_self_labels_regex: %v",
				err)
		}
	}

	return nil
}
