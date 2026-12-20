/*
Velociraptor - Dig Deeper
Copyright (C) 2019-2025 Rapid7 Inc.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/
package artifacts

import (
	"regexp"
	"strings"

	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
)

// The artifact search the GUI uses (the GetArtifacts endpoint), shared
// with artifact_definitions() so VQL searches the same way.

type ArtifactSearch struct {
	// These must match against the artifact name
	name_regex []*regexp.Regexp

	// These must match against the artifact preconditions
	precondition_regex []*regexp.Regexp

	tool_regex []*regexp.Regexp

	// Acceptable types
	types []string

	// Show hidden artifacts
	hidden bool

	// Show empty artifacts (those without sources)
	empty_source bool

	builtin *bool

	// Show basic artifacts
	basic *bool

	tags []string
}

func (self *ArtifactSearch) matchTag(artifact *artifacts_proto.Artifact) bool {
	if len(self.tags) == 0 {
		return true
	}

	if artifact.Metadata == nil || len(artifact.Metadata.Tags) == 0 {
		return false
	}

	for _, i := range self.tags {
		for _, j := range artifact.Metadata.Tags {
			if strings.EqualFold(i, j) {
				return true
			}
		}
	}

	return false
}

func (self *ArtifactSearch) matchDescOrName(artifact *artifacts_proto.Artifact) bool {
	// If no name regexp are specified we do not reject based on name.
	if len(self.name_regex) == 0 {
		return true
	}

	// All regex must match the same artifact - either in the name or
	// description.
	matches := 0
	for _, re := range self.name_regex {
		if re.MatchString(artifact.Name) {
			matches++
		} else if re.MatchString(artifact.Description) {
			matches++
		}
	}
	return matches == len(self.name_regex)
}

func (self *ArtifactSearch) matchTool(artifact *artifacts_proto.Artifact) bool {
	if len(self.tool_regex) == 0 {
		return true
	}

	if len(artifact.Tools) == 0 {
		return false
	}

	for _, re := range self.tool_regex {
		for _, t := range artifact.Tools {
			if re.MatchString(t.Name) {
				return true
			}
		}
	}
	return false
}

// Preconditions can exist at the artifact level or at each source.
func (self *ArtifactSearch) matchPreconditions(artifact *artifacts_proto.Artifact) bool {
	if len(self.precondition_regex) == 0 {
		return true
	}

	for _, re := range self.precondition_regex {
		if artifact.Precondition != "" &&
			re.MatchString(artifact.Precondition) {
			return true
		}
		for _, s := range artifact.Sources {
			if s.Precondition != "" &&
				re.MatchString(s.Precondition) {
				return true
			}
		}
	}
	return false
}

func (self *ArtifactSearch) matchBuiltin(artifact *artifacts_proto.Artifact) bool {
	if self.builtin == nil {
		return true
	}

	if *self.builtin {
		return artifact.BuiltIn
	}
	return !artifact.BuiltIn
}

func (self *ArtifactSearch) matchMetadata(artifact *artifacts_proto.Artifact) bool {
	if self.basic == nil {
		return true
	}

	if *self.basic && artifact.Metadata != nil &&
		artifact.Metadata.Basic {
		return true
	}
	return false
}

func (self *ArtifactSearch) matchType(artifact *artifacts_proto.Artifact) bool {
	if len(self.types) > 0 {
		for _, t := range self.types {
			if strings.ToLower(artifact.Type) == t {
				return true
			}
		}
		return false
	}
	return true
}

func (self *ArtifactSearch) hideEmptySources() bool {
	// User wants to show empty sources
	if self.empty_source {
		return false
	}

	// Tag searches should show all artifacts - including ones without
	// sources.
	if len(self.tags) > 0 {
		return false
	}

	return true
}

// All conditions must match
func (self *ArtifactSearch) Match(artifact *artifacts_proto.Artifact) bool {
	if !self.hidden && // Don't show hidden artifacts

		// Artifact is set to hidden
		artifact.Metadata != nil && artifact.Metadata.Hidden {
		return false
	}

	if self.hideEmptySources() && len(artifact.Sources) == 0 {
		return false
	}

	if !self.matchType(artifact) {
		return false
	}

	if !self.matchDescOrName(artifact) {
		return false
	}

	if !self.matchTag(artifact) {
		return false
	}

	if !self.matchPreconditions(artifact) {
		return false
	}

	if !self.matchBuiltin(artifact) {
		return false
	}

	if !self.matchMetadata(artifact) {
		return false
	}

	if !self.matchTool(artifact) {
		return false
	}

	return true
}

// NewArtifactSearch reads a search as the GUI's artifact search box
// takes it: words to find in names and descriptions, and prefixes
// such as type:, tool:, tag: and preconditions:.
func NewArtifactSearch(search string) *ArtifactSearch {
	result := &ArtifactSearch{}
	// Tokenise the search expression into search terms:
	for _, token := range strings.Split(search, " ") {
		if token == "" {
			continue
		}

		parts := strings.SplitN(token, ":", 2)
		if len(parts) == 2 {
			verb := parts[0]
			term := parts[1]
			switch verb {
			case "empty":
				if term == "true" {
					result.empty_source = true
				}
				continue

			case "hidden":
				if term == "true" {
					result.hidden = true
				}
				continue

			case "type":
				result.types = append(result.types,
					strings.ToLower(term))
				continue

			case "precondition":
				re, err := regexp.Compile("(?i)" + term)
				if err == nil {
					result.precondition_regex = append(
						result.precondition_regex, re)
				}
				continue

			case "tool":
				re, err := regexp.Compile("(?i)" + term)
				if err == nil {
					result.tool_regex = append(
						result.tool_regex, re)
				}
				continue

			case "builtin":
				value := false
				if term == "yes" {
					value = true
				}
				result.builtin = &value
				continue

			case "metadata":
				if term == "basic" {
					value := true
					result.basic = &value
				}
				continue

			case "tag":
				result.tags = append(result.tags, strings.ToLower(term))
				continue
			}
		}
		re, err := regexp.Compile("(?i)" + token)
		if err == nil {
			result.name_regex = append(
				result.name_regex, re)
		}
	}
	return result
}

// AddType limits the search to one artifact type, such as client or
// server, as well as any type: in the search itself.
func (self *ArtifactSearch) AddType(artifact_type string) {
	if artifact_type != "" {
		self.types = append(self.types, strings.ToLower(artifact_type))
	}
}
