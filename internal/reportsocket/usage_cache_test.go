package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/internal/operationgate"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// usageRun is one query that the test ends by sending its result.
type usageRun struct {
	period reportapi.Range
	ctx    context.Context
	result chan error
}

type usageAnswer struct {
	usage reportapi.Usage
	err   error
}

func hours(count int) reportapi.Range {
	end := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	return reportapi.Range{Start: end.Add(time.Duration(-count) * time.Hour), End: end}
}

// controlledCache returns a cache whose queries wait for the test, and the
// queries in the order in which they started.
func controlledCache() (*usageCache, chan usageRun) {
	runs := make(chan usageRun, 100)
	return newUsageCache(new(operationgate.Gate), func(ctx context.Context, period reportapi.Range) (reportapi.Usage, error) {
		run := usageRun{period: period, ctx: ctx, result: make(chan error, 1)}
		runs <- run
		select {
		case err := <-run.result:
			return reportapi.Usage{Range: period}, err
		case <-ctx.Done():
			return reportapi.Usage{}, ctx.Err()
		}
	}), runs
}

func ask(ctx context.Context, cache *usageCache, period reportapi.Range) chan usageAnswer {
	answers := make(chan usageAnswer, 1)
	go func() {
		usage, err := cache.get(ctx, period)
		answers <- usageAnswer{usage, err}
	}()
	return answers
}

func assertUsage(t *testing.T, name string, answer usageAnswer, want reportapi.Range) {
	t.Helper()
	if answer.err != nil || answer.usage.Range != want {
		t.Errorf("%s = %+v, %v; want range %+v", name, answer.usage, answer.err, want)
	}
}

