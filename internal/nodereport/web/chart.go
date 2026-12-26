package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"slices"
	"time"

	"github.com/go-echarts/go-echarts/v2/charts"
	"github.com/go-echarts/go-echarts/v2/opts"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// The colours of the series, in order, on a light and on a dark page.
var (
	lightColours = []string{"#257de0", "#f47230", "#00b894", "#f2a600", "#ee7fac"}
	darkColours  = []string{"#338ced", "#e76624", "#00a888", "#d28e05", "#e24d8b"}
)

// maxChartBuckets exceeds what the daemon returns for one series.
const maxChartBuckets = 1000

// ChartSeries is one line of a chart: the averages of its points. Names must differ.
type ChartSeries struct {
	Name   string
	Points []reportapi.Point
}

// chartOptions is what app.js reads: the options of Apache ECharts with the colours
// of a light page, and the colours of a dark one.
type chartOptions struct {
	Option map[string]any `json:"option"`
	Dark   []string       `json:"dark"`
}

// richTooltip adds what go-echarts has no field for. The other way to draw a tooltip
// writes style attributes, which our Content Security Policy blocks.
type richTooltip struct {
	opts.Tooltip
	RenderMode string `json:"renderMode"`
}

// LineChart returns the options of a chart as JSON that is safe inside a script
// element. The result has data only: app.js parses it as JSON, so nothing in it can
// become a function. A bucket without a known value interrupts the line.
//
// The colours follow the names of the series, not their order, so a user keeps the
// same colour when the ranking changes.
func LineChart(title, unit string, series []ChartSeries, bucket time.Duration, zone *time.Location) (template.JS, error) {
	grid, err := newChartGrid(series, bucket)
	if err != nil {
		return "", fmt.Errorf("chart %q: %w", title, err)
	}
	light, dark, err := seriesColours(series)
	if err != nil {
		return "", fmt.Errorf("chart %q: %w", title, err)
	}
	line := charts.NewLine()
	line.SetGlobalOptions(
		charts.WithAnimation(false),
		charts.WithTitleOpts(opts.Title{Title: title + ", " + unit, Show: opts.Bool(false)}),
		charts.WithLegendOpts(opts.Legend{Show: opts.Bool(len(series) > 1), Type: "scroll", Left: "0", Top: "0", Icon: "roundRect", ItemWidth: 14, ItemHeight: 4}),
		charts.WithTooltipOpts(opts.Tooltip{Show: opts.Bool(true), Trigger: "axis"}),
		charts.WithGridOpts(opts.Grid{Left: "8", Right: "8", Top: "40", Bottom: "8", ContainLabel: opts.Bool(true)}),
		charts.WithXAxisOpts(opts.XAxis{Type: "category", BoundaryGap: opts.Bool(false), AxisLabel: &opts.AxisLabel{HideOverlap: opts.Bool(true)}}),
		charts.WithYAxisOpts(opts.YAxis{Type: "value", Min: 0}),
	)
	line.SetXAxis(grid.labels(zone, func(clock, date string) string { return clock + "\n" + date }))
	for _, one := range series {
		line.AddSeries(one.Name, nil, charts.WithLineChartOpts(opts.LineChart{ShowSymbol: opts.Bool(false), ConnectNulls: opts.Bool(false)}))
	}
	for i := range line.MultiSeries {
		// opts.LineData leaves an unknown value out instead of writing null.
		line.MultiSeries[i].Data = grid.values[i]
	}
	line.Validate()
	option := line.JSON()
	option["tooltip"] = richTooltip{Tooltip: line.Tooltip, RenderMode: "richText"}
	option["color"] = light
	encoded, err := json.Marshal(chartOptions{Option: option, Dark: dark}) // It escapes <, > and &.
	if err != nil {
		return "", fmt.Errorf("encode chart %q: %w", title, err)
	}
	return template.JS(encoded), nil
}

// seriesColours gives the first colours to the names in alphabetical order.
func seriesColours(series []ChartSeries) (light, dark []string, err error) {
	if len(series) > len(lightColours) {
		return nil, nil, fmt.Errorf("%d series, but only %d colours", len(series), len(lightColours))
	}
	names := make([]string, 0, len(series))
	for _, one := range series {
		names = append(names, one.Name)
	}
	slices.Sort(names)
	if len(slices.Compact(slices.Clone(names))) != len(names) {
		return nil, nil, errors.New("two series have the same name")
	}
	for _, one := range series {
		position, _ := slices.BinarySearch(names, one.Name)
		light, dark = append(light, lightColours[position]), append(dark, darkColours[position])
	}
	return light, dark, nil
}

