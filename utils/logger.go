package utils

import (
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/Velocidex/ttlcache/v2"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/vfilter/types"
)

type logCacheEntry struct {
	last_time time.Time
}

type DeduplicatedLogger struct {
	lru        *ttlcache.Cache // map[string]logCacheEntry
	dedup_time time.Duration
}

func (self *DeduplicatedLogger) Log(
	log_func func(message string, args ...interface{}),
	message string, args ...interface{}) {

	// Do we need to dedup it?
	now := GetTime().Now()
	log_cache_entry_any, err := self.lru.Get(message)
	if err == nil {
		log_cache_entry, ok := log_cache_entry_any.(*logCacheEntry)
		if ok && log_cache_entry.last_time.After(now.Add(-self.dedup_time)) {
			return
		}
	}

	log_cache_entry := &logCacheEntry{
		last_time: now,
	}
	_ = self.lru.Set(message, log_cache_entry)

	log_func(message, args...)
}

func NewDeduplicatedLogger(dedup_time time.Duration) (
	res *DeduplicatedLogger, closer func()) {
	res = &DeduplicatedLogger{
		lru:        ttlcache.NewCache(),
		dedup_time: dedup_time,
	}

	_ = res.lru.SetTTL(time.Hour)
	res.lru.SetCacheSizeLimit(100)
	return res, func() { _ = res.lru.Close }
}

type writeAdapter struct {
	types.Logger
}

func (self writeAdapter) Write(b []byte) (int, error) {
	self.Logger.Printf(nil, "%s", string(b))
	return len(b), nil
}

func NewStandardLogger(logger types.Logger) *log.Logger {
	return log.New(writeAdapter{logger}, "", 0)
}

type DiscardLogger struct{}

func (self DiscardLogger) Printf(scope types.Scope, format string, args ...interface{}) {}

type WriteLogger struct {
	mu sync.Mutex
	io.Writer
	Prefix string
}

func (self *WriteLogger) Printf(scope types.Scope, format string, args ...interface{}) {
	msg := fmt.Sprintf(self.Prefix+format, args...)
	if !ShouldLog(scope, msg) {
		return
	}

	self.mu.Lock()
	defer self.mu.Unlock()

	_, _ = self.Writer.Write([]byte(msg))
}

func NewWriteLogger(w io.Writer) *WriteLogger {
	return &WriteLogger{
		Writer: w,
	}
}

func NewWriteLoggerWithPrefix(w io.Writer, pre string) *WriteLogger {
	return &WriteLogger{
		Writer: w,
		Prefix: pre,
	}
}

// Evaluates if the log should be suppressed according to the current
// LOG_SUPPRESSION regex.
func ShouldLog(scope types.Scope, msg string) bool {
	if scope == nil {
		return true
	}

	suppression_regex, pres := scope.Resolve(constants.LOG_SUPPRESSION)
	if !pres {
		return true
	}

	return !scope.Match(msg, suppression_regex)
}
