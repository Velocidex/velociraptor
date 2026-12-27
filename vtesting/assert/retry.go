package assert

import (
	"bytes"
	"fmt"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"testing"
	"time"
)

func Retry(t *testing.T, maxAttempts int, sleep time.Duration, f func(r *R)) bool {
	error_log := &bytes.Buffer{}

	call_with_panic := func(r *R) {
		defer func() {
			recovery := recover()
			if recovery != nil {
				r.Errorf("Panic: %v", string(debug.Stack()))
			}
		}()

		f(r)
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		r := &R{
			MaxAttempts: maxAttempts,
			Attempt:     attempt,
			log:         error_log,
		}

		call_with_panic(r)

		// An assertion made directly on t (e.g. a final golden diff)
		// permanently fails the test, even if it never calls r.Fail().
		if t.Failed() || (r.failed && attempt == maxAttempts) {
			t.Errorf("FAILED after %d attempts:%s", attempt, r.log.String())
			return false
		}

		if !r.failed {
			if attempt > 1 {
				t.Logf("Success after %d attempts:%s", attempt, r.log.String())
			}
			return true
		}

		time.Sleep(sleep)
	}
	return false
}

// R is passed to each run of a flaky test run, manages state and accumulates log statements.
type R struct {
	MaxAttempts int
	Attempt     int

	failed bool
	log    *bytes.Buffer
}

// Fail marks the run as failed, and will retry once the function returns.
func (r *R) Fail() {
	r.failed = true
}

func (r *R) FailNow() {
	r.failed = true
}

// Errorf is equivalent to Logf followed by Fail.
func (r *R) Errorf(s string, v ...interface{}) {
	r.logf(s, v...)
	r.Fail()
}

func (r *R) Fatalf(s string, v ...interface{}) {
	r.logf(s, v...)
	r.Fail()
}

// Logf formats its arguments and records it in the error log.
// The text is only printed for the final unsuccessful run or the first successful run.
func (r *R) Logf(s string, v ...interface{}) {
	r.logf(s, v...)
}

func (r *R) logf(s string, v ...interface{}) {
	fmt.Fprint(r.log, "\n")
	fmt.Fprint(r.log, lineNumber())
	fmt.Fprintf(r.log, s, v...)
}

func lineNumber() string {
	_, file, line, ok := runtime.Caller(3) // logf, public func, user function
	if !ok {
		return ""
	}
	return filepath.Base(file) + ":" + strconv.Itoa(line) + ": "
}