// chartGrid places the averages of all series on the same buckets, without holes.
type chartGrid struct {
	times  []time.Time
	values [][]*float64 // By series, then by time. Nil is unknown.
}

func newChartGrid(series []ChartSeries, bucket time.Duration) (chartGrid, error) {
	first, last, found := pointBounds(series)
	switch {
	case bucket <= 0:
		return chartGrid{}, errors.New("the buckets have no width")
	case !found:
		return chartGrid{}, errors.New("there are no points")
	case last.Sub(first)/bucket >= maxChartBuckets:
		return chartGrid{}, fmt.Errorf("more than %d buckets", maxChartBuckets)
	}
	grid := chartGrid{times: make([]time.Time, last.Sub(first)/bucket+1), values: make([][]*float64, len(series))}
	for i := range grid.times {
		grid.times[i] = first.Add(time.Duration(i) * bucket)
	}
	for i, one := range series {
		grid.values[i] = make([]*float64, len(grid.times))
		for _, point := range one.Points {
			if average := point.Value.Average(); average != nil {
				rounded := math.Round(*average*1000) / 1000
				grid.values[i][point.Start.Sub(first)/bucket] = &rounded
			}
		}
	}
	return grid, nil
}

// labels names the start of every bucket, as join puts it together. The offset is part of the time when it
// changes on the way, because an hour is then missing or occurs twice.
func (g chartGrid) labels(zone *time.Location, join func(clock, date string) string) []string {
	layout := "15:04"
	_, before := g.times[0].In(zone).Zone()
	if _, after := g.times[len(g.times)-1].In(zone).Zone(); before != after {
		layout = "15:04 MST"
	}
	labels := make([]string, len(g.times))
	for i, at := range g.times {
		labels[i] = join(at.In(zone).Format(layout), at.In(zone).Format("2 Jan 2006"))
	}
	return labels
}

func pointBounds(series []ChartSeries) (first, last time.Time, found bool) {
	for _, one := range series {
		for _, point := range one.Points {
			if !found || point.Start.Before(first) {
				first = point.Start
			}
			if !found || point.Start.After(last) {
				last = point.Start
			}
			found = true
		}
	}
	return first, last, found
}

// spanSeries makes a chart cover the whole period, so that a time without samples at
// its start or end is seen as well. It adds points without a value to the first series.
func spanSeries(series []ChartSeries, bucket time.Duration, period reportapi.Range) []ChartSeries {
	known, _, found := pointBounds(series)
	if !found || bucket <= 0 {
		return series
	}
	// The daemon puts the start of the period inside the first bucket.
	before := (known.Sub(period.Start) + bucket - 1) / bucket
	first := known.Add(-before * bucket)
	last := first.Add((period.End.Sub(first) - 1) / bucket * bucket)
	spanned := slices.Clone(series)
	points := make([]reportapi.Point, 0, len(series[0].Points)+2)
	points = append(points, reportapi.Point{Start: first})
	points = append(points, series[0].Points...)
	spanned[0].Points = append(points, reportapi.Point{Start: last})
	return spanned
}

// scalePoints returns points in another unit.
func scalePoints(points []reportapi.Point, factor float64) []reportapi.Point {
	scale := func(value *float64) *float64 {
		if value == nil {
			return nil
		}
		scaled := *value * factor
		return &scaled
	}
	result := slices.Clone(points)
	for i := range result {
		value := &result[i].Value
		value.Sum, value.Min, value.Max = scale(value.Sum), scale(value.Min), scale(value.Max)
	}
	return result
}

// chartView is a chart with its figures as a table.
type chartView struct {
	ID, Title, Zone string
	Options         template.JS
	Names           []string
	Rows            []chartRow
}

type chartRow struct {
	Time   string
	Values []string
}

// newChartView draws the averages of the series, which format writes in the table.
func newChartView(id, title, unit string, series []ChartSeries, bucket time.Duration, zone *time.Location, format func(*float64) string) (*chartView, error) {
	options, err := LineChart(title, unit, series, bucket, zone)
	if err != nil {
		return nil, err
	}
	grid, err := newChartGrid(series, bucket)
	if err != nil {
		return nil, err
	}
	view := &chartView{ID: id, Title: title + ", " + unit, Zone: zone.String(), Options: options, Rows: make([]chartRow, len(grid.times))}
	for _, one := range series {
		view.Names = append(view.Names, one.Name)
	}
	for i, at := range grid.labels(zone, func(clock, date string) string { return date + " " + clock }) {
		view.Rows[i].Time = at
		for _, values := range grid.values {
			view.Rows[i].Values = append(view.Rows[i].Values, format(values[i]))
		}
	}
	return view, nil
}
