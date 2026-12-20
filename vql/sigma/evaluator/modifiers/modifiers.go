/*

This code is based on the sigma-go project
https://github.com/bradleyjkemp/sigma-go

*/

package modifiers

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"

	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/vfilter/types"
)

// ValueModifier modifies the expected values to return a modified
// set. The modifier may be used to expand the input set (e.g. the
// base64offset modifier will multiply the expected value to its
// different permutations). Alternatively, the modifier may replace the
// input values with rows of true or false depending on comparisons
// with the expected set.  Modifiers are chained together with the
// output of one feeding into the input of the next one. The overall
// match results in the boolean truthiness of the final value set.

// NOTE: The design of the Sigma modifiers scheme is very inconsistent
// and it can not be generalized to a simple modifier pipeline. Only
// some modifiers can validly follow other modifiers. See the test
// file at sigma_test.go to check the valid set of modifier
// combinations in their supported order. Not every combination is
// supported or reasonable.
type ValueModifier interface {
	Modify(ctx context.Context, scope types.Scope,
		value []any, expected []any) (new_value []any, new_expected []any, err error)
}

var ValueModifiers = map[string]ValueModifier{
	"re":             AnyComparator{comp: re{}},
	"re_all":         AllComparator{comp: re{}},
	"base64":         b64{},
	"base64offset":   b64offset{},
	"expand":         expandModifier{},
	"cidr":           AnyComparator{cidr{}},
	"wide":           wide,
	"utf16le":        wide,
	"utf16be":        utf16be,
	"utf16":          utf16,
	"gt":             AnyComparator{gt{}},
	"gte":            AnyComparator{gte{}},
	"lt":             AnyComparator{lt{}},
	"lte":            AnyComparator{lte{}},
	"vql":            AnyComparator{vql{}},
	"endswith":       AnyComparator{endswith{}},
	"endswith_all":   AllComparator{endswith{}},
	"startswith":     AnyComparator{startswith{}},
	"startswith_all": AllComparator{startswith{}},
	"contains":       AnyComparator{contains{}},
	"contains_all":   AllComparator{contains{}},
	"all":            AllComparator{defaultModifier{}},
}

// The default modifier will return true if any of its values matches
// any of the expected set.
type defaultModifier struct {
	cased bool
}

func (self defaultModifier) Matches(
	ctx context.Context, scope types.Scope,
	actual, expected any) (bool, error) {

	// String values may have wildcards and are compared case
	// insensitively unless the cased modifier is present.
	expected_str, ok := expected.(string)
	if ok {
		return matchString(actual, expected_str, matchExact, self.cased), nil
	}

	// Delegate actual comparisons to the scope.
	res := scope.Eq(actual, expected)
	if res {
		return res, nil
	}

	// Sometimes event logs have integers encoded as strings but the
	// detections use an integer so we need to special case it here
	// and try again comparing the stringified form of both values.
	return coerceString(actual) == coerceString(expected), nil
}

type contains struct {
	cased bool
}

func (self contains) Matches(
	ctx context.Context, scope types.Scope,
	actual, expected any) (bool, error) {

	actual_str := coerceString(actual)

	// If expected is a list it must be interpreted in OR
	// context. Expected can become a list after passing through
	// filters like base64offset.
	switch t := expected.(type) {
	case []string:
		for _, item := range t {
			if strings.Contains(actual_str, item) {
				return true, nil
			}
		}
	}

	// The Sigma spec defines that by default comparisons are
	// case-insensitive unless the cased modifier is present.
	return matchString(actual, coerceString(expected), matchContains, self.cased), nil
}

type endswith struct {
	cased bool
}

func (self endswith) Matches(
	ctx context.Context, scope types.Scope,
	actual, expected any) (bool, error) {
	// The Sigma spec defines that by default comparisons are
	// case-insensitive unless the cased modifier is present.
	return matchString(actual, coerceString(expected), matchEndsWith, self.cased), nil
}

type startswith struct {
	cased bool
}

func (self startswith) Matches(
	ctx context.Context, scope types.Scope,
	actual, expected any) (bool, error) {
	// The Sigma spec defines that by default comparisons are
	// case-insensitive unless the cased modifier is present.
	return matchString(actual, coerceString(expected), matchStartsWith, self.cased), nil
}

// windashRegex finds the characters that windash expands, the same
// way pySigma does: a "-" or "/" that is not preceded by a word
// character and is followed by one. In "-param-name" only the first
// dash is expanded.
var windashRegex = regexp.MustCompile(`\B[-/]\b`)

// Every expanded character is replaced by each of these.
var windashChars = []string{"-", "/", "–", "—", "―"}

// pySigma rejects values with more expanded characters than this.
const windashMaxExpanded = 3

