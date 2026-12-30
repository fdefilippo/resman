package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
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

// outsideLink matches a link to the project whose text is its address.
var outsideLink = regexp.MustCompile(`<a href="https://github\.com/fdefilippo/resman">https://github\.com/fdefilippo/resman</a>`)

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
		// A link loads nothing by itself.
		content = outsideLink.ReplaceAll(content, nil)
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

func TestAcceptsGzip(t *testing.T) {
	for _, tt := range []struct {
		headers []string
		want    bool
	}{
		{nil, false},
		{[]string{""}, false},
		{[]string{"gzip, deflate, br, zstd"}, true},
		{[]string{"br", "GZIP"}, true},
		{[]string{"deflate ; q=1.0 ,gzip ; Q=0.5"}, true},
		{[]string{"x-gzip"}, true},
		{[]string{"gzip;q=0"}, false},
		{[]string{"gzip;q=0.000, *"}, false},
		{[]string{"*, gzip;q=0"}, false},
		{[]string{"*"}, true},
		{[]string{"*;q=0"}, false},
		{[]string{"br, identity"}, false},
		{[]string{"identity;q=0.5, gzip;q=1.0"}, true},
		{[]string{"identity, gzip;q=0.5"}, false},
		{[]string{"gzip;q=many"}, false},
		{[]string{"gzip;q=NaN"}, false},
		{[]string{"gzippy"}, false},
	} {
		if got := acceptsGzip(tt.headers); got != tt.want {
			t.Errorf("acceptsGzip(%q) = %t", tt.headers, got)
		}
	}
}

func TestAssetEncodings(t *testing.T) {
	f := newFixture(t)
	stranger := f.browser()
	for name, contentType := range map[string]string{
		"tabler.min.css": "text/css; charset=utf-8", "app.js": "text/javascript; charset=utf-8", "favicon.svg": "image/svg+xml",
	} {
		t.Run(name, func(t *testing.T) {
			original, err := os.ReadFile("assets/" + name)
			if err != nil {
				t.Fatal(err)
			}
			url, err := f.handler.assets.url(name)
			if sum := sha256.Sum256(original); err != nil || !strings.Contains(url, hex.EncodeToString(sum[:8])) {
				t.Fatalf("the URL %s is not from the original bytes, %v", url, err)
			}
			tags := map[string]string{}
			for accept, encoding := range map[string]string{"": "", "gzip;q=0": "", "gzip, br": "gzip"} {
				answer := stranger.get(url, "Accept-Encoding", accept)
				header, body := answer.Header(), answer.Body.Bytes()
				if answer.Code != http.StatusOK || header.Get("Content-Encoding") != encoding || header.Get("Content-Type") != contentType ||
					header.Get("Vary") != "Accept-Encoding" || header.Get("Accept-Ranges") != "none" || header.Get("Content-Length") != strconv.Itoa(len(body)) {
					t.Errorf("%q: status %d, %d bytes, %v", accept, answer.Code, len(body), header)
				}
				if encoding == "gzip" {
					if len(body) >= len(original) {
						t.Errorf("%d bytes became %d", len(original), len(body))
					}
					reader, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					if body, err = io.ReadAll(reader); err != nil {
						t.Fatal(err)
					}
				}
				if !bytes.Equal(body, original) {
					t.Errorf("%q: other content", accept)
				}
				tag := header.Get("ETag")
				if !strings.HasPrefix(tag, `"`) {
					t.Errorf("%q: %s is not a strong ETag", accept, tag)
				}
				tags[encoding] = tag

				head := stranger.send(stranger.request(http.MethodHead, url, nil, "Accept-Encoding", accept))
				if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != header.Get("Content-Length") || head.Header().Get("ETag") != tag {
					t.Errorf("%q: HEAD gives %d, %d bytes, %v", accept, head.Code, head.Body.Len(), head.Header())
				}
				ranged := stranger.get(url, "Accept-Encoding", accept, "Range", "bytes=0-3")
				if ranged.Code != http.StatusOK || ranged.Header().Get("Content-Length") != header.Get("Content-Length") {
					t.Errorf("%q: a range gives %d, %v", accept, ranged.Code, ranged.Header())
				}
				for _, match := range []string{tag, "W/" + tag, `"other", ` + tag, "*"} {
					same := stranger.get(url, "Accept-Encoding", accept, "If-None-Match", match)
					if same.Code != http.StatusNotModified || same.Body.Len() != 0 || same.Header().Get("ETag") != tag || same.Header().Get("Vary") != "Accept-Encoding" ||
						same.Header().Get("Cache-Control") != header.Get("Cache-Control") || same.Header().Get("Content-Length") != "" || same.Header().Get("Content-Encoding") != "" {
						t.Errorf("%q: If-None-Match %s gives %d, %v", accept, match, same.Code, same.Header())
					}
				}
			}
			if tags[""] == tags["gzip"] {
				t.Errorf("both variants have the ETag %s", tags[""])
			}
			// The copy that a browser has is of the other variant.
			if answer := stranger.get(url, "Accept-Encoding", "gzip", "If-None-Match", tags[""]); answer.Code != http.StatusOK {
				t.Errorf("the ETag of the other variant gives %d", answer.Code)
			}
		})
	}
}

// A page holds the form token beside text that a request can influence, so its
// compressed length would give the token away.
func TestPagesAreNotCompressed(t *testing.T) {
	f := newFixture(t)
	f.busyHost()
	b := f.signedIn()
	for _, path := range []string{"/login", "/", "/overview/live", "/overview/history"} {
		answer := b.get(path, "Accept-Encoding", "gzip")
		if answer.Header().Get("Content-Encoding") != "" || !strings.Contains(answer.Body.String(), "<") {
			t.Errorf("%s: %v", path, answer.Header())
		}
	}
}
