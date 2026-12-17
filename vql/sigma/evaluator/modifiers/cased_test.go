package modifiers

import (
	"context"
	"encoding/base64"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

func TestSigmaCasedModifierChain(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	encodedSecret := base64.StdEncoding.EncodeToString([]byte("SecretToken"))

	for _, c := range []struct {
		modifiers []string
		expected  []any
		actual    string
		match     bool
	}{
		// Standalone cased requires exact case match.
		{[]string{"cased"}, []any{"Admin"}, "Admin", true},
		{[]string{"cased"}, []any{"Admin"}, "admin", false},

		// Works before or after string comparators and with all.
		{[]string{"contains", "cased"}, []any{"Evil"}, "Run EvilProc", true},
		{[]string{"contains", "cased"}, []any{"Evil"}, "Run evilproc", false},
		{[]string{"cased", "contains"}, []any{"Evil"}, "Run EvilProc", true},
		{[]string{"cased", "contains"}, []any{"Evil"}, "Run evilproc", false},
		{[]string{"contains", "all", "cased"}, []any{"Alpha", "Beta"}, "Alpha Beta", true},
		{[]string{"contains", "all", "cased"}, []any{"Alpha", "Beta"}, "Alpha beta", false},
		{[]string{"contains", "cased", "all"}, []any{"Alpha", "Beta"}, "Alpha Beta", true},
		{[]string{"contains", "cased", "all"}, []any{"Alpha", "Beta"}, "Alpha beta", false},
		{[]string{"cased", "all"}, []any{"Foo", "Foo"}, "Foo", true},
		{[]string{"cased", "all"}, []any{"Foo", "foo"}, "Foo", false},

		// startswith and endswith with wildcards.
		{[]string{"startswith", "cased"}, []any{"/Tmp/Run*"}, "/Tmp/Runner", true},
		{[]string{"startswith", "cased"}, []any{"/Tmp/Run*"}, "/tmp/runner", false},
		{[]string{"endswith", "cased"}, []any{".Bin"}, "payload.Bin", true},
		{[]string{"endswith", "cased"}, []any{".Bin"}, "payload.bin", false},

		// Combines with windash in any order.
		{[]string{"contains", "windash", "cased"}, []any{" -Decode "}, "certutil /Decode a b", true},
		{[]string{"contains", "windash", "cased"}, []any{" -Decode "}, "certutil /decode a b", false},
		{[]string{"cased", "windash"}, []any{"Sysmon -U"}, "Sysmon /U", true},
		{[]string{"cased", "windash"}, []any{"Sysmon -U"}, "sysmon /u", false},

		// Combines with base64.
		{[]string{"base64", "contains", "cased"}, []any{"SecretToken"}, "cmd " + encodedSecret, true},
		{[]string{"base64", "contains", "cased"}, []any{"SecretToken"}, "cmd " + "u" + encodedSecret[1:], false},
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

func TestSigmaCasedRejectsIncompatibleModifiers(t *testing.T) {
	for _, invalid := range [][]string{
		{"re", "cased"},
		{"cased", "re"},
		{"re", "i", "cased"},
		{"gt", "cased"},
		{"gte", "cased"},
		{"lt", "cased"},
		{"lte", "cased"},
		{"cidr", "cased"},
		{"vql", "cased"},
	} {
		if _, err := GetModifiers(invalid); err == nil {
			t.Errorf("expected error for incompatible modifiers %v, got nil", invalid)
		}
	}

	if _, err := ResolveFieldRef([]string{"fieldref", "gt", "cased"}); err == nil {
		t.Errorf("expected ResolveFieldRef error for numeric+cased combination")
	}
}
