package utils

import (
	"strings"
	"testing"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/assert"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
)

// Sanitized strings should be perfectly reversible.
func TestSanitize(t *testing.T) {
	golden := ordereddict.NewDict()
	for _, name := range []string{
		"Simple string",
		"你好",
		"Word \"With\" quotes",
		"../../../",
		"foo.db",
		"bar.json.db",
		"filename:with:col.db",
		// Binary string with invalid utf8 sequence
		"\x00\x01\xf0\xf2\xff\xc3\x28",
		`\\.\C:\你好世界\"你好/世界.db"`,

		// Windows can not represent a name with a trailing .
		"foo.",

		"../../foo.",

		"foo_.",
		"bar.db.",
	} {
		sanitized := SanitizeString(name)
		unsanitized := UnsanitizeComponent(sanitized)

		// fmt.Printf("Name %v (% x) -> %v -> (% x)\n", name, []byte(name), sanitized, []byte(unsanitized))
		assert.Equal(t, unsanitized, name)

		golden.Set(name, sanitized)
	}
	goldie.Assert(t, "TestSanitize", json.MustMarshalIndent(golden))
}

func TestSanitizeTrucation(t *testing.T) {
	// A very long string is truncated and the end is dropped
	out := SanitizeString(strings.Repeat("!", 3000) + "The END")
	assert.Equal(t, out, strings.Repeat("%21", 1365))
}

func TestSanitizeForZip(t *testing.T) {
	golden := ordereddict.NewDict()
	for _, name := range []string{
		"Simple string",
		"你好",
		"Word \"With\" quotes",
		"../../../",
		"foo.db",
		"bar.json.db",
		"filename:with:col.db",
		// Binary string with invalid utf8 sequence
		"\x00\x01\xf0\xf2\xff\xc3\x28",
		`\\.\C:\你好世界\"你好/世界.db"`,

		// Windows can not represent a name with a trailing .
		"foo.",

		"foo\uFFFDbar",
	} {
		sanitized := SanitizeStringForZip(name)
		unsanitized := UnsanitizeComponentForZip(sanitized)

		// fmt.Printf("Name %v (% x) -> %v -> (% x)\n", name, []byte(name), sanitized, []byte(unsanitized))
		assert.Equal(t, unsanitized, name)

		golden.Set(name, sanitized)
	}
	goldie.Assert(t, "TestSanitizeForZip", json.MustMarshalIndent(golden))
}

func TestValidateArtifactName(t *testing.T) {
	golden := ordereddict.NewDict()
	for _, name := range []string{
		"Foo.Bar.Baz",
		"Foo Bar[ Bar",
		"Foo/Bar/Baz",
		"4E23",
		"E23.23",
		"Foo3/Boo4",
		"Foo3.Boo4",
		"Server.Monitor.Health/Prometheus",
	} {
		err_str := "OK"
		err := ValidateArtifactNameAndSource(name)
		if err != nil {
			err_str = err.Error()
		}

		golden.Set(name, err_str)
	}
	goldie.Assert(t, "TestValidateArtifactName",
		json.MustMarshalIndent(golden))
}
