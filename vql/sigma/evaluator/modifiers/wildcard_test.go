package modifiers

import (
	"testing"

	"www.velocidex.com/golang/vfilter/types"
)

func TestSigmaWildcards(t *testing.T) {
	for _, c := range []struct {
		expected string
		mode     matchMode
		actual   any
		match    bool
	}{
		// Plain values are compared case insensitively.
		{`C:\Windows\System32\cmd.exe`, matchExact, `c:\windows\system32\CMD.EXE`, true},
		{`cmd.exe`, matchExact, `xcmd.exe`, false},

		// * matches any run of characters, ? exactly one.
		{`\Posh*`, matchExact, `\PoshAB12CD`, true},
		{`\Posh*`, matchExact, `\Pipe\PoshAB12CD`, false},
		{`8???`, matchEndsWith, `0x8010`, true},
		{`8???`, matchEndsWith, `0x801`, false},
		{` -e* JAB`, matchContains, `powershell.exe -enc JABzAD0A`, true},
		{` -e* JAB`, matchContains, `powershell.exe -enc SUVYI`, false},
		{`\device\harddiskvolume?\Windows\`, matchStartsWith,
			`\device\harddiskvolume2\windows\system32\certsrv.exe`, true},
		{`\device\harddiskvolume?\Windows\`, matchStartsWith,
			`\device\harddiskvolume12\windows\system32\certsrv.exe`, false},

		// Wildcards span newlines in multi line fields.
		{`begin*end`, matchExact, "begin\nmiddle\nend", true},

		// Escaped wildcards are literal.
		{`a\*b`, matchExact, `a*b`, true},
		{`a\*b`, matchExact, `axxb`, false},
		{`a\?b`, matchExact, `a?b`, true},
		{`a\?b`, matchExact, `axb`, false},

		// A double backslash is a single backslash, so the wildcard
		// after it is still a wildcard.
		{`\\\\*\\*`, matchStartsWith, `\\server\share`, true},
		{`C:\\Windows`, matchExact, `C:\Windows`, true},

		// A backslash before any other character is literal.
		{`C:\Windows\`, matchStartsWith, `C:\Windows\Temp`, true},

		// Regex characters in the value are literal.
		{`a.b(c)+[d]`, matchContains, `xa.b(c)+[d]y`, true},
		{`a.b*`, matchExact, `axb`, false},

		// Missing or null values never match a string.
		{`*`, matchExact, nil, false},
		{`*`, matchContains, types.Null{}, false},

		// Non string event values are compared by their string form.
		{`46*`, matchExact, 4624, true},
	} {
		if matchString(c.actual, c.expected, c.mode, false) != c.match {
			t.Errorf("expected %q mode %v actual %q: want %v",
				c.expected, c.mode, c.actual, c.match)
		}
	}
}

func TestSigmaWildcardsCased(t *testing.T) {
	for _, c := range []struct {
		expected string
		mode     matchMode
		actual   any
		match    bool
	}{
		{`AdminUser`, matchExact, `AdminUser`, true},
		{`AdminUser`, matchExact, `adminuser`, false},
		{`/usr/bin/Id*`, matchExact, `/usr/bin/IdCheck`, true},
		{`/usr/bin/Id*`, matchExact, `/usr/bin/idcheck`, false},
		{`-Enc`, matchContains, `powershell.exe -Enc AAA`, true},
		{`-Enc`, matchContains, `powershell.exe -enc AAA`, false},
		{`/Var/Tmp/`, matchStartsWith, `/Var/Tmp/foo`, true},
		{`/Var/Tmp/`, matchStartsWith, `/var/tmp/foo`, false},
		{`.Sh`, matchEndsWith, `run.Sh`, true},
		{`.Sh`, matchEndsWith, `run.sh`, false},
		{`A?C`, matchExact, `AbC`, true},
		{`A?C`, matchExact, `abC`, false},
	} {
		if matchString(c.actual, c.expected, c.mode, true) != c.match {
			t.Errorf("cased expected %q mode %v actual %q: want %v",
				c.expected, c.mode, c.actual, c.match)
		}
	}
}
