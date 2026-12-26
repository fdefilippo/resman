package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

var (
	// errParameter marks a request that the client must change. Its text is sent back.
	errParameter = errors.New("invalid report request")
	// errExcess marks a request above maxHistoryRequests.
	errExcess = fmt.Errorf("%w: %d history requests are already running", reportapi.ErrHistoryUnavailable, maxHistoryRequests)
)

// historyQuery runs one query with parameters that were checked before.
type historyQuery func(context.Context) (any, error)

// registerHistory adds the routes that read the metrics database, which end with
// lifetime. The usage cache belongs to one opened socket, so that a reopened one
// never answers with results from before.
func (s *Server) registerHistory(mux *http.ServeMux, lifetime context.Context) {
	source := s.options.Source
	usage := newUsageCache(&s.usageGate, source.Usage)
	mux.HandleFunc(reportapi.PathUsage, s.history(lifetime, func(p *parameters) historyQuery {
		period := p.minutes()
		return func(ctx context.Context) (any, error) { return usage.get(ctx, period) }
	}))
	mux.HandleFunc(reportapi.PathSeries, s.history(lifetime, func(p *parameters) historyQuery {
		period, uids, metric := p.minutes(), p.uids(1, reportapi.MaxSeriesUsers), p.metric()
		return func(ctx context.Context) (any, error) { return source.UserSeries(ctx, uids, metric, period) }
	}))
	mux.HandleFunc(reportapi.PathHostCPU, s.history(lifetime, func(p *parameters) historyQuery {
		period := p.minutes()
		return func(ctx context.Context) (any, error) { return source.HostCPU(ctx, period) }
	}))
	mux.HandleFunc(reportapi.PathDecisions, s.history(lifetime, func(p *parameters) historyQuery {
		// Rounding would hide the decisions of the current minute.
		period, limit := p.period(time.Nanosecond), p.limit()
		return func(ctx context.Context) (any, error) { return source.Decisions(ctx, period, limit) }
	}))
	mux.HandleFunc(reportapi.PathProcesses, s.history(lifetime, func(p *parameters) historyQuery {
		query := reportapi.ProcessQuery{MinRuntime: p.minRuntime(), Limit: p.limit()}
		if uids := p.uids(0, 1); len(uids) == 1 {
			query.UID = &uids[0]
		}
		return func(ctx context.Context) (any, error) { return source.Processes(ctx, query) }
	}))
}

// history serves the query that prepare reads from the parameters, with the longer
// deadlines that the database needs.
func (s *Server) history(lifetime context.Context, prepare func(*parameters) historyQuery) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.timeouts.historyAnswer)
		defer cancel()
		defer context.AfterFunc(lifetime, cancel)()
		r = r.WithContext(ctx)

		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.timeouts.history)); err != nil {
			s.refuseHistory(w, r, fmt.Errorf("extend the connection deadline: %w", err))
			return
		}
		p, err := parseParameters(r.URL.RawQuery)
		if err != nil {
			s.refuseHistory(w, r, err)
			return
		}
		query := prepare(p)
		if err := p.finish(); err != nil {
			s.refuseHistory(w, r, err)
			return
		}
		select {
		case s.historySlots <- struct{}{}:
			defer func() { <-s.historySlots }()
		default:
			s.refuseHistory(w, r, errExcess)
			return
		}
		value, err := query(ctx)
		var body []byte
		if err == nil {
			body, err = encode(value)
		}
		if errors.Is(err, errOversized) {
			err = fmt.Errorf("%w: %w", reportapi.ErrHistoryTooLarge, err)
		}
		if err != nil {
			s.refuseHistory(w, r, err)
			return
		}
		s.send(w, r, body)
	}
}

// refuseHistory answers with a status that reportapi.Client maps back to its
// error. The cause is logged and, except for an invalid parameter, not sent.
func (s *Server) refuseHistory(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(r.Context().Err(), context.Canceled):
		// The client left or the socket is closing, which is not a failure to log.
		http.Error(w, reportapi.ErrHistoryUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, errParameter):
		s.options.Logger.Warn("Report history request refused", "path", r.URL.Path, "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, reportapi.ErrHistoryDisabled):
		// The operator chose this, so it is not logged at every page load.
		http.Error(w, reportapi.ErrHistoryDisabled.Error(), http.StatusConflict)
	case errors.Is(err, errExcess):
		if refused, warn := s.excess.count(); warn {
			s.options.Logger.Warn("Report history requests refused; too many are running",
				"path", r.URL.Path, "limit", maxHistoryRequests, "refused_since_last_warning", refused)
		}
		// An idle connection would still count against the limit of all routes.
		w.Header().Set("Connection", "close")
		http.Error(w, reportapi.ErrHistoryUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, reportapi.ErrHistoryTooLarge):
		s.options.Logger.Warn("Report history request is too large", "path", r.URL.Path, "error", err)
		http.Error(w, reportapi.ErrHistoryTooLarge.Error(), http.StatusGatewayTimeout)
	case errors.Is(err, reportapi.ErrHistoryUnavailable):
		// The source or the server foresaw this, unlike a failed query.
		s.options.Logger.Warn("Report history is unavailable", "path", r.URL.Path, "error", err)
		http.Error(w, reportapi.ErrHistoryUnavailable.Error(), http.StatusServiceUnavailable)
	default:
		s.options.Logger.Error("Report history request failed", "path", r.URL.Path, "error", err)
		http.Error(w, reportapi.ErrHistoryUnavailable.Error(), http.StatusServiceUnavailable)
	}
}

