package web

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// Every whole page has the notice that app.js opens, closed, and no refreshed part has it.
func TestPagesHaveTheWaitNotice(t *testing.T) {
	const notice = `<dialog id="wait" class="report-wait" aria-labelledby="wait-text">`
	for _, path := range []string{"/", "/users", "/users/1001", "/decisions", "/processes", "/users.csv?period=1y"} {
		_, answer := visit(t, path, nil)
		if page := answer.Body.String(); strings.Count(page, "<dialog") != 1 || !strings.Contains(page, notice) || !strings.Contains(page, "Reading data…") {
			t.Errorf("%s: status %d, no closed notice in\n%s", path, answer.Code, page)
		}
	}
	for _, path := range []string{"/overview/live", "/overview/history", "/users/live", "/users/1001/live"} {
		_, answer := visit(t, path, nil)
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), "<dialog") {
			t.Errorf("%s: status %d, or a second notice", path, answer.Code)
		}
	}

	f := newFixture(t)
	first := f.browser().get("/login")
	f.answer(authcheck.OutcomeRefused, nil)
	refused := f.browser().signInAs("anna")
	if refused.Code != http.StatusUnauthorized {
		t.Fatalf("refused sign-in: status %d", refused.Code)
	}
	for _, page := range []string{first.Body.String(), refused.Body.String()} {
		if strings.Count(page, "<dialog") != 1 || !strings.Contains(page, notice) || !strings.Contains(page, "Checking the account…") {
			t.Errorf("no closed notice on the sign-in page\n%s", page)
		}
	}
}

func TestSignInPageNamesTheProject(t *testing.T) {
	page := newFixture(t).browser().get("/login").Body.String()
	for _, text := range []string{
		`<a href="https://github.com/fdefilippo/resman">https://github.com/fdefilippo/resman</a>`,
		`<a href="mailto:info@defilippo.org">info@defilippo.org</a>`,
		"License: GNU GPL v3 or later",
	} {
		if !strings.Contains(page, text) {
			t.Errorf("the sign-in page has no %s", text)
		}
	}
}

// csvMarks returns the cookies of an answer that tell the page about a file.
func csvMarks(answer *http.Response) []*http.Cookie {
	return slices.DeleteFunc(answer.Cookies(), func(cookie *http.Cookie) bool { return cookie.Name != csvCookie })
}

// The page stays when a file arrives, so app.js waits for another value of the cookie.
func TestCSVMark(t *testing.T) {
	seen := map[string]bool{}
	for _, path := range []string{"/users.csv", "/users/1001.csv", "/decisions.csv", "/processes.csv"} {
		_, answer := visit(t, path, nil)
		marks := csvMarks(answer.Result())
		if answer.Code != http.StatusOK || len(marks) != 1 {
			t.Errorf("%s: status %d, cookies %v", path, answer.Code, marks)
			continue
		}
		mark := marks[0]
		if mark.Value == "" || seen[mark.Value] {
			t.Errorf("%s: the value %q is empty or not new", path, mark.Value)
		}
		seen[mark.Value] = true
		if mark.HttpOnly || !mark.Secure || mark.SameSite != http.SameSiteStrictMode || mark.Path != "/" || mark.Domain != "" || mark.MaxAge != 0 {
			t.Errorf("%s: cookie %v", path, mark)
		}
	}

	// These answers replace the page.
	_, failed := visit(t, "/users.csv", func(f *fixture) { f.status.History = reportapi.HistoryDisabled })
	_, page := visit(t, "/users", nil)
	ended := newFixture(t).browser().get("/users.csv")
	for name, answer := range map[string]*http.Response{"failed file": failed.Result(), "page": page.Result(), "no session": ended.Result()} {
		if marks := csvMarks(answer); len(marks) != 0 {
			t.Errorf("%s: cookies %v", name, marks)
		}
	}

	script, err := os.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), csvCookie+"=") {
		t.Errorf("app.js does not read the cookie %s", csvCookie)
	}
}
