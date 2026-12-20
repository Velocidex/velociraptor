package modifiers

import (
	"context"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

func TestSigmaNeqModifier(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	for _, c := range []struct {
		modifiers []string
		expected  []any
		actual    []any
		match     bool
	}{
		// Standalone `neq` is the negation of an exact match, case
		// insensitive like the default comparison.
		{[]string{"neq"}, []any{"admin"}, []any{"guest"}, true},
		{[]string{"neq"}, []any{"admin"}, []any{"admin"}, false},
		{[]string{"neq"}, []any{"admin"}, []any{"ADMIN"}, false},

		// A list of values is combined in AND: the field must differ
		// from every value.
		{[]string{"neq"}, []any{"a", "b"}, []any{"c"}, true},
		{[]string{"neq"}, []any{"a", "b"}, []any{"b"}, false},

		// Numbers, including integers encoded as strings in the event.
		{[]string{"neq"}, []any{4624}, []any{4625}, true},
		{[]string{"neq"}, []any{4624}, []any{"4624"}, false},

		// Wildcards keep their meaning.
		{[]string{"neq"}, []any{"*.exe"}, []any{"notepad.exe"}, false},
		{[]string{"neq"}, []any{"*.exe"}, []any{"script.ps1"}, true},

		// Negates the other modifiers, wherever `neq` appears.
		{[]string{"contains", "neq"}, []any{"evil"}, []any{"run EvilProc"}, false},
		{[]string{"neq", "contains"}, []any{"evil"}, []any{"run goodproc"}, true},
		{[]string{"contains", "all", "neq"}, []any{"alpha", "beta"}, []any{"alpha beta"}, false},
		{[]string{"contains", "all", "neq"}, []any{"alpha", "beta"}, []any{"alpha gamma"}, true},
		{[]string{"cased", "neq"}, []any{"Admin"}, []any{"admin"}, true},
		{[]string{"cased", "neq"}, []any{"Admin"}, []any{"Admin"}, false},
		{[]string{"gt", "neq"}, []any{10}, []any{5}, true},
		{[]string{"gt", "neq"}, []any{10}, []any{20}, false},
		{[]string{"windash", "contains", "neq"}, []any{" -decode "}, []any{"certutil /decode a b"}, false},

		// A field with several values matches only if none of them
		// matches.
		{[]string{"neq"}, []any{"a"}, []any{"b", "c"}, true},
		{[]string{"neq"}, []any{"a"}, []any{"b", "a"}, false},

		// A missing field has no value equal to the expected set.
		{[]string{"neq"}, []any{"a"}, nil, true},
	} {
		mods, err := GetModifiers(c.modifiers)
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
		}

		value := c.actual
		expected := c.expected
		for _, m := range mods {
			value, expected, err = m.Modify(ctx, scope, value, expected)
			if err != nil {
				t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
			}
		}

		matched := len(value) > 0 && value[0] == true
		if matched != c.match {
			t.Errorf("%v %v on %v: got %v, want %v",
				c.modifiers, c.expected, c.actual, matched, c.match)
		}
	}
}

func TestSigmaNeqWithFieldRef(t *testing.T) {
	if _, err := ResolveFieldRef([]string{"fieldref", "neq"}); err != nil {
		t.Fatalf("fieldref with neq: unexpected error: %v", err)
	}
	if _, err := ResolveFieldRef([]string{"fieldref", "gt", "neq"}); err != nil {
		t.Fatalf("fieldref with gt and neq: unexpected error: %v", err)
	}
}
