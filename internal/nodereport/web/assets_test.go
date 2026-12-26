package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

// notice is one table row of THIRD-PARTY.md.
type notice struct{ version, origin, licence, sum string }

func readNotices(t *testing.T) map[string]notice {
	t.Helper()
	text, err := os.ReadFile("assets/THIRD-PARTY.md")
	if err != nil {
		t.Fatal(err)
	}
	notices := map[string]notice{}
	for line := range strings.Lines(string(text)) {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 5 {
			continue
		}
		for i := range cells {
			cells[i] = strings.Trim(strings.TrimSpace(cells[i]), "`")
		}
		notices[cells[0]] = notice{version: cells[1], origin: cells[2], licence: cells[3], sum: cells[4]}
	}
	return notices
}

func TestVendoredAssets(t *testing.T) {
	notices := readNotices(t)
	ours := map[string]bool{"app.css": true, "app.js": true, "favicon.svg": true, "THIRD-PARTY.md": true}
	seen := 0
	err := fs.WalkDir(os.DirFS("assets"), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || ours[name] {
			return err
		}
		content, err := os.ReadFile(path.Join("assets", name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		row, found := notices[name]
		switch {
		case !found:
			t.Errorf("%s has no row in THIRD-PARTY.md", name)
		case row.sum != hex.EncodeToString(sum[:]):
			t.Errorf("%s: SHA-256 %x, THIRD-PARTY.md says %s", name, sum, row.sum)
		case row.version == "" || row.origin == "" || row.licence == "":
			t.Errorf("%s: incomplete row %+v", name, row)
		}
		seen++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 3 {
		t.Fatalf("only %d vendored files were checked", seen)
	}
}

// Our own files must work under the Content Security Policy and load nothing from
// another site.
func TestOwnAssetsHaveNoInlineCode(t *testing.T) {
	templates, err := fs.Glob(os.DirFS("."), "templates/*.html")
	if err != nil || len(templates) < 3 {
		t.Fatalf("templates = %v, %v", templates, err)
	}
	inlineScript := regexp.MustCompile(`<script(?:\s+type="application/json"[^>]*|[^>]*\ssrc=[^>]*)>`)
	for _, name := range append(templates, "assets/app.css", "assets/app.js") {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"http://", "https://", "style=", "onclick", "hx-on", "js:", "<style"} {
			if strings.Contains(string(content), forbidden) {
				t.Errorf("%s contains %q", name, forbidden)
			}
		}
		if strings.Count(string(content), "<script") != len(inlineScript.FindAllString(string(content), -1)) {
			t.Errorf("%s contains an inline script", name)
		}
	}
}

var assetURL = regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)

func TestAssetsAreServedBeforeSignIn(t *testing.T) {
	f := newFixture(t)
	stranger := f.browser()
	found := assetURL.FindAllStringSubmatch(stranger.get("/login").Body.String(), -1)
	found = append(found, assetURL.FindAllStringSubmatch(f.signedIn().get("/").Body.String(), -1)...)
	types := map[string]string{".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml"}
	names := map[string]bool{}
	for _, match := range found {
		answer := stranger.get(match[1])
		header := answer.Result().Header
		if answer.Code != http.StatusOK || answer.Body.Len() == 0 || header.Get("Content-Type") != types[path.Ext(match[1])] {
			t.Errorf("%s: status %d, %d bytes, %q", match[1], answer.Code, answer.Body.Len(), header.Get("Content-Type"))
		}
		if header.Get("Cache-Control") != "public, max-age=31536000, immutable" || header.Get("Content-Security-Policy") != contentSecurityPolicy || header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", match[1], header)
		}
		names[path.Base(match[1])] = true
	}
	for _, name := range []string{"tabler.min.css", "app.css", "app.js", "favicon.svg", "htmx.min.js", "echarts.common.min.js"} {
		if !names[name] {
			t.Errorf("no page refers to %s", name)
		}
	}
	for _, absent := range []string{"/assets/000000000000/app.css", "/assets/THIRD-PARTY.md", "/assets/", "/assets/x/licenses/htmx.txt"} {
		if answer := stranger.get(absent); answer.Code != http.StatusNotFound || answer.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: status %d, %v", absent, answer.Code, answer.Header())
		}
	}
}