const excessWarningInterval = time.Minute

// warningLimiter allows one warning per excessWarningInterval.
type warningLimiter struct {
	pending atomic.Int64
	last    atomic.Pointer[time.Time]
}

// count records an occurrence. When a warning is due, it returns the occurrences
// since the last one.
func (l *warningLimiter) count() (int64, bool) {
	l.pending.Add(1)
	now, last := time.Now(), l.last.Load()
	if last != nil && now.Sub(*last) < excessWarningInterval || !l.last.CompareAndSwap(last, &now) {
		return 0, false
	}
	return l.pending.Swap(0), true
}

// parameters reads a query string. Each method takes the parameters that it
// names; finish reports the first problem, including parameters left over.
type parameters struct {
	values url.Values
	err    error
}

func parseParameters(query string) (*parameters, error) {
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed query string", errParameter)
	}
	return &parameters{values: values}, nil
}

func (p *parameters) fail(format string, arguments ...any) {
	if p.err == nil {
		p.err = fmt.Errorf("%w: "+format, append([]any{errParameter}, arguments...)...)
	}
}

func (p *parameters) finish() error {
	for name := range p.values {
		p.fail("unknown parameter %q", name)
	}
	return p.err
}

// take removes a parameter and returns its values.
func (p *parameters) take(name string, minimum, maximum int) []string {
	values := p.values[name]
	delete(p.values, name)
	if len(values) < minimum || len(values) > maximum {
		p.fail("%s must be given %d to %d times", name, minimum, maximum)
		return nil
	}
	return values
}

func (p *parameters) required(name string) string {
	if values := p.take(name, 1, 1); len(values) == 1 {
		return values[0]
	}
	return ""
}

func (p *parameters) time(name string) time.Time {
	value, err := time.Parse(time.RFC3339, p.required(name))
	if err != nil {
		p.fail("%s must be an RFC 3339 time", name)
	}
	return value.UTC()
}

// minutes returns the range rounded down to whole minutes, so that repeated
// requests for a period ending now name the same range.
func (p *parameters) minutes() reportapi.Range {
	return p.period(time.Minute)
}

func (p *parameters) period(unit time.Duration) reportapi.Range {
	period := reportapi.Range{Start: p.time("start").Truncate(unit), End: p.time("end").Truncate(unit)}
	switch {
	case !period.Start.Before(period.End):
		p.fail("end must be after start, and in a later minute when they are rounded")
	case period.End.Sub(period.Start) > reportapi.MaxHistoryRange:
		p.fail("the range must not exceed %d days", reportapi.MaxHistoryRange/(24*time.Hour))
	}
	return period
}

func (p *parameters) uids(minimum, maximum int) []int {
	uids := []int{}
	for _, value := range p.take("uid", minimum, maximum) {
		uid, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			p.fail("uid must be an integer from 0 to 4294967295")
			return nil
		}
		uids = append(uids, int(uid))
	}
	return uids
}

func (p *parameters) metric() reportapi.SeriesMetric {
	metric := reportapi.SeriesMetric(p.required("metric"))
	if !slices.Contains(reportapi.SeriesMetrics(), metric) {
		p.fail("metric must be one of %v", reportapi.SeriesMetrics())
	}
	return metric
}

func (p *parameters) limit() int {
	limit, err := strconv.Atoi(p.required("limit"))
	if err != nil || limit < 1 || limit > reportapi.MaxRows {
		p.fail("limit must be an integer from 1 to %d", reportapi.MaxRows)
	}
	return limit
}

func (p *parameters) minRuntime() time.Duration {
	values := p.take("min_runtime", 0, 1)
	if len(values) == 0 {
		return 0
	}
	runtime, err := time.ParseDuration(values[0])
	if err != nil || runtime < 0 {
		p.fail("min_runtime must be a non-negative duration such as 90s")
	}
	return runtime
}
