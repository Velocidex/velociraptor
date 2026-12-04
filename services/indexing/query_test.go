package indexing

import (
	"strings"
	"testing"
	"time"

	"www.velocidex.com/golang/velociraptor/vtesting/assert"
)

// Render the parsed query in a canonical form for comparison.
func renderCompoundQuery(query *compoundQuery) string {
	if query == nil {
		return "<simple>"
	}

	groups := []string{}
	for _, group := range query.Groups {
		terms := []string{}
		for _, term := range group {
			rendered := "[" + term.Operator + "|" + term.Value + "]"
			if term.Negated {
				rendered = "!" + rendered
			}
			terms = append(terms, rendered)
		}
		groups = append(groups, strings.Join(terms, " & "))
	}
	return strings.Join(groups, " || ")
}

func TestParseCompoundQuery(t *testing.T) {
	custom_verbs := []string{"dept"}

	for _, testcase := range []struct {
		query    string
		expected string
	}{
		// Single term queries are handled by the regular search.
		{"", "<simple>"},
		{"   ", "<simple>"},
		{"all", "<simple>"},
		{"desktop", "<simple>"},
		{"host:desktop*", "<simple>"},
		{"label:", "<simple>"},
		{"label:none", "<simple>"},
		{"C.1234", "<simple>"},
		{"dept:lawyers", "<simple>"},
		{"recent:admin", "<simple>"},

		// Terms may contain spaces and lower case keywords.
		{"label:My Label", "<simple>"},
		{"label:rock and roll", "<simple>"},
		{"label:either or", "<simple>"},

		// NOT is only a keyword at the start of a term.
		{"label:DO NOT TOUCH", "<simple>"},

		// Attribute filters always go through the compound search.
		{"os:windows", "[os|windows]"},
		{"last_seen:>7d", "[last_seen|>7d]"},
		{"version:<0.76.0", "[version|<0.76.0]"},
		{"first_seen:<1h", "[first_seen|<1h]"},

		// Boolean combinations
		{"label:Servers AND os:windows",
			"[label|Servers] & [os|windows]"},
		{"label:a AND label:b AND label:c",
			"[label|a] & [label|b] & [label|c]"},
		{"label:a OR label:b",
			"[label|a] || [label|b]"},
		{"NOT label:a", "![label|a]"},
		{"label:a AND NOT label:b",
			"[label|a] & ![label|b]"},
		{"NOT label:a AND NOT label:b",
			"![label|a] & ![label|b]"},

		// AND binds tighter than OR
		{"label:a AND os:linux OR host:dc* AND NOT label:b",
			"[label|a] & [os|linux] || [host|dc*] & ![label|b]"},

		// Bare terms, client ids and the all keyword
		{"desktop* AND all", "[|desktop*] & [all|]"},
		{"C.1234 OR C.5678", "[client|C.1234] || [client|C.5678]"},

		// Terms with spaces inside a compound query.
		{"label:My Label AND label:DO NOT TOUCH",
			"[label|My Label] & [label|DO NOT TOUCH]"},

		// Extra whitespace is ignored.
		{"  label:a   AND   NOT   label:b  ",
			"[label|a] & ![label|b]"},
	} {
		query, err := parseCompoundQuery(testcase.query, custom_verbs)
		assert.NoError(t, err, testcase.query)
		assert.Equal(t, testcase.expected,
			renderCompoundQuery(query), testcase.query)
	}

	// The raw term is a valid single term query.
	query, err := parseCompoundQuery(
		"NOT label:My  Label AND host:foo", custom_verbs)
	assert.NoError(t, err)
	assert.Equal(t, "label:My Label", query.Groups[0][0].Raw)
	assert.Equal(t, "host:foo", query.Groups[0][1].Raw)

	// Custom indexed metadata takes precedence over the attribute
	// filters of the same name.
	query, err = parseCompoundQuery("os:windows", []string{"os"})
	assert.NoError(t, err)
	assert.Equal(t, "<simple>", renderCompoundQuery(query))

	for _, invalid_query := range []string{
		"AND",
		"OR",
		"NOT",
		"label:a AND",
		"label:a OR",
		"AND label:a",
		"label:a AND AND label:b",
		"label:a AND OR label:b",
		"label:a AND NOT",
		"NOT NOT label:a",
		"label:a OR NOT",
	} {
		_, err := parseCompoundQuery(invalid_query, custom_verbs)
		assert.Error(t, err, invalid_query)
	}
}

func TestSplitTrailingTerm(t *testing.T) {
	for _, testcase := range []struct {
		query string
		head  string
		tail  string
	}{
		{"", "", ""},
		{"lab", "", "lab"},
		{"label:My Label", "", "label:My Label"},
		{"label:DO NOT TOUCH", "", "label:DO NOT TOUCH"},
		{"label:a AND ", "label:a AND ", ""},
		{"label:a AND", "label:a AND ", ""},
		{"label:a AND ho", "label:a AND ", "ho"},
		{"label:a AND NOT ho", "label:a AND NOT ", "ho"},
		{"label:a OR label:b AND os:w", "label:a OR label:b AND ", "os:w"},
		{"NOT lab", "NOT ", "lab"},
		{"label:a AND label:DO NOT", "label:a AND ", "label:DO NOT"},
	} {
		head, tail := splitTrailingTerm(testcase.query)
		assert.Equal(t, testcase.head, head, testcase.query)
		assert.Equal(t, testcase.tail, tail, testcase.query)
	}
}

