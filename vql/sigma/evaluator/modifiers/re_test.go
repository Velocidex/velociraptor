package modifiers

import (
	"context"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

func TestSigmaRegexFlags(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	for _, c := range []struct {
		modifiers []string
		expected  []any
		actual    string
		match     bool
	}{
		// re|i is accepted (plain re is already case insensitive here).
		{[]string{"re", "i"}, []any{`get-content`}, "Get-Content x", true},

		// re|s lets . match a newline, plain re does not.
		{[]string{"re", "s"}, []any{`x.second`}, "x\nsecond", true},
		{[]string{"re"}, []any{`x.second`}, "x\nsecond", false},

		// re|m makes ^ and $ match at line boundaries.
		{[]string{"re", "m"}, []any{`^second$`}, "first\nsecond", true},
		{[]string{"re"}, []any{`^second$`}, "first\nsecond", false},

		// Flags combine, and "all" can come before or after them.
		{[]string{"re", "i", "s"}, []any{`A.B`}, "a\nb", true},
		{[]string{"re", "i", "all"}, []any{`foo`, `bar`}, "FOO bar", true},
		{[]string{"re", "all", "i"}, []any{`foo`, `baz`}, "FOO bar", false},
	} {
		mods, err := GetModifiers(c.modifiers)
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
		}

		value := []any{c.actual}
		expected := c.expected
		for _, m := range mods {
			value, expected, err = m.Modify(ctx, scope, value, expected)
			if err != nil {
				t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
			}
		}

		matched := len(value) > 0 && value[0] == true
		if matched != c.match {
			t.Errorf("%v %v on %q: got %v, want %v",
				c.modifiers, c.expected, c.actual, matched, c.match)
		}
	}

	// Unknown modifiers after re are still rejected.
	if _, err := GetModifiers([]string{"re", "x"}); err == nil {
		t.Errorf("expected an error for re|x")
	}
}
