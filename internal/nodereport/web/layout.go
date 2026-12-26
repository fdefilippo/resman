package web

import (
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/reportapi"
)

const unknown = "unknown"

// navigation lists the pages, by path.
var navigation = []navigationItem{
	{Path: "/", Label: "Overview"},
	{Path: "/users", Label: "Users"},
	{Path: "/decisions", Label: "Decisions"},
	{Path: "/processes", Label: "Processes"},
}

type navigationItem struct{ Path, Label string }

// layoutView is the part that all pages for signed-in users share. The view of a page
// embeds it.
type layoutView struct {
	Path, Title         string
	Host, Account, CSRF string
	Navigation          []navigationItem
	RefreshFailed       message // Shown by app.js while the last refresh of a part failed.
}

func newLayoutView(path, title string, latest snapshot, current session.Session) layoutView {
	return layoutView{
		Path: path, Title: title, Host: latest.status.Host, Account: current.Username, CSRF: current.CSRF, Navigation: navigation,
		RefreshFailed: message{Problem: true, Title: "This page is not up to date", Text: "The last automatic refresh of the page, or of a part of it, failed. The page tries again by itself."},
	}
}

// parseTemplates returns one set for each page, by file name. A set holds the page and
// the shared templates, so every page can define its own "content".
func parseTemplates(files fs.FS, assetURL func(string) (string, error)) (map[string]*template.Template, error) {
	shared, err := template.New("").Funcs(template.FuncMap{"asset": assetURL}).ParseFS(files, "templates/layout.html", "templates/_*.html")
	if err != nil {
		return nil, fmt.Errorf("parse the shared report templates: %w", err)
	}
	names, err := fs.Glob(files, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("list the report templates: %w", err)
	}
	pages := map[string]*template.Template{}
	for _, name := range names {
		base := path.Base(name)
		if base == "layout.html" || strings.HasPrefix(base, "_") {
			continue
		}
		page, err := shared.Clone()
		if err == nil {
			page, err = page.ParseFS(files, name)
		}
		if err != nil {
			return nil, fmt.Errorf("parse the report template %s: %w", base, err)
		}
		pages[base] = page
	}
	return pages, nil
}

// message is a notice on a page, instead of data or above it.
type message struct {
	Problem     bool // Something is wrong, rather than just absent.
	Title, Text string
}

// errorMessage explains why the daemon gave no data. It never shows err itself.
func errorMessage(err error) *message {
	switch {
	case errors.Is(err, reportapi.ErrProtocolMismatch):
		return &message{Problem: true, Title: "ResMan has another version",
			Text: "The resman service and this report do not understand each other, usually after an update. Restart resman first, then resman-report. If that does not help, install both packages in the same version."}
	case errors.Is(err, errDatabaseClosed):
		return &message{Problem: true, Title: "The history cannot be read", Text: "The resman service could not open the metrics database when it started. Its log has the reason."}
	case errors.Is(err, reportapi.ErrHistoryDisabled):
		return &message{Title: "No history is recorded",
			Text: "METRICS_DB_ENABLED was false when resman started. Set METRICS_DB_ENABLED=true and restart resman to record the history that this page shows."}
	case errors.Is(err, reportapi.ErrHistoryTooLarge):
		return &message{Problem: true, Title: "This period is too long", Text: "The host has too much history to read it at once. Choose a shorter period."}
	case errors.Is(err, reportapi.ErrHistoryUnavailable):
		return &message{Problem: true, Title: "The history cannot be read now", Text: "Try again in a minute, or choose a shorter period."}
	case errors.Is(err, reportapi.ErrUnreachable):
		return &message{Problem: true, Title: "ResMan is not reachable", Text: "The resman service on this host does not answer, so nothing is known about its state."}
	default:
		return &message{Problem: true, Title: "ResMan could not answer", Text: "The log of resman-report has the reason."}
	}
}

func formatUnknown(value *float64, format func(float64) string) string {
	if value == nil {
		return unknown
	}
	return format(*value)
}

// formatNumber writes a value with two decimals.
func formatNumber(value *float64) string {
	return formatUnknown(value, func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) })
}

// formatCores writes a CPU use that is relative to one core, in percent, as cores.
func formatCores(percent *float64) string {
	return formatUnknown(percent, func(v float64) string { return strconv.FormatFloat(v/100, 'f', 2, 64) })
}

// formatShare writes a share of 0 to 1 as a percentage.
func formatShare(share *float64) string {
	return formatUnknown(share, func(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + " %" })
}

func formatBytes(bytes *float64) string {
	return formatUnknown(bytes, func(v float64) string {
		units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
		unit := 0
		for ; v >= 1024 && unit < len(units)-1; unit++ {
			v /= 1024
		}
		if unit == 0 {
			return fmt.Sprintf("%.0f B", v)
		}
		return fmt.Sprintf("%.1f %s", v, units[unit])
	})
}

// formatSize writes an exact number of bytes.
func formatSize(bytes *uint64) string {
	if bytes == nil {
		return unknown
	}
	value := float64(*bytes)
	return formatBytes(&value)
}

// formatCounter writes a count that can be unknown.
func formatCounter[T int | int64 | uint64](count *T) string {
	if count == nil {
		return unknown
	}
	return formatCount(*count)
}

// formatCount separates the thousands.
func formatCount[T int | int64 | uint64](count T) string {
	digits := fmt.Sprint(count)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func formatTime(at time.Time, zone *time.Location) string {
	return at.In(zone).Format("2 Jan 2006 15:04")
}

// formatRecent leaves out the date of today.
func formatRecent(at, now time.Time, zone *time.Location) string {
	at, now = at.In(zone), now.In(zone)
	if at.Format(dateLayout) == now.Format(dateLayout) {
		return at.Format("15:04")
	}
	return at.Format("2 Jan 15:04")
}

func formatRange(period reportapi.Range, zone *time.Location) string {
	return formatTime(period.Start, zone) + " to " + formatTime(period.End, zone)
}

// formatAge writes how long ago something was, in its largest unit.
func formatAge(age time.Duration) string {
	switch seconds := int64(max(0, math.Round(age.Seconds()))); {
	case seconds < 120:
		return fmt.Sprintf("%d s", seconds)
	case seconds < 2*3600:
		return fmt.Sprintf("%d min", seconds/60)
	default:
		return fmt.Sprintf("%d h", seconds/3600)
	}
}

// displayNames returns a different name for each user. Accounts can share a name, and
// one that no longer exists can have none.
func displayNames[T any](users []T, identity func(T) (uid int, username string)) []string {
	count := map[string]int{}
	for _, user := range users {
		_, username := identity(user)
		count[username]++
	}
	names := make([]string, len(users))
	for i, user := range users {
		uid, username := identity(user)
		switch {
		case username == "":
			names[i] = fmt.Sprintf("UID %d", uid)
		case count[username] > 1:
			names[i] = fmt.Sprintf("%s (UID %d)", username, uid)
		default:
			names[i] = username
		}
	}
	return names
}

func usageIdentity(user reportapi.UserUsage) (int, string)     { return user.UID, user.Username }
func currentIdentity(user reportapi.CurrentUser) (int, string) { return user.UID, user.Username }