func TestSuggestAttributeTerms(t *testing.T) {
	assert.Equal(t, []string{"os:windows", "os:linux", "os:darwin"},
		suggestAttributeTerms("os:"))
	assert.Equal(t, []string{"os:windows"}, suggestAttributeTerms("os:W"))
	assert.Equal(t, []string{}, suggestAttributeTerms("last_seen:"))
}

func TestParseSearchDuration(t *testing.T) {
	for _, testcase := range []struct {
		value    string
		expected time.Duration
	}{
		{"30s", 30 * time.Second},
		{"15m", 15 * time.Minute},
		{"24h", 24 * time.Hour},
		{"1h30m", 90 * time.Minute},
		{"7d", 7 * 24 * time.Hour},
		{"0.5d", 12 * time.Hour},
		{"2w", 14 * 24 * time.Hour},
	} {
		duration, err := parseSearchDuration(testcase.value)
		assert.NoError(t, err, testcase.value)
		assert.Equal(t, testcase.expected, duration, testcase.value)
	}

	for _, invalid := range []string{
		"", "7", "d", "7y", "-7d", "0d", "0s", "-1h", "yesterday",
	} {
		_, err := parseSearchDuration(invalid)
		assert.Error(t, err, invalid)
	}
}

// A string comparison is enough for these tests. The indexer uses
// utils.CompareVersions().
func compareVersionsForTest(v, w string) int {
	return strings.Compare(v, w)
}

func TestAttributeMatcher(t *testing.T) {
	now := time.Unix(1700000000, 0)

	micro := func(age time.Duration) uint64 {
		return uint64(now.Add(-age).UnixNano() / 1000)
	}
	seconds := func(age time.Duration) uint64 {
		return uint64(now.Add(-age).Unix())
	}

	windows_client := &clientAttributes{
		System:      "windows",
		Version:     "0.75.3",
		LastSeenAt:  micro(10 * time.Minute),
		FirstSeenAt: seconds(100 * 24 * time.Hour),
	}

	linux_client := &clientAttributes{
		System:      "linux",
		Version:     "0.76.1",
		LastSeenAt:  micro(40 * 24 * time.Hour),
		FirstSeenAt: seconds(2 * 24 * time.Hour),
	}

	// A client which was never seen and did not report anything.
	unknown_client := &clientAttributes{}

	for _, testcase := range []struct {
		operator string
		value    string
		windows  bool
		linux    bool
		unknown  bool
	}{
		{"os", "windows", true, false, false},
		{"os", "Windows", true, false, false},
		{"os", "win*", true, false, false},
		{"os", "win", false, false, false},
		{"os", "*", true, true, true},
		{"os", "[lw]in*", true, true, false},

		{"version", "0.75.3", true, false, false},
		{"version", "0.75.*", true, false, false},
		{"version", "0.7?.*", true, true, false},
		{"version", "<0.76.0", true, false, false},
		{"version", "<=0.75.3", true, false, false},
		{"version", ">0.75.3", false, true, false},
		{"version", ">=0.75.3", true, true, false},
		{"version", "=0.76.1", false, true, false},
		{"version", "< 0.76.0", true, false, false},

		// Seen in the last hour
		{"last_seen", "<1h", true, false, false},

		// Not seen for a month. Clients that were never seen match.
		{"last_seen", ">30d", false, true, true},
		{"last_seen", ">5m", true, true, true},
		{"last_seen", "<8w", true, true, false},

		// Recently enrolled.
		{"first_seen", "<7d", false, true, false},
		{"first_seen", ">7d", true, false, true},
	} {
		matcher, err := newAttributeMatcher(
			testcase.operator, testcase.value, now, compareVersionsForTest)
		name := testcase.operator + ":" + testcase.value
		assert.NoError(t, err, name)
		assert.Equal(t, testcase.windows, matcher(windows_client), name)
		assert.Equal(t, testcase.linux, matcher(linux_client), name)
		assert.Equal(t, testcase.unknown, matcher(unknown_client), name)
	}

	for _, testcase := range []struct {
		operator string
		value    string
	}{
		{"os", ""},
		{"os", "[a"},
		{"version", ""},
		{"version", "<"},
		{"version", "[a"},
		{"last_seen", ""},
		{"last_seen", "7d"},
		{"last_seen", "<"},
		{"last_seen", ">yesterday"},
		{"first_seen", "=7d"},
		{"unknown", "foo"},
	} {
		_, err := newAttributeMatcher(
			testcase.operator, testcase.value, now, compareVersionsForTest)
		assert.Error(t, err, testcase.operator+":"+testcase.value)
	}
}
