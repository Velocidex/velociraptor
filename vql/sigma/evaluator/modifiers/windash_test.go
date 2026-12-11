package modifiers

import (
	"context"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

func TestSigmaWindash(t *testing.T) {
	for _, c := range []struct {
		value   string
		count   int
		include []string
		exclude []string
	}{
		// A value that starts with a dash or slash is expanded both ways.
		{"-s", 5, []string{"-s", "/s", "–s", "—s", "―s"}, nil},
		{"/decode ", 5, []string{"/decode ", "-decode "}, nil},
		{" /create ", 5, []string{" /create ", " -create "}, nil},

		// Only a dash that does not follow a word character is expanded.
		{"-param-name", 5, []string{"/param-name"}, []string{"-param/name"}},
		{"a-b", 1, []string{"a-b"}, []string{"a/b"}},

		// Several dashes are expanded independently.
		{" -s -i cmd", 25, []string{" -s -i cmd", " /s /i cmd", " -s /i cmd", " /s -i cmd"}, nil},

		// Values without dashes are unchanged.
		{"cmd.exe", 1, []string{"cmd.exe"}, nil},
	} {
		got, err := windashVariants(c.value)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", c.value, err)
		}
		if len(got) != c.count {
			t.Errorf("%q: got %d variants, want %d: %q", c.value, len(got), c.count, got)
		}
		set := map[string]bool{}
		for _, v := range got {
			set[v] = true
		}
		for _, v := range c.include {
			if !set[v] {
				t.Errorf("%q: missing variant %q", c.value, v)
			}
		}
		for _, v := range c.exclude {
			if set[v] {
				t.Errorf("%q: unexpected variant %q", c.value, v)
			}
		}
	}

	// Like pySigma, more than three expanded dashes is an error.
	if _, err := windashVariants("-a -b -c -d"); err == nil {
		t.Errorf("expected an error for four expanded dashes")
	}
}

// windash applies to the comparator wherever it appears in the
// modifier list, keeping case insensitive and wildcard matching.
func TestSigmaWindashModifierChain(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	for _, c := range []struct {
		modifiers []string
		expected  []any
		actual    string
		match     bool
	}{
		// Sigma rules usually write contains|windash.
		{[]string{"contains", "windash"}, []any{" -decode "}, "certutil /decode a b", true},
		{[]string{"windash", "contains"}, []any{" -decode "}, "certutil /decode a b", true},
		{[]string{"contains", "windash"}, []any{"-s"}, "cmd /c dir c: /b /s .docx", true},
		{[]string{"contains", "windash"}, []any{" /create "}, "schtasks -create -tn x", true},
		{[]string{"endswith", "windash"}, []any{" -u"}, "Sysmon64.exe /u", true},
		{[]string{"windash"}, []any{"sysmon64.exe -u"}, "Sysmon64.exe /u", true},

		// Still case insensitive and still honoring wildcards.
		{[]string{"contains", "windash"}, []any{" -DECODE "}, "certutil /decode a b", true},
		{[]string{"contains", "windash"}, []any{" -e* JAB"}, "powershell /enc JABzAD0A", true},

		// contains|all|windash: every value must match, each through
		// any of its variants.
		{[]string{"contains", "all", "windash"}, []any{" -s", " -i"}, "psexec /s /i cmd", true},
		{[]string{"contains", "all", "windash"}, []any{" -s", " -x"}, "psexec /s /i cmd", false},

		// No false matches.
		{[]string{"contains", "windash"}, []any{" -decode "}, "certutil -encode a b", false},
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
}
