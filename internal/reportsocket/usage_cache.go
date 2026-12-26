package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/fdefilippo/resman/internal/operationgate"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	usageLifetime   = 60 * time.Second
	maxUsageResults = 16
)

// usageCache shares the result of the most expensive query. Concurrent requests
// for one range wait for one query, and a result is reused for usageLifetime. So is
// ErrHistoryTooLarge, because repeating that query would occupy the gate for as
// long again; other errors are not reused. One query runs at a time, so that the
// other history requests find a free database connection.
type usageCache struct {
	query func(context.Context, reportapi.Range) (reportapi.Usage, error)
	gate  *operationgate.Gate // Held by the running query.

	mu      sync.Mutex // Guards the fields below; never held during a query.
	entries map[usageKey]*usageEntry
	results []*usageEntry // Finished entries, oldest first.
}

// usageKey holds the Unix seconds of a range, which is rounded to the minute.
type usageKey struct{ start, end int64 }

// usageEntry is one query and then its result.
type usageEntry struct {
	key     usageKey
	cancel  context.CancelFunc
	callers int // Guarded by usageCache.mu.
	expiry  *time.Timer

	done  chan struct{} // Closed after usage and err are set.
	usage reportapi.Usage
	err   error
}

func newUsageCache(gate *operationgate.Gate, query func(context.Context, reportapi.Range) (reportapi.Usage, error)) *usageCache {
	return &usageCache{query: query, gate: gate, entries: make(map[usageKey]*usageEntry)}
}

// get returns the usage of a range. The query does not depend on any one caller,
// but it ends when the last one leaves: no query outlives the requests for it.
func (c *usageCache) get(ctx context.Context, period reportapi.Range) (reportapi.Usage, error) {
	entry := c.join(period)
	select {
	case <-entry.done:
		return entry.usage, entry.err
	case <-ctx.Done():
	}
	if c.leave(entry) {
		<-entry.done
	}
	return reportapi.Usage{}, fmt.Errorf("%w: usage query not finished in time: %w", reportapi.ErrHistoryUnavailable, ctx.Err())
}

// join returns the entry of a range and starts its query when there is none.
func (c *usageCache) join(period reportapi.Range) *usageEntry {
	key := usageKey{start: period.Start.Unix(), end: period.End.Unix()}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, found := c.entries[key]
	if !found {
		ctx, cancel := context.WithCancel(context.Background())
		entry = &usageEntry{key: key, cancel: cancel, done: make(chan struct{})}
		c.entries[key] = entry
		go c.run(ctx, entry, period)
	}
	entry.callers++
	return entry
}

// leave withdraws a caller that no longer waits. It reports whether that caller
// was the last one and so cancelled the query.
func (c *usageCache) leave(entry *usageEntry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry.callers--
	select {
	case <-entry.done:
		return false
	default:
	}
	if entry.callers > 0 {
		return false
	}
	// A later caller needs a new query rather than the cancelled one.
	c.forget(entry)
	entry.cancel()
	return true
}

// forget removes an entry unless a newer one has its place. The caller holds mu.
func (c *usageCache) forget(entry *usageEntry) {
	if c.entries[entry.key] == entry {
		delete(c.entries, entry.key)
	}
}

func (c *usageCache) run(ctx context.Context, entry *usageEntry, period reportapi.Range) {
	defer entry.cancel()
	usage, err := c.runQuery(ctx, period)

	c.mu.Lock()
	defer c.mu.Unlock()
	entry.usage, entry.err = usage, err
	defer close(entry.done)
	if err != nil && !errors.Is(err, reportapi.ErrHistoryTooLarge) {
		c.forget(entry)
		return
	}
	if c.entries[entry.key] != entry {
		return // Every caller left just before the query finished.
	}
	entry.expiry = time.AfterFunc(usageLifetime, func() { c.expire(entry) })
	c.results = append(c.results, entry)
	if len(c.results) > maxUsageResults {
		c.results[0].expiry.Stop()
		c.drop(c.results[0])
	}
}

// runQuery waits for its turn, then queries. A panic becomes an error, because
// this goroutine is outside the protection of net/http and the daemon must not
// stop for a report.
func (c *usageCache) runQuery(ctx context.Context, period reportapi.Range) (_ reportapi.Usage, err error) {
	leave, err := c.gate.EnterContext(ctx)
	if err != nil {
		return reportapi.Usage{}, fmt.Errorf("wait for another usage query: %w", err)
	}
	defer leave()
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("usage query panicked: %v\n%s", cause, debug.Stack())
		}
	}()
	return c.query(ctx, period)
}

func (c *usageCache) expire(entry *usageEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(entry)
}

// drop discards a result. The caller holds mu.
func (c *usageCache) drop(entry *usageEntry) {
	c.forget(entry)
	c.results = slices.DeleteFunc(c.results, func(result *usageEntry) bool { return result == entry })
}
