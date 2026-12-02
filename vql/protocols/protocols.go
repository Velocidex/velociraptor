package protocols

import (
	"context"
	"strings"
	"time"

	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"
)

type _BoolTime struct{}

func (self _BoolTime) Applicable(a vfilter.Any) bool {
	switch a.(type) {
	case time.Time, *time.Time:
		return true
	}
	return false
}

func (self _BoolTime) Bool(ctx context.Context, scope vfilter.Scope, a vfilter.Any) bool {
	switch t := a.(type) {
	case time.Time:
		return t.Unix() > 0
	case *time.Time:
		return t.Unix() > 0
	}

	return false
}

type _BoolEq struct{}

// Interpret a string that is compared against a bool. The words are
// the ones the bool artifact parameter preamble accepts (Y, TRUE,
// YES, OK) plus their negations, ignoring case, so `X = 'true'` and
// `X = 'Y'` agree with how a checkbox parameter is parsed. Any other
// string is equal to neither true nor false.
func parseBoolString(s string) (value bool, ok bool) {
	switch strings.ToLower(s) {
	case "y", "yes", "true", "ok":
		return true, true
	case "n", "no", "false", "":
		return false, true
	}
	return false, false
}

func (self _BoolEq) Eq(scope types.Scope, a types.Any, b types.Any) bool {
	// Applicable() lets the bool be on either side.
	if _, ok := a.(bool); !ok {
		a, b = b, a
	}

	switch t := b.(type) {
	case string:
		value, ok := parseBoolString(t)
		return ok && scope.Bool(a) == value
	case bool:
		return scope.Bool(a) == t
	}

	return false
}

func (self _BoolEq) Applicable(a types.Any, b types.Any) bool {
	switch a.(type) {
	case bool:
		switch b.(type) {
		case string, bool:
			return true
		}
	case string:
		_, ok := b.(bool)
		return ok
	}

	return false
}

func init() {
	vql_subsystem.RegisterProtocol(&_BoolTime{})
	vql_subsystem.RegisterProtocol(&_BoolEq{})
}
