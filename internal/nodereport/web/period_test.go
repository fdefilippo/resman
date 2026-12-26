package web

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func rome(t *testing.T) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func TestParsePeriod(t *testing.T) {
	zone := rome(t)
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, zone)
	day := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 0, 0, 0, 0, zone) }
	for _, tt := range []struct {
		query      string
		key        string
		start, end time.Time
		length     time.Duration
		message    string
	}{
		{query: "", key: "24h", start: now.Add(-24 * time.Hour), end: now},
		{query: "period=24h", key: "24h", start: now.Add(-24 * time.Hour), end: now},
		{query: "period=7d", key: "7d", end: now, length: 7 * 24 * time.Hour},
		{query: "period=30d", key: "30d", end: now, length: 30 * 24 * time.Hour},
		{query: "period=12m", key: "12m", end: now, length: 365 * 24 * time.Hour},
		{query: "period=custom&from=2026-10-25&to=2026-10-25", key: "custom", start: day(10, 25), end: day(10, 26), length: 25 * time.Hour},
		{query: "period=custom&from=2026-03-29&to=2026-03-29", key: "custom", start: day(3, 29), end: day(3, 30), length: 23 * time.Hour},
		{query: "period=custom&from=2026-12-25&to=2026-12-26", key: "custom", start: day(12, 25), end: now},
		{query: "period=custom&from=2025-12-26&to=2026-12-26", key: "custom", end: now, length: 365*24*time.Hour + 15*time.Hour},
		{query: "period=custom&from=2025-12-25&to=2026-12-26", message: "366 days"},
		// 366 days, one of them with 25 hours, and one day more.
		{query: "period=custom&from=2024-10-27&to=2025-10-27", key: "custom", length: 366*24*time.Hour + time.Hour},
		{query: "period=custom&from=2024-10-27&to=2025-10-28", message: "366 days"},
		// 367 days that lose an hour are still too many.
		{query: "period=custom&from=2025-03-29&to=2026-03-30", message: "366 days"},
		{query: "period=custom&from=2020-01-01&to=2020-02-01", key: "custom", length: 32 * 24 * time.Hour},
		{query: "period=custom", message: "first and the last day"},
		{query: "period=custom&from=2026-12-01", message: "first and the last day"},
		{query: "period=custom&to=2026-12-01", message: "first and the last day"},
		{query: "period=custom&from=2026-12-02&to=2026-12-01", message: "before the first"},
		{query: "period=custom&from=2026-02-30&to=2026-12-01", message: "valid date"},
		{query: "period=custom&from=2026-12-01&to=yesterday", message: "valid date"},
		{query: "period=custom&from=2027-01-01&to=2027-01-02", message: "not begun"},
		{query: "period=1y", message: "not known"},
	} {
		t.Run(tt.query, func(t *testing.T) {
			query, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			period, err := ParsePeriod(query, now, zone)
			if tt.message != "" {
				if err == nil || !strings.Contains(err.Error(), tt.message) {
					t.Fatalf("ParsePeriod() = %+v, %v; want an error with %q", period, err, tt.message)
				}
				return
			}
			if err != nil || period.Key != tt.key ||
				!tt.start.IsZero() && !period.Start.Equal(tt.start) || !tt.end.IsZero() && !period.End.Equal(tt.end) ||
				tt.length != 0 && period.End.Sub(period.Start) != tt.length {
				t.Fatalf("ParsePeriod() = %+v (%v), %v", period, period.End.Sub(period.Start), err)
			}
			// The links of a page must lead back to the same period.
			again, err := ParsePeriod(period.query(), now, zone)
			if err != nil || !again.Start.Equal(period.Start) || !again.End.Equal(period.End) || again.Key != period.Key {
				t.Errorf("period of its own query %q = %+v, %v", period.query().Encode(), again, err)
			}
		})
	}
}

// Where the clock skips midnight, a day starts later. Where midnight occurs twice, it
// starts at the first one.
func TestCustomDaysWhereTheClockChangesAtMidnight(t *testing.T) {
	for _, tt := range []struct {
		zone, day  string
		start, end string // UTC.
	}{
		{"Europe/Rome", "2026-03-29", "2026-03-28T23:00:00Z", "2026-03-29T22:00:00Z"},
		{"Europe/Rome", "2026-10-25", "2026-10-24T22:00:00Z", "2026-10-25T23:00:00Z"},
		{"America/Santiago", "2026-09-05", "2026-09-05T04:00:00Z", "2026-09-06T04:00:00Z"},
		{"America/Santiago", "2026-09-06", "2026-09-06T04:00:00Z", "2026-09-07T03:00:00Z"},
		{"America/Santiago", "2026-04-04", "2026-04-04T03:00:00Z", "2026-04-05T04:00:00Z"},
		{"Africa/Cairo", "2026-04-23", "2026-04-22T22:00:00Z", "2026-04-23T22:00:00Z"},
		{"Africa/Cairo", "2026-04-24", "2026-04-23T22:00:00Z", "2026-04-24T21:00:00Z"},
		{"Asia/Beirut", "2026-03-28", "2026-03-27T22:00:00Z", "2026-03-28T22:00:00Z"},
		{"Asia/Beirut", "2026-03-29", "2026-03-28T22:00:00Z", "2026-03-29T21:00:00Z"},
		{"America/Havana", "2025-11-02", "2025-11-02T04:00:00Z", "2025-11-03T05:00:00Z"},
	} {
		t.Run(tt.zone+" "+tt.day, func(t *testing.T) {
			zone, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			query := url.Values{"period": {"custom"}, "from": {tt.day}, "to": {tt.day}}
			now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
			period, err := ParsePeriod(query, now, zone)
			if err != nil {
				t.Fatal(err)
			}
			if start, end := period.Start.UTC().Format(time.RFC3339), period.End.UTC().Format(time.RFC3339); start != tt.start || end != tt.end {
				t.Errorf("%s to %s, want %s to %s", start, end, tt.start, tt.end)
			}
			if from, to := period.days(); from != tt.day || to != tt.day {
				t.Errorf("days = %s, %s", from, to)
			}
		})
	}
}

func TestHostZone(t *testing.T) {
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for name, want := range map[string]string{
		"Europe/Rome": "Europe/Rome 14:00", "UTC": "UTC 12:00", "UTC+05:30": "UTC+05:30 17:30", "UTC-03:00": "UTC-03:00 09:00",
		"": "UTC 12:00", "Nowhere/Land": "UTC 12:00", "Local": "UTC 12:00",
	} {
		if zone := hostZone(name); zone.String()+" "+at.In(zone).Format("15:04") != want {
			t.Errorf("hostZone(%q) = %s, %s; want %s", name, zone, at.In(zone).Format("15:04"), want)
		}
	}
}
