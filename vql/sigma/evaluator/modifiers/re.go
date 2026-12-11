package modifiers

import (
	"context"

	"www.velocidex.com/golang/vfilter/types"
)

// re matches a regular expression. flags holds the Sigma regex
// sub-modifiers (i, m, s) that follow the re modifier, e.g. re|i.
type re struct {
	flags string
}

func (self re) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {

	if self.flags != "" {
		expected = "(?" + self.flags + ")" + coerceString(expected)
	}

	// Delegate actual comparisons to the scope.
	return scope.Match(expected, actual), nil
}
