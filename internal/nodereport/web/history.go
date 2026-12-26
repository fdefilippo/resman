package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// errDatabaseClosed is a state that lasts until the daemon starts again.
var errDatabaseClosed = errors.New("the resman daemon could not open its metrics database")

// historyError tells why no history can be read now, or nil.
func (s snapshot) historyError() error {
	switch {
	case s.err != nil:
		return s.err
	case s.status.History == reportapi.HistoryAvailable:
		return nil
	case s.status.History == reportapi.HistoryUnavailable:
		return errDatabaseClosed
	default:
		return reportapi.ErrHistoryDisabled
	}
}

// inquiry is what a request about a period asks, and when.
type inquiry struct {
	latest    snapshot
	now       time.Time
	zone      *time.Location
	query     url.Values
	period    Period
	periodErr error      // From ParsePeriod.
	keep      url.Values // Valid parameters of the page beside those of the period.
}

func (s *server) inquire(r *http.Request) inquiry {
	q := inquiry{latest: s.status.get(r.Context()), now: s.now(), query: r.URL.Query()}
	q.zone = hostZone(q.latest.status.TimeZone)
	q.period, q.periodErr = ParsePeriod(q.query, q.now, q.zone)
	return q
}

// err returns the reason why the request cannot be answered with history, or nil.
func (q inquiry) err() error {
	if q.periodErr != nil {
		return q.periodErr
	}
	return q.latest.historyError()
}

// periodView returns the period selector of the page at path. Its links keep the
// parameters in keep.
func (q inquiry) periodView(path string, keep url.Values) periodView {
	return newPeriodView(path, q.period, q.periodErr, q.query, q.now.In(q.zone), keep)
}

// address returns the address of the page at path as it was asked for.
func (q inquiry) address(path string) string {
	return address(path, q.periodQuery(), q.keep)
}

// periodQuery returns the parameters of the period, or none if they are not valid.
func (q inquiry) periodQuery() url.Values {
	if q.periodErr != nil {
		return nil
	}
	return q.period.query()
}

// address returns the address of a page with the parameters of several sets.
func address(path string, sets ...url.Values) string {
	merged := url.Values{}
	for _, set := range sets {
		for name, values := range set {
			merged[name] = values
		}
	}
	if len(merged) == 0 {
		return path
	}
	return path + "?" + merged.Encode()
}

// historyPart is what the history sections of all pages share.
type historyPart struct {
	URL     string // Of this section alone, or of its page.
	Refresh int    // Seconds. Zero for no automatic refresh.
	Message *message
	Range   string // What the answer covers. Empty if nothing was read.
	Read    string // When it was read.
	Zone    string
}

// newHistoryPart returns the part before any history is read. If the history cannot be
// read at all, it holds the reason as its message.
func newHistoryPart(url string, latest snapshot, period Period, now time.Time, zone *time.Location) historyPart {
	part := historyPart{URL: url, Zone: zone.String()}
	if err := latest.historyError(); err != nil {
		part.Message = errorMessage(err)
		if latest.err != nil {
			part.Refresh = liveInterval // Asking again costs little until ResMan answers.
		}
		return part
	}
	part.Read = "Read at " + now.In(zone).Format("15:04") + "."
	if period.Key == defaultPeriod {
		part.Refresh = historyInterval
		part.Read = fmt.Sprintf("Read at %s, again every %d minutes.", now.In(zone).Format("15:04"), part.Refresh/60)
	}
	part.Range = formatRange(reportapi.Range{Start: period.Start, End: period.End}, zone)
	return part
}

// fail puts a message in the place of the history that err prevented.
func (p *historyPart) fail(notice *message, err error) {
	p.Message = notice
	switch {
	case errors.Is(err, reportapi.ErrHistoryDisabled), errors.Is(err, reportapi.ErrHistoryTooLarge):
		p.Refresh = 0 // It would fail again.
	case daemonAway(err):
		p.Refresh = liveInterval
	}
}

// renderSection answers with a page, or with its history section alone if the page
// itself asks for it.
func (s *server) renderSection(w http.ResponseWriter, r *http.Request, q inquiry, page string, view, history any) {
	switch {
	case r.Header.Get("HX-Request") == "" && q.periodErr != nil:
		s.render(w, http.StatusBadRequest, page, "layout", view)
	case r.Header.Get("HX-Request") == "":
		s.render(w, http.StatusOK, page, "layout", view)
	case q.periodErr != nil:
		http.Error(w, q.periodErr.Error(), http.StatusBadRequest)
	default:
		s.render(w, http.StatusOK, page, "history", history)
	}
}

// retentionNote tells that a period begins before the oldest data, or is empty.
func (q inquiry) retentionNote(days int, format string) string {
	if !beyond(q.period, q.now, days) {
		return ""
	}
	return fmt.Sprintf(format, days)
}