func TestUsageCache(t *testing.T) {
	t.Run("concurrent requests share one query", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			var answers []chan usageAnswer
			for range 5 {
				answers = append(answers, ask(t.Context(), cache, hours(1)))
			}
			synctest.Wait()
			if len(runs) != 1 {
				t.Fatalf("queries = %d, want 1", len(runs))
			}
			(<-runs).result <- nil
			for _, answer := range answers {
				assertUsage(t, "shared answer", <-answer, hours(1))
			}
		})
	})

	t.Run("a result is reused for 60 seconds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			first := ask(t.Context(), cache, hours(1))
			(<-runs).result <- nil
			assertUsage(t, "first", <-first, hours(1))
			<-time.After(60*time.Second - time.Nanosecond)
			assertUsage(t, "reused", <-ask(t.Context(), cache, hours(1)), hours(1))
			if len(runs) != 0 {
				t.Error("a fresh result was queried again")
			}
			<-time.After(time.Nanosecond)
			synctest.Wait()
			if len(cache.entries) != 0 || len(cache.results) != 0 {
				t.Errorf("expired results are kept: %d, %d", len(cache.entries), len(cache.results))
			}
			expired := ask(t.Context(), cache, hours(1))
			(<-runs).result <- nil
			assertUsage(t, "queried again", <-expired, hours(1))
		})
	})

	t.Run("errors are shared but not cached", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			first, second := ask(t.Context(), cache, hours(1)), ask(t.Context(), cache, hours(1))
			synctest.Wait()
			(<-runs).result <- reportapi.ErrHistoryUnavailable
			for _, answer := range []usageAnswer{<-first, <-second} {
				if !errors.Is(answer.err, reportapi.ErrHistoryUnavailable) {
					t.Errorf("error = %v, want the query's own", answer.err)
				}
			}
			retry := ask(t.Context(), cache, hours(1))
			(<-runs).result <- nil
			assertUsage(t, "retry", <-retry, hours(1))
		})
	})

	t.Run("too large a range is not queried again for 60 seconds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			first := ask(t.Context(), cache, hours(1))
			(<-runs).result <- fmt.Errorf("%w: 30s", reportapi.ErrHistoryTooLarge)
			<-first
			<-time.After(60*time.Second - time.Nanosecond)
			again := ask(t.Context(), cache, hours(1))
			synctest.Wait()
			if len(runs) != 0 {
				t.Fatal("the range was queried again")
			}
			if answer := <-again; !errors.Is(answer.err, reportapi.ErrHistoryTooLarge) {
				t.Errorf("repeated request error = %v", answer.err)
			}
			<-time.After(time.Nanosecond)
			synctest.Wait()
			later := ask(t.Context(), cache, hours(1))
			(<-runs).result <- nil
			assertUsage(t, "after 60 seconds", <-later, hours(1))
		})
	})

	t.Run("at most 16 results are kept", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			for i := 1; i <= 17; i++ {
				answer := ask(t.Context(), cache, hours(i))
				(<-runs).result <- nil
				<-answer
			}
			if len(cache.entries) != 16 || len(cache.results) != 16 {
				t.Fatalf("results = %d and %d, want 16", len(cache.entries), len(cache.results))
			}
			assertUsage(t, "second result", <-ask(t.Context(), cache, hours(2)), hours(2))
			oldest := ask(t.Context(), cache, hours(1))
			synctest.Wait()
			if len(runs) != 1 {
				t.Fatal("the oldest result was kept")
			}
			(<-runs).result <- nil
			<-oldest
		})
	})

	t.Run("one query runs at a time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			first := ask(t.Context(), cache, hours(1))
			synctest.Wait()
			second := ask(t.Context(), cache, hours(2))
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			impatient := ask(ctx, cache, hours(3))
			synctest.Wait()
			if len(runs) != 1 {
				t.Fatalf("running queries = %d, want 1", len(runs))
			}
			running := <-runs
			// The third request runs out of time without ever querying: its own
			// range is not to blame.
			if answer := <-impatient; !errors.Is(answer.err, reportapi.ErrHistoryUnavailable) || errors.Is(answer.err, reportapi.ErrHistoryTooLarge) {
				t.Errorf("waiting request error = %v, want %v", answer.err, reportapi.ErrHistoryUnavailable)
			}
			running.result <- nil
			assertUsage(t, "first", <-first, hours(1))
			next := <-runs
			if next.period != hours(2) {
				t.Errorf("next query = %+v, want the request still waiting", next.period)
			}
			next.result <- nil
			assertUsage(t, "second", <-second, hours(2))
			synctest.Wait()
			if len(runs) != 0 {
				t.Error("an abandoned request was queried")
			}
		})
	})

	t.Run("a caller that leaves does not cancel the others", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			ctx, cancel := context.WithCancel(t.Context())
			leaving := ask(ctx, cache, hours(1)) // It started the query.
			synctest.Wait()
			staying := ask(t.Context(), cache, hours(1))
			synctest.Wait()
			cancel()
			if answer := <-leaving; !errors.Is(answer.err, context.Canceled) {
				t.Errorf("leaving caller error = %v", answer.err)
			}
			run := <-runs
			if run.ctx.Err() != nil {
				t.Fatal("the shared query was cancelled")
			}
			run.result <- nil
			assertUsage(t, "staying caller", <-staying, hours(1))
		})
	})

	t.Run("the last caller to leave ends the query", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			cache, runs := controlledCache()
			ctx, cancel := context.WithCancel(t.Context())
			leaving := ask(ctx, cache, hours(1))
			synctest.Wait()
			cancel()
			<-leaving
			if run := <-runs; run.ctx.Err() == nil {
				t.Error("the abandoned query still runs")
			}
			again := ask(t.Context(), cache, hours(1))
			(<-runs).result <- nil
			assertUsage(t, "later caller", <-again, hours(1))
		})
	})

	t.Run("a request during a cancellation gets its own query", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			queries, unwound := 0, make(chan struct{})
			cache := newUsageCache(new(operationgate.Gate), func(ctx context.Context, period reportapi.Range) (reportapi.Usage, error) {
				if queries++; queries == 1 {
					<-unwound // Slow to notice the cancellation.
					return reportapi.Usage{}, ctx.Err()
				}
				return reportapi.Usage{Range: period}, nil
			})
			ctx, cancel := context.WithCancel(t.Context())
			leaving := ask(ctx, cache, hours(1))
			synctest.Wait()
			cancel()
			synctest.Wait()
			later := ask(t.Context(), cache, hours(1))
			synctest.Wait()
			close(unwound)
			<-leaving
			assertUsage(t, "later caller", <-later, hours(1))
		})
	})
}
