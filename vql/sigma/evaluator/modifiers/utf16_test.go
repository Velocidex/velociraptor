package modifiers

import (
	"context"
	"encoding/base64"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

// The UTF-16 modifiers encode the expected value like pySigma does.
func TestSigmaUTF16Encoding(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	for _, c := range []struct {
		modifier string
		want     string
	}{
		{"wide", "p\x00i\x00n\x00g\x00"},
		{"utf16le", "p\x00i\x00n\x00g\x00"},
		{"utf16be", "\x00p\x00i\x00n\x00g"},
		{"utf16", "\xff\xfep\x00i\x00n\x00g\x00"},
	} {
		mods, err := GetModifiers([]string{c.modifier})
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", c.modifier, err)
		}

		_, expected, err := mods[0].Modify(ctx, scope, nil, []any{"ping"})
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", c.modifier, err)
		}
		if len(expected) != 1 || expected[0] != c.want {
			t.Errorf("%v: got %q, want %q", c.modifier, expected, c.want)
		}
	}
}

// The UTF-16 modifiers are usually followed by base64offset to find
// encoded command lines, e.g. powershell -EncodedCommand.
func TestSigmaUTF16ModifierChain(t *testing.T) {
	ctx := context.Background()
	scope := vfilter.NewScope()
	defer scope.Close()

	encode := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}

	little_endian := encode("I\x00E\x00X\x00 \x00p\x00i\x00n\x00g\x00")
	big_endian := encode("\x00I\x00E\x00X\x00 \x00p\x00i\x00n\x00g")
	with_bom := encode("\xff\xfep\x00i\x00n\x00g\x00")

	for _, c := range []struct {
		modifiers []string
		actual    string
		match     bool
	}{
		{[]string{"utf16le", "base64offset", "contains"}, little_endian, true},
		{[]string{"utf16be", "base64offset", "contains"}, big_endian, true},

		// The byte order has to match the data. For ASCII text big
		// endian data is little endian data shifted by one byte, so
		// the difference only shows at the edges of the data.
		{[]string{"utf16be", "base64offset", "contains"}, encode("p\x00i\x00n\x00g\x00"), false},
		{[]string{"utf16le", "base64offset", "contains"}, encode("\x00p\x00i\x00n\x00g"), false},

		// utf16 includes the byte order mark so only matches data
		// starting with it.
		{[]string{"utf16", "base64", "startswith"}, with_bom, true},
		{[]string{"utf16", "base64", "startswith"}, encode("p\x00i\x00n\x00g\x00"), false},
	} {
		mods, err := GetModifiers(c.modifiers)
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
		}

		value := []any{c.actual}
		expected := []any{"ping"}
		for _, m := range mods {
			value, expected, err = m.Modify(ctx, scope, value, expected)
			if err != nil {
				t.Fatalf("%v: unexpected error: %v", c.modifiers, err)
			}
		}

		matched := len(value) > 0 && value[0] == true
		if matched != c.match {
			t.Errorf("%v on %q: got %v, want %v",
				c.modifiers, c.actual, matched, c.match)
		}
	}
}
