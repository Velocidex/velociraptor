package modifiers

import (
	"regexp"
	"strings"
	"sync"

	"www.velocidex.com/golang/velociraptor/utils"
)

// Sigma string values may contain the wildcards `*` (any sequence of
// characters, including none) and `?` (exactly one character). A
// backslash escapes a following `*`, `?` or backslash, so `\*` is a
// literal asterisk and `\\` a single backslash. A backslash before
// any other character is a plain backslash, so Windows paths like
// `C:\Windows\` can be written without escaping.
//
// Plain string comparisons are case insensitive unless the cased
// modifier is set.
//
// See the "Wildcards" and "Escaping" sections of the Sigma
// specification.

type matchMode int

const (
	matchExact matchMode = iota
	matchContains
	matchStartsWith
	matchEndsWith
)

// Escape the characters that are special in a Sigma string so it
// matches literally.
func escapeWildcards(value string) string {
	var sb strings.Builder
	for _, c := range value {
		if c == '\\' || c == '*' || c == '?' {
			sb.WriteRune('\\')
		}
		sb.WriteRune(c)
	}
	return sb.String()
}

type sigmaPattern struct {
	// The unescaped value (in lower case unless cased is true). Used
	// when the value has no wildcards.
	literal string
	cased   bool

	// Set when the value has wildcards.
	re *regexp.Regexp
}

func (self *sigmaPattern) Matches(actual string, mode matchMode) bool {
	if self.re != nil {
		return self.re.MatchString(actual)
	}

	if !self.cased {
		actual = strings.ToLower(actual)
	}
	switch mode {
	case matchContains:
		return strings.Contains(actual, self.literal)
	case matchStartsWith:
		return strings.HasPrefix(actual, self.literal)
	case matchEndsWith:
		return strings.HasSuffix(actual, self.literal)
	default:
		return actual == self.literal
	}
}

// Matches a string value from a rule against an event value. Missing
// or null event values never match a string.
func matchString(actual any, expected string, mode matchMode, cased bool) bool {
	if utils.IsNil(actual) {
		return false
	}
	return getPattern(expected, mode, cased).Matches(coerceString(actual), mode)
}

type patternKey struct {
	value string
	mode  matchMode
	cased bool
}

// Rules are evaluated against every event so compiled patterns are
// cached. The values come from the rules so the cache stays small,
// but cap it anyway in case rules are reloaded many times.
const maxPatternCache = 50000

var (
	patternMu    sync.Mutex
	patternCache = make(map[patternKey]*sigmaPattern)
)

func getPattern(value string, mode matchMode, cased bool) *sigmaPattern {
	key := patternKey{value: value, mode: mode, cased: cased}

	patternMu.Lock()
	pattern, pres := patternCache[key]
	patternMu.Unlock()
	if pres {
		return pattern
	}

	pattern = compilePattern(value, mode, cased)

	patternMu.Lock()
	if len(patternCache) >= maxPatternCache {
		patternCache = make(map[patternKey]*sigmaPattern)
	}
	patternCache[key] = pattern
	patternMu.Unlock()

	return pattern
}

func compilePattern(value string, mode matchMode, cased bool) *sigmaPattern {
	literal := &strings.Builder{}
	expr := &strings.Builder{}
	has_wildcard := false

	runes := []rune(value)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch c {
		case '*':
			has_wildcard = true
			expr.WriteString(".*")
			continue

		case '?':
			has_wildcard = true
			expr.WriteString(".")
			continue

		case '\\':
			if i+1 < len(runes) {
				switch runes[i+1] {
				case '*', '?', '\\':
					i++
					c = runes[i]
				}
			}
		}

		literal.WriteRune(c)
		expr.WriteString(regexp.QuoteMeta(string(c)))
	}

	literalStr := literal.String()
	if !cased {
		literalStr = strings.ToLower(literalStr)
	}

	if !has_wildcard {
		return &sigmaPattern{literal: literalStr, cased: cased}
	}

	prefix, suffix := "^", "$"
	switch mode {
	case matchContains:
		prefix, suffix = "", ""
	case matchStartsWith:
		suffix = ""
	case matchEndsWith:
		prefix = ""
	}

	// (?s) lets wildcards span newlines in multi line fields.
	flags := "(?is)"
	if cased {
		flags = "(?s)"
	}
	re, err := regexp.Compile(flags + prefix + "(?:" + expr.String() + ")" + suffix)
	if err != nil {
		// Can not happen since all literals are quoted, but fall
		// back to a plain comparison just in case.
		return &sigmaPattern{literal: literalStr, cased: cased}
	}

	return &sigmaPattern{re: re, cased: cased}
}
