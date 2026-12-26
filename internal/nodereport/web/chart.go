package web

import (
	"cmp"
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

// maxSeries is a limit of the reader. Lines cross, so every pair of colours must differ,
// also with a red-green colour vision deficiency. A fourth colour of the palette is too
// close to one of these three.
const maxSeries = reportapi.MaxRankedUsers

// The colours of the series on a light and on a dark page. Two of the light ones have a
// contrast below 3:1 with the page, so a chart always comes with its figures.
var (
	lightColours = [maxSeries]string{"#257de0", "#f47230", "#00b894"}
	darkColours  = [maxSeries]string{"#338ced", "#e76624", "#00a888"}
)

// maxChartBuckets exceeds what the daemon returns for one series.
const maxChartBuckets = 1000

// ChartSeries is one line of a chart: the averages of its points. Names must differ,
// and so must keys.
type ChartSeries struct {
	Name   string
	Key    int // Chooses the colour. For a user, the UID.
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
// become a function. A bucket without a known value interrupts the line. A known value
// between two of them has no line, so it gets a mark in the colour of its series.
//
// The colours follow the keys of the series, not their order, so a user keeps the same
// colour when the ranking changes: see seriesColours.
func LineChart(title, unit string, series []ChartSeries, bucket time.Duration, zone *time.Location) (template.JS, error) {
	grid, err := newChartGrid(series, bucket)
	if err != nil {
		return "", fmt.Errorf("chart %q: %w", title, err)
	}
	light, dark, err := seriesColours(series)
	if err != nil {
		return "", fmt.Errorf("chart %q: %w", title, err)
	}
	top := "40" // Below the legend.
	if len(series) == 1 {
		top = "12"
	}
	line := charts.NewLine()
	line.SetGlobalOptions(
		charts.WithAnimation(false),
		charts.WithTitleOpts(opts.Title{Title: title + ", " + unit, Show: opts.Bool(false)}),
		charts.WithLegendOpts(opts.Legend{Show: opts.Bool(len(series) > 1), Type: "scroll", Left: "0", Top: "0", Icon: "roundRect", ItemWidth: 14, ItemHeight: 4}),
		charts.WithTooltipOpts(opts.Tooltip{Show: opts.Bool(true), Trigger: "axis"}),
		charts.WithGridOpts(opts.Grid{Left: "8", Right: "8", Top: top, Bottom: "8", ContainLabel: opts.Bool(true)}),
		charts.WithXAxisOpts(opts.XAxis{Type: "category", BoundaryGap: opts.Bool(false), AxisLabel: &opts.AxisLabel{HideOverlap: opts.Bool(true)}}),
		charts.WithYAxisOpts(opts.YAxis{Type: "value", Min: 0}),
	)
	line.SetXAxis(grid.labels(zone, func(clock, date string) string { return clock + "\n" + date }))
	for i, one := range series {
		options := []charts.SeriesOpts{charts.WithLineChartOpts(opts.LineChart{ShowSymbol: opts.Bool(false), ConnectNulls: opts.Bool(false)})}
		if marks := isolatedSamples(grid.values[i]); len(marks) > 0 {
			options = append(options, charts.WithMarkPointNameCoordItemOpts(marks...),
				charts.WithMarkPointStyleOpts(opts.MarkPointStyle{SymbolSize: 6, Label: &opts.Label{Show: opts.Bool(false)}}))
		}
		line.AddSeries(one.Name, nil, options...)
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

// isolatedSamples returns a mark for each known value without a known one beside it.
// ECharts does not draw the symbol of a single value while showSymbol is false.
func isolatedSamples(values []*float64) []opts.MarkPointNameCoordItem {
	known := func(i int) bool { return i >= 0 && i < len(values) && values[i] != nil }
	var marks []opts.MarkPointNameCoordItem
	for i := range values {
		if known(i) && !known(i-1) && !known(i+1) {
			marks = append(marks, opts.MarkPointNameCoordItem{Coordinate: []any{i, *values[i]}, Symbol: "circle"})
		}
	}
	return marks
}

// seriesColours gives each series the colour of its key modulo the number of colours.
// If several want the same one, the lowest key gets it, and the others get the free ones
// in the order of their keys. So a user who joins or leaves can change the colour only of
// users in a collision.
func seriesColours(series []ChartSeries) (light, dark []string, err error) {
	if len(series) > maxSeries {
		return nil, nil, fmt.Errorf("%d series, but only %d colours", len(series), maxSeries)
	}
	order, names := make([]int, len(series)), map[string]bool{}
	for i, one := range series {
		order[i], names[one.Name] = i, true
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(series[a].Key, series[b].Key) })
	for i := 1; i < len(order); i++ {
		if series[order[i-1]].Key == series[order[i]].Key {
			return nil, nil, errors.New("two series have the same key")
		}
	}
	if len(names) != len(series) {
		return nil, nil, errors.New("two series have the same name")
	}

	var taken [maxSeries]bool
	light, dark = make([]string, len(series)), make([]string, len(series))
	assign := func(i, slot int) {
		taken[slot], light[i], dark[i] = true, lightColours[slot], darkColours[slot]
	}
	var displaced []int
	for _, i := range order {
		if slot := (series[i].Key%maxSeries + maxSeries) % maxSeries; taken[slot] {
			displaced = append(displaced, i)
		} else {
			assign(i, slot)
		}
	}
	for _, i := range displaced {
		assign(i, slices.Index(taken[:], false))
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
	Nested          bool   // Its heading is below another one of the page, not of the page itself.
	Note            string // What the chart cannot show. Empty if there is nothing to say.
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
