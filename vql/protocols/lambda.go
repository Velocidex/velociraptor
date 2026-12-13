// Registers VQL Lambda functions as parameters

package protocols

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Velocidex/ordereddict"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/arg_parser"
	"www.velocidex.com/golang/vfilter/types"
)

var (
	invalidLambdaError = errors.New("VQL lambda functions need to be a string of the form \"x=>...\"")
	lambdaCacheTag     = "_LAMBDA"
)

// Compiled lambdas by their text. One cache is shared by all the
// goroutines of a query (every SELECT runs in its own), so it needs
// a lock: Go stops the process on a concurrent map write.
type LambdaCache struct {
	mu    sync.Mutex
	cache map[string]*vfilter.Lambda
}

func NewLambdaCache() *LambdaCache {
	return &LambdaCache{
		cache: make(map[string]*vfilter.Lambda),
	}
}

func (self *LambdaCache) Get(in string) (*vfilter.Lambda, bool) {
	self.mu.Lock()
	defer self.mu.Unlock()

	res, ok := self.cache[in]
	return res, ok
}

func (self *LambdaCache) Set(in string, l *vfilter.Lambda) {
	self.mu.Lock()
	defer self.mu.Unlock()

	self.cache[in] = l
}

// Currently a lambda function needs to be a string.
func ParseLambda(ctx context.Context, scope types.Scope, args *ordereddict.Dict,
	value interface{}) (interface{}, error) {

	switch t := value.(type) {

	// Its already a lambda just return it.
	case *vfilter.Lambda:
		return t, nil

	case types.LazyExpr:
		return ParseLambda(ctx, scope, args, t.Reduce(ctx))

	case string:
		lambda, err := CompileLambda(scope, t)
		if err != nil {
			return nil, err
		}
		return lambda, nil

	default:
		return nil, fmt.Errorf("Got field type %T: %w", value, invalidLambdaError)
	}
}

// Compile a lambda, or get it from the scope's cache if the query
// compiled it before.
func CompileLambda(scope vfilter.Scope, text string) (*vfilter.Lambda, error) {
	cached := getCache(scope)
	res, pres := cached.Get(text)
	if pres {
		return res, nil
	}

	compiled, err := vfilter.ParseLambda(text)
	if err != nil {
		return nil, err
	}

	cached.Set(text, compiled)
	return compiled, nil
}

func getCache(scope vfilter.Scope) *LambdaCache {
	cached, ok := vql_subsystem.CacheGet(scope, lambdaCacheTag).(*LambdaCache)
	if ok {
		return cached
	}

	// Two goroutines may both get here and store a cache each. The
	// first one's lambdas are then compiled again, which is harmless.
	cached = NewLambdaCache()
	vql_subsystem.CacheSet(scope, lambdaCacheTag, cached)
	return cached
}

func init() {
	arg_parser.RegisterParser(&vfilter.Lambda{}, ParseLambda)
}
