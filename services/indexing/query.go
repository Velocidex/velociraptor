package indexing

// Parsing of compound client search queries.
//
// A client search query normally consists of a single term
// (e.g. `label:Servers` or `host:desktop*`). Several terms may be
// combined into a compound query using the upper case keywords AND,
// OR and NOT:
//
//   label:Servers AND os:windows
//   label:Servers AND NOT label:Quarantine
//   host:dc* OR label:DomainControllers
//   os:linux AND last_seen:>30d
//
// * NOT applies to the single term that follows it.
// * AND binds tighter than OR, so `a AND b OR c` means `(a AND b) OR c`.
// * Keywords must be upper case and separated by whitespace. This
//   keeps existing single term queries (which may contain spaces)
//   working unchanged.
//
// The search index serves label:, host:, mac:, client: and custom
// indexed metadata. These attribute filters are checked against the
// client record instead:
//
//   os:windows            The operating system (windows, linux, darwin).
//                         May contain glob wildcards.
//   version:0.75.*        The version of the client. May contain glob
//                         wildcards, or a comparison: version:<0.76.0
//   last_seen:<1h         The client connected less than an hour ago.
//   last_seen:>30d        The client did not connect for over 30 days.
//   first_seen:<7d        The client enrolled less than a week ago.
//
// Durations accept the units s, m, h, d and w.
//
// This file parses queries and evaluates the attribute filters. The
// index lookups are in compound.go.

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	keywordAnd = "AND"
	keywordOr  = "OR"
	keywordNot = "NOT"
)

