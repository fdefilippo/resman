package web

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/fdefilippo/resman/internal/nodereport/session"
)

// download is the link to the rows of a table as a CSV file. It is a plain link, without
// the attribute "download": with it, a browser would save the sign-in page as the file
// when the session has ended.
type download struct {
	URL        string
	Incomplete bool
}

// csvFile is the CSV form of a table.
type csvFile struct {
	page       string // For the file name and the log.
	header     []string
	rows       [][]string
	incomplete bool // The daemon returned only a part of the rows.
}

// sendCSV answers with a file and logs the download. An incomplete file says so in its
// name: a remark inside would no longer be CSV, and the name stays with the file.
func (s *server) sendCSV(w http.ResponseWriter, r *http.Request, q inquiry, current session.Session, file csvFile) {
	remote, err := remoteAddress(r)
	if err != nil {
		s.internalError(w, "Read the browser address", err)
		return
	}
	var content bytes.Buffer
	if err := writeCSV(&content, file.header, file.rows); err != nil {
		s.internalError(w, "Write a CSV file", err)
		return
	}
	s.Log.Info("CSV download", "account", current.Username, "remote", remote, "page", file.page, "period", q.period.name())
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+csvFileName(q.latest.status.Host, file.page, q.period, file.incomplete)+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content.Bytes()) // It fails only when the browser has left.
}

// refuseCSV answers a request for a file with a page that says why there is none. The
// error comes from the inquiry or, with the name of the request, from the daemon.
func (s *server) refuseCSV(w http.ResponseWriter, q inquiry, current session.Session, path, request string, err error) {
	view := noticeView{layoutView: newLayoutView(path, "No CSV file", q.latest, current), Back: address(path, q.period.query())}
	code := http.StatusServiceUnavailable
	switch {
	case q.periodErr != nil:
		code, view.Back = http.StatusBadRequest, path
		view.Message = &message{Problem: true, Text: q.periodErr.Error()}
	case request == "":
		view.Message = errorMessage(err)
	default:
		view.Message = s.historyMessage(request, err)
	}
	s.render(w, code, "notice.html", "layout", view)
}

// noticeView is a page with a message only.
type noticeView struct {
	layoutView
	Message *message
	Back    string
}

// writeCSV writes a table for a spreadsheet: no cell can become a formula.
func writeCSV(w io.Writer, header []string, rows [][]string) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(header); err != nil {
		return fmt.Errorf("write the CSV header: %w", err)
	}
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = neutralCell(cell)
		}
		if err := writer.Write(cells); err != nil {
			return fmt.Errorf("write a CSV row: %w", err)
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return fmt.Errorf("write CSV: %w", err)
	}
	return nil
}

var plainNumber = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// neutralCell puts an apostrophe before a cell that a spreadsheet could take for a
// formula. Some programs trim a cell first, so characters that show nothing do not hide
// the start of a formula. The wide forms count too: Excel accepts them in some languages.
func neutralCell(cell string) string {
	if cell == "" || plainNumber.MatchString(cell) {
		return cell
	}
	visible := strings.TrimLeftFunc(cell, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
	if strings.ContainsRune("\t\r\n", rune(cell[0])) || visible != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(visible)[0]) {
		return "'" + cell
	}
	return cell
}

var unsafeInFileName = regexp.MustCompile(`[^A-Za-z0-9.-]+`)

// csvFileName returns a name of letters, digits and "._-" only.
func csvFileName(host, page string, period Period, incomplete bool) string {
	host = unsafeInFileName.ReplaceAllString(host, "-")
	if host == "" {
		host = "host"
	}
	name := "resman_" + host[:min(len(host), 64)] + "_" + page + "_" + period.name()
	if period.Key != customPeriod {
		name += "_until_" + period.End.Format("20060102T1504")
	}
	if incomplete {
		name += "_incomplete"
	}
	return name + ".csv"
}

// The functions below write cells. An unknown value is an empty cell.

// csvNumber writes a value in another unit.
func csvNumber(value *float64, factor float64, decimals int) string {
	if value == nil {
		return ""
	}
	return strconv.FormatFloat(*value*factor, 'f', decimals, 64)
}

func csvInteger[T int | int64 | uint64](value *T) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(*value)
}

func csvText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// csvTime includes the offset from UTC.
func csvTime(at time.Time, zone *time.Location) string {
	return at.In(zone).Format(time.RFC3339)
}
