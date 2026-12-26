package web

import (
	"encoding/json"
	"fmt"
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
			MarkPoint    *struct {
				SymbolSize float64 `json:"symbolSize"`
				Label      struct {
					Show *bool `json:"show"`
				} `json:"label"`
				Data []struct {
					Coord  [2]float64 `json:"coord"`
					Symbol string     `json:"symbol"`
				} `json:"data"`
			} `json:"markPoint"`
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
		{Name: "rossi", Key: 1002, Points: []reportapi.Point{at(0, 1), at(1, 2.00049), at(3, 4)}},
		{Name: hostile, Key: 1001, Points: []reportapi.Point{at(1, 0), {Start: start.Add(2 * bucket), Value: reportapi.Aggregate{Samples: 3}}, at(4, 5)}},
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

	// The colours belong to the users, in every order.
	reversed, err := LineChart("CPU by user", "cores", []ChartSeries{series[1], series[0]}, bucket, zone)
	if err != nil {
		t.Fatal(err)
	}
	other := decodeChart(t, reversed)
	if len(chart.Option.Color) != 2 || chart.Option.Color[0] != other.Option.Color[1] || chart.Option.Color[1] != other.Option.Color[0] ||
		chart.Dark[0] != other.Dark[1] || chart.Dark[1] != other.Dark[0] || chart.Option.Color[0] == chart.Option.Color[1] {
		t.Errorf("colours = %v and %v, dark %v and %v", chart.Option.Color, other.Option.Color, chart.Dark, other.Dark)
	}

	single, err := LineChart("CPU", "cores", series[:1], bucket, zone)
	if err != nil || decodeChart(t, single).Option.Legend.Show {
		t.Errorf("one series has a legend: %s, %v", single, err)
	}
}

// A line needs two samples side by side, so a chart marks those without a neighbour.
func TestLineChartMarksIsolatedSamples(t *testing.T) {
	start := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		// samples has a line for each user: a digit is a known value, "-" an unknown one
		// and " " a missing bucket.
		samples []string
		want    [][][2]float64 // By user: bucket and value.
	}{
		{"only one", []string{"-----3-----"}, [][][2]float64{{{5, 3}}}},
		{"only one bucket", []string{"3"}, [][][2]float64{{{0, 3}}}},
		{"at both ends", []string{"1-22-3"}, [][][2]float64{{{0, 1}, {5, 3}}}},
		{"zero is a value", []string{"-0-"}, [][][2]float64{{{1, 0}}}},
		{"between missing buckets", []string{"1 2 33"}, [][][2]float64{{{0, 1}, {2, 2}}}},
		{"a run of two", []string{"-12-"}, [][][2]float64{nil}},
		{"no gap", []string{"1234"}, [][][2]float64{nil}},
		{"nothing known", []string{"---"}, [][][2]float64{nil}},
		{"each user alone", []string{"-1--22", "3-44--"}, [][][2]float64{{{1, 1}}, {{0, 3}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			series := make([]ChartSeries, len(tt.samples))
			for i, samples := range tt.samples {
				series[i] = ChartSeries{Name: fmt.Sprint(i), Key: i}
				for bucket, sample := range samples {
					point := reportapi.Point{Start: start.Add(time.Duration(bucket) * time.Minute), Value: reportapi.Aggregate{Samples: 1}}
					if sample >= '0' {
						point.Value = known(float64(sample - '0'))
					}
					if sample != ' ' {
						series[i].Points = append(series[i].Points, point)
					}
				}
			}
			encoded, err := LineChart("CPU", "cores", series, time.Minute, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			for i, one := range decodeChart(t, encoded).Option.Series {
				if tt.want[i] == nil {
					if one.MarkPoint != nil {
						t.Errorf("series %d has marks: %+v", i, one.MarkPoint)
					}
					continue
				}
				if one.MarkPoint == nil || one.MarkPoint.Label.Show == nil || *one.MarkPoint.Label.Show || one.MarkPoint.SymbolSize != 6 {
					t.Fatalf("series %d: marks = %+v, want some of 6 px without a text", i, one.MarkPoint)
				}
				var got [][2]float64
				for _, mark := range one.MarkPoint.Data {
					got = append(got, mark.Coord)
					if mark.Symbol != "circle" {
						t.Errorf("series %d: symbol = %q", i, mark.Symbol)
					}
				}
				if !slices.Equal(got, tt.want[i]) {
					t.Errorf("series %d: marks at %v, want %v", i, got, tt.want[i])
				}
			}
		})
	}
}

func TestSeriesColours(t *testing.T) {
	blue, orange, green := lightColours[0], lightColours[1], lightColours[2]
	for _, tt := range []struct {
		name string
		keys []int
		want []string
	}{
		{"one user", []int{1001}, []string{green}},
		{"three users", []int{1002, 1000, 1001}, []string{blue, orange, green}},
		// 1005 replaces 1002, and nobody else changes.
		{"another third user", []int{1005, 1000, 1001}, []string{blue, orange, green}},
		{"a third user joins", []int{1000, 1001}, []string{orange, green}},
		// 1003 wants the colour of 1000 and takes the free one, in every order.
		{"collision", []int{1003, 1001, 1000}, []string{blue, green, orange}},
		{"collision in another order", []int{1000, 1003, 1001}, []string{orange, blue, green}},
		// A user without a collision keeps the colour, also after two that collide.
		{"collision before a higher UID", []int{1000, 1003, 1004}, []string{orange, blue, green}},
		{"all collide", []int{1006, 1003, 1000}, []string{green, blue, orange}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			series := make([]ChartSeries, len(tt.keys))
			for i, key := range tt.keys {
				series[i] = ChartSeries{Name: fmt.Sprint(key), Key: key}
			}
			light, dark, err := seriesColours(series)
			if err != nil || !slices.Equal(light, tt.want) {
				t.Fatalf("colours = %v, %v; want %v", light, err, tt.want)
			}
			for i := range light {
				if slices.Index(lightColours[:], light[i]) != slices.Index(darkColours[:], dark[i]) {
					t.Errorf("dark colours = %v do not match %v", dark, light)
				}
			}
		})
	}
}

func TestLineChartRefusals(t *testing.T) {
	start := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	one := []reportapi.Point{{Start: start, Value: known(1)}}
	four := make([]ChartSeries, 4)
	for i := range four {
		four[i] = ChartSeries{Name: string(rune('a' + i)), Key: i, Points: one}
	}
	for name, tt := range map[string]struct {
		series []ChartSeries
		bucket time.Duration
	}{
		"no width":     {four[:1], 0},
		"no points":    {[]ChartSeries{{Name: "a"}}, time.Minute},
		"four users":   {four, time.Minute},
		"same name":    {[]ChartSeries{four[0], {Name: "a", Key: 7, Points: one}}, time.Minute},
		"same key":     {[]ChartSeries{four[0], {Name: "z", Points: one}}, time.Minute},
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