var (
	// Operators that are checked against the client record. The
	// search index does not hold these fields.
	attribute_verbs = []string{
		"os:",
		"version:",
		"last_seen:",
		"first_seen:",
	}

	// Suggestions offered when completing the os: operator.
	os_suggestions = []string{
		"os:windows",
		"os:linux",
		"os:darwin",
	}

	day_duration_regex = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([dw])$`)

	version_comparators = []string{"<=", ">=", "<", ">", "="}
)

// A single term in a compound query.
type queryTerm struct {
	// The term is preceded by NOT.
	Negated bool

	// The operator without the trailing colon (e.g. "label"). Bare
	// terms have an empty operator.
	Operator string

	// The part of the term following the operator.
	Value string

	// The term as it was typed (without the NOT keyword). This is a
	// valid single term query.
	Raw string
}

// A parsed compound query: A client matches when it matches all the
// terms in at least one of the groups.
type compoundQuery struct {
	Groups [][]queryTerm
}

func isAttributeOperator(operator string, custom_verbs []string) bool {
	// Custom indexed metadata takes precedence so we do not change
	// the meaning of existing queries.
	for _, verb := range custom_verbs {
		if verb == operator {
			return false
		}
	}

	for _, verb := range attribute_verbs {
		if verb == operator+":" {
			return true
		}
	}
	return false
}

// Parse the query into a compound query. Returns nil if the query is
// a simple single term query that should be handled by the regular
// search code.
func parseCompoundQuery(
	query string, custom_verbs []string) (*compoundQuery, error) {

	result := &compoundQuery{}
	group := []queryTerm{}
	words := []string{}
	negated := false
	is_compound := false

	// Terminate the current term and add it to the current group.
	flush := func() error {
		if len(words) == 0 {
			return errors.New("missing search term")
		}

		raw := strings.Join(words, " ")
		operator, value := splitIntoOperatorAndTerms(raw)
		if negated || isAttributeOperator(operator, custom_verbs) {
			is_compound = true
		}

		group = append(group, queryTerm{
			Negated:  negated,
			Operator: operator,
			Value:    value,
			Raw:      raw,
		})

		words = nil
		negated = false
		return nil
	}

	for _, word := range strings.Fields(query) {
		switch word {
		case keywordAnd, keywordOr:
			err := flush()
			if err != nil {
				return nil, fmt.Errorf(
					"Invalid search query: %w before %v", err, word)
			}
			is_compound = true

			if word == keywordOr {
				result.Groups = append(result.Groups, group)
				group = nil
			}

		case keywordNot:
			// NOT is only a keyword at the start of a term. This
			// allows terms to contain the word (e.g. a label like
			// `DO NOT TOUCH`).
			if len(words) > 0 {
				words = append(words, word)

			} else if negated {
				return nil, errors.New(
					"Invalid search query: repeated NOT")

			} else {
				negated = true
			}

		default:
			words = append(words, word)
		}
	}

	// The query is empty.
	if len(words) == 0 && !negated && !is_compound {
		return nil, nil
	}

	err := flush()
	if err != nil {
		return nil, fmt.Errorf("Invalid search query: %w", err)
	}
	result.Groups = append(result.Groups, group)

	if !is_compound {
		return nil, nil
	}

	return result, nil
}

// Split a partially typed query into the completed part and the
// trailing term that is still being typed. This is used to offer
// completions for the last term of a compound query.
//
// For example `label:foo AND NOT ho` gives `label:foo AND NOT ` and
// `ho`.
func splitTrailingTerm(query string) (head string, tail string) {
	words := strings.Fields(query)

	// Find the last keyword.
	last_keyword := -1
	for idx, word := range words {
		switch word {
		case keywordAnd, keywordOr:
			last_keyword = idx

		case keywordNot:
			// Only a keyword at the start of a term.
			if idx == last_keyword+1 {
				last_keyword = idx
			}
		}
	}

	if last_keyword < 0 {
		return "", strings.TrimSpace(query)
	}

	return strings.Join(words[:last_keyword+1], " ") + " ",
		strings.Join(words[last_keyword+1:], " ")
}

// Suggest completions for a partially typed attribute term.
func suggestAttributeTerms(term string) []string {
	result := []string{}
	term = strings.ToLower(term)

	for _, suggestion := range os_suggestions {
		if strings.HasPrefix(suggestion, term) {
			result = append(result, suggestion)
		}
	}
	return result
}

// The subset of the client record that attribute filters operate
// on.
type clientAttributes struct {
	// The operating system (e.g. windows, linux, darwin)
	System string

	// The version of the client.
	Version string

	// The time the client was last seen in microseconds since the
	// epoch.
	LastSeenAt uint64

	// The time the client was first seen in seconds since the epoch.
	FirstSeenAt uint64
}

type attributeMatcher func(attributes *clientAttributes) bool

// Build a matcher for an attribute term. The compare_versions
// function should return a negative number, 0 or a positive number
// when the first version is lower, equal or higher than the second.
func newAttributeMatcher(
	operator, value string,
	now time.Time,
	compare_versions func(v, w string) int) (attributeMatcher, error) {

	value = strings.TrimSpace(value)
	if value == "" {
		return nil, fmt.Errorf(
			"Invalid search query: %v: requires a value", operator)
	}

	switch operator {
	case "os":
		matcher, err := newGlobMatcher(value)
		if err != nil {
			return nil, fmt.Errorf("Invalid search query: os: %w", err)
		}

		return func(attributes *clientAttributes) bool {
			return matcher(attributes.System)
		}, nil

	case "version":
		for _, comparator := range version_comparators {
			if !strings.HasPrefix(value, comparator) {
				continue
			}

			version := strings.TrimSpace(strings.TrimPrefix(value, comparator))
			if version == "" {
				return nil, fmt.Errorf(
					"Invalid search query: version: expecting a "+
						"version after %v", comparator)
			}

			return func(attributes *clientAttributes) bool {
				// Clients that never reported a version can not
				// be compared.
				if attributes.Version == "" {
					return false
				}

				res := compare_versions(attributes.Version, version)
				switch comparator {
				case "<=":
					return res <= 0
				case ">=":
					return res >= 0
				case "<":
					return res < 0
				case ">":
					return res > 0
				default:
					return res == 0
				}
			}, nil
		}

		matcher, err := newGlobMatcher(value)
		if err != nil {
			return nil, fmt.Errorf("Invalid search query: version: %w", err)
		}

		return func(attributes *clientAttributes) bool {
			return matcher(attributes.Version)
		}, nil

	case "last_seen":
		older, age, err := parseAgeFilter(value)
		if err != nil {
			return nil, fmt.Errorf("Invalid search query: last_seen: %w", err)
		}

		return func(attributes *clientAttributes) bool {
			// Timestamp is in microseconds.
			return matchAge(now, older, age, time.Unix(
				int64(attributes.LastSeenAt/1000000),
				int64(attributes.LastSeenAt%1000000)*1000),
				attributes.LastSeenAt == 0)
		}, nil

	case "first_seen":
		older, age, err := parseAgeFilter(value)
		if err != nil {
			return nil, fmt.Errorf("Invalid search query: first_seen: %w", err)
		}

		return func(attributes *clientAttributes) bool {
			// Timestamp is in seconds.
			return matchAge(now, older, age,
				time.Unix(int64(attributes.FirstSeenAt), 0),
				attributes.FirstSeenAt == 0)
		}, nil
	}

	return nil, fmt.Errorf("Invalid search operator %v", operator)
}

// A case insensitive glob match. Without wildcards this is an exact
// match.
func newGlobMatcher(pattern string) (func(value string) bool, error) {
	pattern = strings.ToLower(pattern)

	// Reject a malformed pattern before the search starts.
	_, err := path.Match(pattern, "")
	if err != nil {
		return nil, fmt.Errorf("invalid pattern %v", pattern)
	}

	return func(value string) bool {
		matched, err := path.Match(pattern, strings.ToLower(value))
		return err == nil && matched
	}, nil
}

func matchAge(now time.Time,
	older bool, age time.Duration,
	timestamp time.Time, never bool) bool {

	// A client that was never seen is older than anything.
	if never {
		return older
	}

	actual_age := now.Sub(timestamp)
	if older {
		return actual_age > age
	}
	return actual_age < age
}

// Parse an age filter of the form <7d or >24h. Returns older=true
// when the filter selects ages larger than the duration.
func parseAgeFilter(value string) (older bool, age time.Duration, err error) {
	switch {
	case strings.HasPrefix(value, ">"):
		older = true

	case strings.HasPrefix(value, "<"):
		older = false

	default:
		return false, 0, fmt.Errorf(
			"expecting < or > followed by a duration (e.g. <24h or >7d), got %v",
			value)
	}

	age, err = parseSearchDuration(strings.TrimSpace(value[1:]))
	return older, age, err
}

// Parse a duration. In addition to the units supported by
// time.ParseDuration() we support days (d) and weeks (w).
func parseSearchDuration(value string) (time.Duration, error) {
	var result time.Duration

	m := day_duration_regex.FindStringSubmatch(value)
	if len(m) == 3 {
		number, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %v", value)
		}

		unit := 24 * time.Hour
		if m[2] == "w" {
			unit = 7 * 24 * time.Hour
		}
		result = time.Duration(number * float64(unit))

	} else {
		var err error
		result, err = time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf(
				"invalid duration %v (valid units are s, m, h, d, w)", value)
		}
	}

	if result <= 0 {
		return 0, fmt.Errorf("duration %v must be positive", value)
	}

	return result, nil
}
