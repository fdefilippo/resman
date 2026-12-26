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
