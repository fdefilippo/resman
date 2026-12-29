package web

import (
	"cmp"
	"net/url"
	"slices"
)

// sortTable describes a table that can be sorted by each of its columns.
type sortTable[T any] struct {
	prefix   string // Of the parameters sort and order, which tells tables of one page apart.
	columns  []sortColumn[T]
	standard string           // The key of the column that sorts the table if none is chosen.
	ties     func(a, b T) int // The order of rows with equal values.
}

type sortColumn[T any] struct {
	key, label string // The key is the value of the parameter sort.
	ascending  bool   // The first order that its link gives.
	numeric    bool
	value      func(T) sortValue
}

// sortValue is a text or a number.
type sortValue struct {
	text   string
	number float64
	known  bool
}

func numberValue[T int | uint64 | float64](value *T) sortValue {
	if value == nil {
		return sortValue{}
	}
	return sortValue{number: float64(*value), known: true}
}

// sortOrder is the order of a table.
type sortOrder[T any] struct {
	table     *sortTable[T]
	column    sortColumn[T]
	ascending bool
	chosen    bool // By a parameter. Otherwise it is the standard one.
}

// parse reads the parameters sort and order of the table. It has the standard order if they
// name no column.
func (t *sortTable[T]) parse(query url.Values) sortOrder[T] {
	key := query.Get(t.prefix + "sort")
	known := func(column sortColumn[T]) bool { return column.key == key }
	if !slices.ContainsFunc(t.columns, known) {
		key = t.standard
		column := t.columns[slices.IndexFunc(t.columns, known)]
		return sortOrder[T]{table: t, column: column, ascending: column.ascending}
	}
	order := sortOrder[T]{table: t, column: t.columns[slices.IndexFunc(t.columns, known)], chosen: true}
	switch query.Get(t.prefix + "order") {
	case "asc":
		order.ascending = true
	case "desc":
	default:
		order.ascending = order.column.ascending
	}
	return order
}

// parameters returns what parse reads as this order.
func (o sortOrder[T]) parameters() url.Values {
	direction := "desc"
	if o.ascending {
		direction = "asc"
	}
	return url.Values{o.table.prefix + "sort": {o.column.key}, o.table.prefix + "order": {direction}}
}

// sorted returns the rows in this order. Unknown values are last in both directions.
func (o sortOrder[T]) sorted(rows []T) []T {
	return slices.SortedFunc(slices.Values(rows), func(a, b T) int {
		x, y := o.column.value(a), o.column.value(b)
		order := cmp.Or(cmp.Compare(x.text, y.text), cmp.Compare(x.number, y.number))
		if !o.ascending {
			order = -order
		}
		switch {
		case !x.known && !y.known:
			order = 0
		case !x.known:
			order = 1
		case !y.known:
			order = -1
		}
		return cmp.Or(order, o.table.ties(a, b))
	})
}

// columnView is a column heading whose link sorts the table.
type columnView struct {
	ID         string // It lets the focus survive a refresh.
	Label, URL string
	Sort       string // The value of aria-sort. Empty if the table has another order.
	Numeric    bool
}

// headings returns the headings of the table. The one that sorts it reverses the order. The
// link adds its parameters to those of the page.
func (o sortOrder[T]) headings(link func(url.Values) string) []columnView {
	headings := make([]columnView, 0, len(o.table.columns))
	for _, column := range o.table.columns {
		one := columnView{ID: o.table.prefix + "sort-" + column.key, Label: column.label, Numeric: column.numeric}
		next := sortOrder[T]{table: o.table, column: column, ascending: column.ascending}
		if column.key == o.column.key {
			next.ascending, one.Sort = !o.ascending, "descending"
			if o.ascending {
				one.Sort = "ascending"
			}
		}
		one.URL = link(next.parameters())
		headings = append(headings, one)
	}
	return headings
}
