package modifiers

import (
	"context"

	"www.velocidex.com/golang/vfilter/types"
)

// `neq` is not a comparison of its own: like `pySigma`, it negates the
// whole field matcher once the other modifiers have compared the
// values of the field to the expected set. A list of values is
// therefore combined in AND: `Foo|neq: [a, b]` matches when `Foo` is
// neither `a` nor `b`.
const Neq = "neq"

// negate replaces the values with a single row of true when none of
// them matched, and with no row at all when any of them did.
type negate struct{}

func (self negate) Modify(
	ctx context.Context, scope types.Scope,
	value []any, expected []any) ([]any, []any, error) {
	for _, v := range value {
		if scope.Bool(v) {
			return nil, expected, nil
		}
	}
	return []any{true}, expected, nil
}