// windashVariants returns all permutations of the expanded characters
// in value, including value itself.
func windashVariants(value string) ([]string, error) {
	locs := windashRegex.FindAllStringIndex(value, -1)
	if len(locs) > windashMaxExpanded {
		return nil, fmt.Errorf(
			"windash modifier expands at most %d dash occurrences in one value",
			windashMaxExpanded)
	}

	variants := []string{""}
	last := 0
	for _, loc := range locs {
		prefix := value[last:loc[0]]
		next := make([]string, 0, len(variants)*len(windashChars))
		for _, v := range variants {
			for _, c := range windashChars {
				next = append(next, v+prefix+c)
			}
		}
		variants = next
		last = loc[1]
	}

	for i := range variants {
		variants[i] += value[last:]
	}
	return variants, nil
}

// windashComparator applies windash to the expected value and then
// asks the wrapped comparator about each variant, so the variants get
// the same case insensitive and wildcard matching as the original
// value. It is used no matter where windash appears in the modifier
// list (Sigma rules usually write contains|windash).
type windashComparator struct {
	comp Comparator
}

type windashResult struct {
	variants []string
	err      error
}

// The variants only depend on the rule's value, so they are cached
// like the compiled patterns in getPattern.
var (
	windashMu    sync.Mutex
	windashCache = make(map[string]windashResult)
)

func getWindashVariants(value string) ([]string, error) {
	windashMu.Lock()
	res, pres := windashCache[value]
	windashMu.Unlock()
	if pres {
		return res.variants, res.err
	}

	variants, err := windashVariants(value)

	windashMu.Lock()
	if len(windashCache) >= maxPatternCache {
		windashCache = make(map[string]windashResult)
	}
	windashCache[value] = windashResult{variants: variants, err: err}
	windashMu.Unlock()

	return variants, err
}

