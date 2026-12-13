package modifiers

import (
	"context"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"
	"www.velocidex.com/golang/vfilter/types"
)

var (
	utf16LE = unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	utf16BE = unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)

	// The UTF-16 little endian byte order mark.
	utf16LEBOM = "\xff\xfe"
)

// utf16Modifier encodes the expected values as UTF-16, the same way
// pySigma does:
//
//   - wide and utf16le: UTF-16 little endian, no byte order mark.
//   - utf16be: UTF-16 big endian, no byte order mark.
//   - utf16: UTF-16 little endian prefixed with the byte order mark.
type utf16Modifier struct {
	encoding encoding.Encoding
	bom      string
}

var (
	wide    = utf16Modifier{encoding: utf16LE}
	utf16be = utf16Modifier{encoding: utf16BE}
	utf16   = utf16Modifier{encoding: utf16LE, bom: utf16LEBOM}
)

func (self utf16Modifier) Modify(ctx context.Context, scope types.Scope,
	value []any, expected []any) (new_value []any, new_expected []any, err error) {

	// Encoders keep state so each call gets its own.
	encoder := self.encoding.NewEncoder()
	for _, e := range expected {
		expected_str := coerceString(e)
		encoded, err := encoder.String(expected_str)
		if err == nil {
			new_expected = append(new_expected, self.bom+encoded)
		}
	}
	return value, new_expected, nil
}
