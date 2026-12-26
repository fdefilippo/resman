package web

import (
	"encoding/json"
	"html/template"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

func known(value float64) reportapi.Aggregate {
	return reportapi.Aggregate{Samples: 1, Known: 1, Sum: &value, Min: &value, Max: &value}
}

// decodedChart is what app.js reads.
type decodedChart struct {
	Dark   []string `json:"dark"`
	Option struct {
		Color   []string `json:"color"`
		Tooltip struct {
			RenderMode string `json:"renderMode"`
		} `json:"tooltip"`
		Legend struct {
			Show bool `json:"show"`
		} `json:"legend"`
		XAxis []struct {
			Data []string `json:"data"`
		} `json:"xAxis"`
		YAxis  []json.RawMessage `json:"yAxis"`
		Series []struct {
			Name         string     `json:"name"`
			Data         []*float64 `json:"data"`
			ConnectNulls *bool      `json:"connectNulls"`
		} `json:"series"`
	} `json:"option"`
}

func decodeChart(t *testing.T, encoded template.JS) decodedChart {
	t.Helper()
	var chart decodedChart
	if err := json.Unmarshal([]byte(encoded), &chart); err != nil {
		t.Fatalf("%v in %s", err, encoded)
	}
	return chart
}

func TestLineChart(t *testing.T) {
	const bucket = 15 * time.Minute
	zone := rome(t)
	start := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	at := func(index int, value float64) reportapi.Point {
		return reportapi.Point{Start: start.Add(time.Duration(index) * bucket), Value: known(value)}
	}
	hostile := `</script><img src=x>`
	series := []ChartSeries{
		{Name: "rossi", Points: []reportapi.Point{at(0, 1), at(1, 2.00049), at(3, 4)}},
		{Name: hostile, Points: []reportapi.Point{at(1, 0), {Start: start.Add(2 * bucket), Value: reportapi.Aggregate{Samples: 3}}, at(4, 5)}},
	}
	encoded, err := LineChart("CPU by user", "cores", series, bucket, zone)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(encoded), "<>&") {
		t.Errorf("a name can close the element: %s", encoded)
	}
	chart := decodeChart(t, encoded)
	if got := chart.Option.XAxis[0].Data; len(got) != 5 || got[0] != "15:00\n25 Dec 2026" || got[4] != "16:00\n25 Dec 2026" {
		t.Errorf("times = %q", got)
	}
	one, two, four, five, zero := 1.0, 2.0, 4.0, 5.0, 0.0
	for i, want := range [][]*float64{{&one, &two, nil, &four, nil}, {nil, &zero, nil, nil, &five}} {
		got := chart.Option.Series[i]
		if got.Name != series[i].Name || got.ConnectNulls == nil || *got.ConnectNulls || !slices.EqualFunc(got.Data, want, func(a, b *float64) bool {
			return (a == nil) == (b == nil) && (a == nil || *a == *b)
		}) {
			t.Errorf("series %d = %+v", i, got)
		}
	}
	if strings.Count(string(encoded), "null") < 5 {
		t.Errorf("a missing bucket is not null: %s", encoded)
	}
	if chart.Option.Tooltip.RenderMode != "richText" || !chart.Option.Legend.Show || len(chart.Option.YAxis) != 1 {
		t.Errorf("option = %+v", chart.Option)
	}

	// The colours belong to the users, in every order, and start from the first one.
	reversed, err := LineChart("CPU by user", "cores", []ChartSeries{series[1], series[0]}, bucket, zone)
	if err != nil {
		t.Fatal(err)
	}
	other := decodeChart(t, reversed)
	if len(chart.Option.Color) != 2 || chart.Option.Color[0] != other.Option.Color[1] || chart.Option.Color[1] != other.Option.Color[0] ||
		chart.Dark[0] != other.Dark[1] || chart.Dark[1] != other.Dark[0] || chart.Option.Color[0] == chart.Option.Color[1] {
		t.Errorf("colours = %v and %v, dark %v and %v", chart.Option.Color, other.Option.Color, chart.Dark, other.Dark)
	}
	if !slices.Contains(chart.Option.Color, "#257de0") || !slices.Contains(chart.Option.Color, "#f47230") || !slices.Contains(chart.Dark, "#338ced") {
		t.Errorf("colours = %v, dark %v", chart.Option.Color, chart.Dark)
	}

	single, err := LineChart("CPU", "cores", series[:1], bucket, zone)
	if err != nil || decodeChart(t, single).Option.Legend.Show {
		t.Errorf("one series has a legend: %s, %v", single, err)
	}
}

func TestLineChartRefusals(t *testing.T) {
	start := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	one := []reportapi.Point{{Start: start, Value: known(1)}}
	six := make([]ChartSeries, 6)
	for i := range six {
		six[i] = ChartSeries{Name: string(rune('a' + i)), Points: one}
	}
	for name, tt := range map[string]struct {
		series []ChartSeries
		bucket time.Duration
	}{
		"no width":     {six[:1], 0},
		"no points":    {[]ChartSeries{{Name: "a"}}, time.Minute},
		"six users":    {six, time.Minute},
		"same name":    {[]ChartSeries{six[0], six[0]}, time.Minute},
		"endless axis": {[]ChartSeries{{Name: "a", Points: append(one, reportapi.Point{Start: start.AddDate(1, 0, 0)})}}, time.Minute},
	} {
		if chart, err := LineChart("t", "u", tt.series, tt.bucket, time.UTC); err == nil {
			t.Errorf("%s: %s", name, chart)
		}
	}
}

// On the night that repeats an hour, two buckets have the same clock time.
func TestChartNamesTheOffsetWhenItChanges(t *testing.T) {
	start := time.Date(2026, 10, 24, 23, 0, 0, 0, time.UTC)
	encoded, err := LineChart("t", "u", []ChartSeries{{Name: "a", Points: []reportapi.Point{
		{Start: start, Value: known(1)}, {Start: start.Add(2 * time.Hour), Value: known(1)},
	}}}, time.Hour, rome(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeChart(t, encoded).Option.XAxis[0].Data; got[1] != "02:00 CEST\n25 Oct 2026" || got[2] != "02:00 CET\n25 Oct 2026" {
		t.Errorf("times = %q", got)
	}
}

func TestSpanSeries(t *testing.T) {
	// Buckets of 7 minutes from 10:00, asked from 10:03 to 11:00.
	origin := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	period := reportapi.Range{Start: origin.Add(3 * time.Minute), End: origin.Add(time.Hour)}
	middle := reportapi.Point{Start: origin.Add(21 * time.Minute), Value: known(1)}
	spanned := spanSeries([]ChartSeries{{Name: "a", Points: []reportapi.Point{middle}}, {Name: "b"}}, 7*time.Minute, period)
	points := spanned[0].Points
	if len(points) != 3 || !points[0].Start.Equal(origin) || !points[2].Start.Equal(origin.Add(56*time.Minute)) || points[0].Value.Average() != nil || points[2].Value.Average() != nil {
		t.Errorf("points = %+v", points)
	}
	if empty := spanSeries([]ChartSeries{{Name: "a"}}, 7*time.Minute, period); len(empty[0].Points) != 0 {
		t.Errorf("a user without samples got points: %+v", empty)
	}
}
