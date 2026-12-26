package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// errParameter marks a request that the client must change. Its text is sent back.
var errParameter = errors.New("invalid report request")

// registerHistory adds the routes that read the metrics database.
func (s *Server) registerHistory(mux *http.ServeMux, lifetime context.Context) {
	source := s.options.Source
	mux.HandleFunc(reportapi.PathUsage, s.history(lifetime, func(ctx context.Context, p *parameters) (any, error) {
		period := p.minutes()
		if err := p.finish(); err != nil {
			return nil, err
		}
		return s.usage.get(ctx, period)
	}))
	mux.HandleFunc(reportapi.PathSeries, s.history(lifetime, func(ctx context.Context, p *parameters) (any, error) {
		period, uids, metric := p.minutes(), p.uids(1, reportapi.MaxSeriesUsers), p.metric()
		if err := p.finish(); err != nil {
			return nil, err
		}
		return source.UserSeries(ctx, uids, metric, period)
	}))
	mux.HandleFunc(reportapi.PathHostCPU, s.history(lifetime, func(ctx context.Context, p *parameters) (any, error) {
		period := p.minutes()
		if err := p.finish(); err != nil {
			return nil, err
		}
		return source.HostCPU(ctx, period)
	}))
	mux.HandleFunc(reportapi.PathDecisions, s.history(lifetime, func(ctx context.Context, p *parameters) (any, error) {
		// Rounding would hide the decisions of the current minute.
		period, limit := p.period(time.Nanosecond), p.limit()
		if err := p.finish(); err != nil {
			return nil, err
		}
		return source.Decisions(ctx, period, limit)
	}))
	mux.HandleFunc(reportapi.PathProcesses, s.history(lifetime, func(ctx context.Context, p *parameters) (any, error) {
		query := reportapi.ProcessQuery{MinRuntime: p.minRuntime(), Limit: p.limit()}
		if uids := p.uids(0, 1); len(uids) == 1 {
			query.UID = &uids[0]
		}
		if err := p.finish(); err != nil {
			return nil, err
		}
		return source.Processes(ctx, query)
	}))
}

// history serves one query with the longer deadlines that the database needs.
func (s *Server) history(lifetime context.Context, answer func(context.Context, *parameters) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.timeouts.historyAnswer)
		defer cancel()
		defer context.AfterFunc(lifetime, cancel)()
		r = r.WithContext(ctx)

		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.timeouts.history)); err != nil {
			s.refuseHistory(w, r, fmt.Errorf("extend the connection deadline: %w", err))
			return
		}
		var value any
		p, err := parseParameters(r.URL.RawQuery)
		if err == nil {
			value, err = answer(ctx, p)
		}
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
	case errors.Is(err, reportapi.ErrHistoryTooLarge):
		s.options.Logger.Warn("Report history request is too large", "path", r.URL.Path, "error", err)
		http.Error(w, reportapi.ErrHistoryTooLarge.Error(), http.StatusGatewayTimeout)
	default:
		s.options.Logger.Error("Report history request failed", "path", r.URL.Path, "error", err)
		http.Error(w, reportapi.ErrHistoryUnavailable.Error(), http.StatusServiceUnavailable)
	}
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
