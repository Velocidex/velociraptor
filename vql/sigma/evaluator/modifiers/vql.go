package modifiers

import (
	"context"
	"errors"

	"www.velocidex.com/golang/velociraptor/vql/protocols"
	"www.velocidex.com/golang/vfilter/types"
)

type vql struct{}

func (self vql) Matches(
	ctx context.Context, scope types.Scope,
	actual any, expected any) (bool, error) {
	expected_str, ok := expected.(string)
	if !ok {
		return false, errors.New("The `vql` modifier requires a lambda string")
	}

	lambda, err := protocols.CompileLambda(scope, expected_str)
	if err != nil {
		return false, err
	}

	return scope.Bool(
		lambda.Reduce(ctx, scope, []types.Any{actual})), nil
}