func (self windashComparator) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {
	variants, err := getWindashVariants(coerceString(expected))
	if err != nil {
		return false, err
	}
	for _, v := range variants {
		matched, err := self.comp.Matches(ctx, scope, actual, v)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

type cidr struct{}

func (cidr) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {
	_, cidr, err := net.ParseCIDR(coerceString(expected))
	if err != nil {
		return false, err
	}

	ip := net.ParseIP(coerceString(actual))
	return cidr.Contains(ip), nil
}

type gt struct{}

func (gt) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {

	return scope.Gt(actual, expected), nil
}

type gte struct{}

func (gte) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {

	return scope.Gt(actual, expected) ||
		scope.Eq(actual, expected), nil
}

type lt struct{}

func (lt) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {

	return scope.Lt(actual, expected), nil
}

type lte struct{}

func (lte) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {
	return scope.Lt(actual, expected) ||
		scope.Eq(actual, expected), nil
}

func coerceString(in interface{}) string {
	switch t := in.(type) {
	case string:
		return t
	case *string:
		return *t
	default:
		return fmt.Sprintf("%v", in)
	}
}

// FieldRef is not a real modifier: the values of the rule are names of
// fields of the event and are replaced by the values of those fields
// before the remaining modifiers compare them to the field. See
// ResolveFieldRef.
const FieldRef = "fieldref"

// Exists tests whether a field is present or absent in an event
// regardless of its value (Sigma v2.0). See ResolveExists.
const Exists = "exists"

// ResolveExists validates the modifier list and expected value for
// the Sigma v2.0 `exists` modifier. Per the Sigma specification,
// `exists` can not be combined with any other modifier and requires
// a single boolean value (`true` or `false`).
func ResolveExists(modifiers []string, expected []any) (bool, error) {
	if len(modifiers) != 1 || modifiers[0] != Exists {
		return false, fmt.Errorf("modifier exists can not be combined with other modifiers")
	}
	if len(expected) != 1 {
		return false, fmt.Errorf("modifier exists requires a single boolean value")
	}
	want, ok := expected[0].(bool)
	if !ok {
		return false, fmt.Errorf("modifier exists requires a boolean value, got %T", expected[0])
	}
	return want, nil
}

type existsModifier struct{}

func (existsModifier) Modify(
	ctx context.Context, scope types.Scope,
	values []any, expected []any) ([]any, []any, error) {
	want, err := ResolveExists([]string{Exists}, expected)
	if err != nil {
		return nil, expected, err
	}
	present := false
	for _, v := range values {
		if !utils.IsNil(v) {
			present = true
			break
		}
	}
	return []any{present == want}, expected, nil
}

// The modifiers that can follow fieldref. The string comparisons
// treat the values as literals, as they come from an event and not
// from the rule.
var fieldRefStringModifiers = map[string]bool{
	"contains": true, "startswith": true, "endswith": true, "all": true, "cased": true,
}

var fieldRefNumericModifiers = map[string]bool{
	"gt": true, "gte": true, "lt": true, "lte": true,
}

var casedIncompatibleModifiers = map[string]bool{
	"re": true, "cidr": true, "gt": true, "gte": true, "lt": true, "lte": true, "vql": true,
}

// ResolveFieldRef checks the modifiers that go with fieldref and
// returns a function that makes a value read from the event usable
// as an expected value. The string comparisons would otherwise
// interpret the wildcards and escapes of a rule in the value of the
// event.
func ResolveFieldRef(modifiers []string) (func(value any) any, error) {
	numeric := false
	has_cased := false
	for _, m := range modifiers {
		switch {
		case m == FieldRef, m == Neq:
		case m == "cased":
			has_cased = true
		case fieldRefNumericModifiers[m]:
			numeric = true
		case fieldRefStringModifiers[m]:
		default:
			return nil, fmt.Errorf(
				"modifier %s can not be combined with fieldref", m)
		}
	}

	if numeric && has_cased {
		return nil, fmt.Errorf(
			"modifier cased can not be combined with numeric comparison")
	}

	if numeric {
		return func(value any) any { return value }, nil
	}

	return func(value any) any {
		str, ok := value.(string)
		if !ok {
			return value
		}
		return escapeWildcards(str)
	}, nil
}

func resolveValueModifier(name string, cased bool) (ValueModifier, bool) {
	if cased {
		switch name {
		case "endswith":
			return AnyComparator{endswith{cased: true}}, true
		case "endswith_all":
			return AllComparator{endswith{cased: true}}, true
		case "startswith":
			return AnyComparator{startswith{cased: true}}, true
		case "startswith_all":
			return AllComparator{startswith{cased: true}}, true
		case "contains":
			return AnyComparator{contains{cased: true}}, true
		case "contains_all":
			return AllComparator{contains{cased: true}}, true
		case "all":
			return AllComparator{defaultModifier{cased: true}}, true
		}
	}
	modifier, pres := ValueModifiers[name]
	return modifier, pres
}

func GetModifiers(modifiers []string) (res []ValueModifier, err error) {
	for _, m := range modifiers {
		if m == Exists {
			if len(modifiers) != 1 {
				return nil, fmt.Errorf("modifier exists can not be combined with other modifiers")
			}
			return []ValueModifier{existsModifier{}}, nil
		}
	}

	// windash and cased change how the comparator matches, and `neq`
	// negates the outcome of the comparison, so they apply regardless
	// of where they appear in the modifier list.
	use_windash := false
	use_cased := false
	use_neq := false
	filtered := make([]string, 0, len(modifiers))
	for _, m := range modifiers {
		switch m {
		case "windash":
			use_windash = true
			continue
		case "cased":
			use_cased = true
			continue
		case Neq:
			use_neq = true
			continue
		case FieldRef:
			// Handled by the evaluator, see FieldRef.
			continue
		}
		filtered = append(filtered, m)
	}
	modifiers = filtered

	for i := 0; i < len(modifiers); i++ {
		modifier_name := modifiers[i]
		if use_cased && casedIncompatibleModifiers[modifier_name] {
			return nil, fmt.Errorf("modifier %s can not be combined with cased", modifier_name)
		}

		// "all" is not a real modifier it just influences some
		// previous modifiers. Detect "contains" followed by all and
		// handle it specially.
		switch modifier_name {

		// re can be followed by the regex flags i, m and s, and
		// by "all", in any order.
		case "re":
			flags := ""
			all := false
		flag_loop:
			for i+1 < len(modifiers) {
				switch next := modifiers[i+1]; next {
				case "i", "m", "s":
					if !strings.Contains(flags, next) {
						flags += next
					}
				case "all":
					all = true
				default:
					break flag_loop
				}
				i++
			}

			if all {
				res = append(res, AllComparator{comp: re{flags: flags}})
			} else {
				res = append(res, AnyComparator{comp: re{flags: flags}})
			}
			continue

		// Only the following can have "all" follow
		case "contains", "endswith", "startswith":
			if i+1 < len(modifiers) && modifiers[i+1] == "all" {
				modifier_name += "_all"
				i++
			}
		}

		modifier, pres := resolveValueModifier(modifier_name, use_cased)
		if !pres {
			return nil, fmt.Errorf("unknown modifier %s", modifier_name)
		}
		res = append(res, modifier)
	}

	// If no modifiers are specified we use the default one.
	if len(res) == 0 {
		res = append(res, AnyComparator{defaultModifier{cased: use_cased}})
	}

	if use_windash {
		for i, m := range res {
			switch t := m.(type) {
			case AnyComparator:
				res[i] = AnyComparator{comp: windashComparator{comp: t.comp}}
			case AllComparator:
				res[i] = AllComparator{comp: windashComparator{comp: t.comp}}
			}
		}
	}

	// `neq` negates the result of all the other modifiers, so it must
	// come last.
	if use_neq {
		res = append(res, negate{})
	}

	return res, nil
}
