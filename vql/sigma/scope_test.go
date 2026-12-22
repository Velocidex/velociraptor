package sigma

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"
)

// Sends one row, and ends once a rule is being evaluated on it.
type endWhileEvaluatingQuery struct {
	MockQuery
	evaluating chan bool
}

func (self *endWhileEvaluatingQuery) Eval(
	ctx context.Context, scope types.Scope) <-chan types.Row {
	output_chan := make(chan vfilter.Row)

	go func() {
		defer close(output_chan)

		output_chan <- ordereddict.NewDict().Set("Foo", "a")
		<-self.evaluating
	}()

	return output_chan
}

// Rules still being evaluated when the log source ends keep an open
// scope.
func (self *SigmaTestSuite) TestScopeOpenUntilRulesAreDone() {
	var closed atomic.Bool
	evaluating := make(chan bool)

	scope := vql_subsystem.MakeScope()
	defer scope.Close()

	scope.AppendFunctions(vfilter.GenericFunction{
		FunctionName: "slow_field",
		Function: func(ctx context.Context, scope types.Scope,
			args *ordereddict.Dict) types.Any {
			// The event caches the field, so this runs once.
			close(evaluating)

			// Give the log source time to end.
			time.Sleep(200 * time.Millisecond)
			closed.Store(scope.IsClosed())
			return "a"
		},
	})

	args := ordereddict.NewDict().
		Set("rules", `
title: Slow Field
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo: a
  condition: selection
`).
		Set("log_sources", &LogSourceProvider{
			queries: map[string]types.StoredQuery{
				"*/windows/application": &endWhileEvaluatingQuery{
					evaluating: evaluating,
				},
			},
		}).
		Set("field_mapping", ordereddict.NewDict().
			Set("Foo", "x=>slow_field()"))

	rows := 0
	for range (SigmaPlugin{}).Call(context.Background(), scope, args) {
		rows++
	}

	assert.Equal(self.T(), 1, rows)
	assert.False(self.T(), closed.Load())
}
