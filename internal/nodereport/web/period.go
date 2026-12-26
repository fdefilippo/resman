package web

import (
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

const (
	defaultPeriod = "24h"
	customPeriod  = "custom"
	dateLayout    = "2006-01-02" // Of a date field.
	maxPeriodDays = 366
)

// Period is the time range of a page. It excludes End.
type Period struct {
	Key        string // 24h, 7d, 30d, 12m or custom.
	Start, End time.Time
}

// periodError is a sentence for the page.
type periodError string

func (e periodError) Error() string { return string(e) }

// periods are the fixed choices, which end now.
var periods = []struct {
	key, label, title string
	length            time.Duration
}{
	{"24h", "24 h", "last 24 hours", 24 * time.Hour},
	{"7d", "7 d", "last 7 days", 7 * 24 * time.Hour},
	{"30d", "30 d", "last 30 days", 30 * 24 * time.Hour},
	{"12m", "12 months", "last 12 months", 365 * 24 * time.Hour},
}

// ParsePeriod reads the parameters period, from and to. The last two are whole days
// in the zone, both included, and apply to a custom period. It fails with a periodError.
func ParsePeriod(query url.Values, now time.Time, zone *time.Location) (Period, error) {
	now = now.In(zone)
	key := query.Get("period")
	if key == "" {
		key = defaultPeriod
	}
	for _, fixed := range periods {
		if key == fixed.key {
			return Period{Key: key, Start: now.Add(-fixed.length), End: now}, nil
		}
	}
	if key != customPeriod {
		return Period{}, periodError("This period is not known. Choose another one.")
	}
	return parseCustomPeriod(query.Get("from"), query.Get("to"), now)
}

func parseCustomPeriod(from, to string, now time.Time) (Period, error) {
	if from == "" || to == "" {
		return Period{}, periodError("Choose the first and the last day of the period.")
	}
	// Days of the calendar, counted in UTC, where all have the same length.
	firstDay, startErr := time.Parse(dateLayout, from)
	lastDay, lastErr := time.Parse(dateLayout, to)
	if startErr != nil || lastErr != nil {
		return Period{}, periodError("A day of the period is not a valid date, such as 2026-12-31.")
	}
	start, end := startOfDay(firstDay, now.Location()), startOfDay(lastDay.AddDate(0, 0, 1), now.Location())
	if end.After(now) {
		end = now
	}
	switch {
	case lastDay.Before(firstDay):
		return Period{}, periodError("The last day is before the first one.")
	case now.Sub(start) < time.Minute: // The daemon answers for whole minutes.
		return Period{}, periodError("This period has not begun yet.")
	case lastDay.Sub(firstDay) >= maxPeriodDays*24*time.Hour || end.Sub(start) > reportapi.MaxHistoryRange:
		return Period{}, periodError("A period can have at most 366 days.")
	}
	return Period{Key: customPeriod, Start: start, End: end}, nil
}

// startOfDay returns the first instant of a day, given as its midnight in UTC. That is
// not always 00:00: where the clock changes at midnight, it can skip that time, or show
// it twice.
func startOfDay(day time.Time, zone *time.Location) time.Time {
	year, month, date := day.Date()
	evening := time.Date(year, month, date, 0, 0, 0, 0, zone).Add(-12 * time.Hour)
	midnight := func(at time.Time) time.Time { // By the clock in use at that time.
		_, offset := at.Zone()
		return day.Add(-time.Duration(offset) * time.Second).In(zone)
	}
	first := midnight(evening)
	_, change := evening.ZoneBounds()
	if change.IsZero() || first.Before(change) {
		return first
	}
	if first = midnight(change); first.Before(change) {
		return change // The clock skipped midnight.
	}
	return first
}

// days returns the first and the last day of a period as date fields.
func (p Period) days() (from, to string) {
	return p.Start.Format(dateLayout), p.End.Add(-time.Nanosecond).Format(dateLayout)
}

// query returns the parameters that ParsePeriod reads as this period.
func (p Period) query() url.Values {
	values := url.Values{"period": {p.Key}}
	if p.Key == customPeriod {
		from, to := p.days()
		values.Set("from", from)
		values.Set("to", to)
	}
	return values
}

// name identifies a period in a file name and in the log.
func (p Period) name() string {
	if p.Key != customPeriod {
		return p.Key
	}
	from, to := p.days()
	return from + "_to_" + to
}

func (p Period) title() string {
	for _, fixed := range periods {
		if p.Key == fixed.key {
			return fixed.title
		}
	}
	return "chosen period"
}

// periodView is the period selector of a page.
type periodView struct {
	Path  string
	Links []periodLink
	// The rest is the form of a custom period.
	Custom           bool
	From, To, Latest string // Date fields.
	Message          string
	Keep             []field // Of the page, sent with the form.
}

type field struct{ Name, Value string }

type periodLink struct {
	Label, URL string
	Active     bool
}

// newPeriodView returns the selector for the page at path. If err, from ParsePeriod,
// is not nil, the form keeps the rejected input. Links and form also send the parameters
// in keep, with one value each.
func newPeriodView(path string, period Period, err error, query url.Values, now time.Time, keep url.Values) periodView {
	view := periodView{Path: path, Custom: err != nil || period.Key == customPeriod, Latest: now.Format(dateLayout)}
	for _, fixed := range periods {
		view.Links = append(view.Links, periodLink{
			Label: fixed.label, URL: address(path, Period{Key: fixed.key}.query(), keep), Active: period.Key == fixed.key,
		})
	}
	for _, name := range slices.Sorted(maps.Keys(keep)) {
		view.Keep = append(view.Keep, field{Name: name, Value: keep.Get(name)})
	}
	custom := Period{Key: customPeriod, Start: period.Start, End: period.End}
	if err != nil {
		view.Message, view.From, view.To = err.Error(), query.Get("from"), query.Get("to")
		custom.Start, custom.End = now.AddDate(0, 0, -1), now
	} else {
		view.From, view.To = period.days()
	}
	view.Links = append(view.Links, periodLink{Label: "Custom", URL: address(path, custom.query(), keep), Active: view.Custom})
	return view
}

// hostZone returns the zone that the daemon names: an IANA name, or an offset such as
// "UTC+01:00". An unknown one gives UTC. Pages always name the zone they use.
func hostZone(name string) *time.Location {
	if strings.HasPrefix(name, "UTC") && len(name) > len("UTC") {
		if at, err := time.Parse("UTC-07:00", name); err == nil {
			_, offset := at.Zone()
			return time.FixedZone(name, offset)
		}
	}
	// "Local" would be the zone of this process.
	if zone, err := time.LoadLocation(name); err == nil && name != "Local" {
		return zone
	}
	return time.UTC
}
