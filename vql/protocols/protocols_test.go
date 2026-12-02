package protocols

import (
	"context"
	"testing"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
)

// Comparing a bool with a string must parse the string the way the
// bool parameter preamble does, and must not treat every unknown
// string as false.
func TestBoolStringEquality(t *testing.T) {
	cases := []struct {
		expr string
		want bool
	}{
		// Words the bool parameter preamble accepts, any case.
		{"true = 'Y'", true},
		{"true = 'y'", true},
		{"true = 'TRUE'", true},
		{"true = 'True'", true},
		{"true = 'true'", true},
		{"true = 'yes'", true},
		{"true = 'OK'", true},
		{"false = 'Y'", false},
		{"false = 'true'", false},
		{"false = 'yes'", false},

		// Their negations.
		{"false = 'N'", true},
		{"false = 'n'", true},
		{"false = 'false'", true},
		{"false = 'FALSE'", true},
		{"false = 'no'", true},
		{"false = ''", true},
		{"true = 'false'", false},
		{"true = 'N'", false},
		{"true = ''", false},

		// A string that is not a boolean word equals neither.
		{"true = 'anything'", false},
		{"false = 'anything'", false},
		{"false = '0x'", false},

		// The bool may be on either side.
		{"'true' = true", true},
		{"'Y' = true", true},
		{"'N' = false", true},
		{"'true' = false", false},
		{"'anything' = false", false},

		// Plain bool comparisons are unchanged.
		{"true = true", true},
		{"false = false", true},
		{"true = false", false},
	}

	ctx := context.Background()
	scope := vql_subsystem.MakeScope()
	defer scope.Close()

	for _, c := range cases {
		vql, err := vfilter.Parse("SELECT " + c.expr + " AS R FROM scope()")
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}

		var rows []vfilter.Row
		for row := range vql.Eval(ctx, scope) {
			rows = append(rows, row)
		}
		if len(rows) != 1 {
			t.Fatalf("%s: expected one row, got %d", c.expr, len(rows))
		}

		got, _ := rows[0].(*ordereddict.Dict).Get("R")
		if got != c.want {
			t.Errorf("%s = %v, want %v", c.expr, got, c.want)
		}
	}
}
