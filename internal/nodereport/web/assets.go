package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

//go:embed assets/*.css assets/*.js assets/*.svg
var assetFiles embed.FS

// assetTypes does not depend on the MIME tables of the host.
var assetTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".svg": "image/svg+xml",
}

// asset is a file in both of its encodings.
type asset struct {
	contentType string
	plain, gzip variant
}

type variant struct {
	content []byte
	etag    string // A checksum of content, so the two variants differ.
}

func newVariant(content []byte) variant {
	return variant{content: content, etag: `"` + shortSum(content) + `"`}
}

func shortSum(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:8])
}

// assets holds the embedded files. The URL of a file contains its checksum, so a
// browser can keep it for good and an upgrade is seen at once.
//
// Only these files are compressed, never a page: it holds the form token beside text
// that a request can influence, and the length of the compressed page would then give
// the token away (BREACH).
type assets struct {
	urls  map[string]string // By file name.
	files map[string]asset  // By URL.
}

// embeddedAssets compresses the files only once, also for the many handlers of the tests.
var embeddedAssets = sync.OnceValues(func() (*assets, error) { return loadAssets(assetFiles) })

func loadAssets(files fs.FS) (*assets, error) {
	result := &assets{urls: map[string]string{}, files: map[string]asset{}}
	names, err := fs.Glob(files, "assets/*")
	if err != nil {
		return nil, fmt.Errorf("list the report assets: %w", err)
	}
	for _, name := range names {
		content, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, fmt.Errorf("read a report asset: %w", err)
		}
		contentType, found := assetTypes[path.Ext(name)]
		if !found {
			return nil, fmt.Errorf("the report asset %s has no known type", name)
		}
		compressed, err := compress(content)
		if err != nil {
			return nil, fmt.Errorf("compress the report asset %s: %w", name, err)
		}
		base := path.Base(name)
		url := "/assets/" + shortSum(content) + "/" + base
		result.urls[base] = url
		result.files[url] = asset{contentType: contentType, plain: newVariant(content), gzip: newVariant(compressed)}
	}
	return result, nil
}

func compress(content []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

// url is the template function "asset".
func (a *assets) url(name string) (string, error) {
	url, found := a.urls[name]
	if !found {
		return "", fmt.Errorf("no report asset is named %q", name)
	}
	return url, nil
}

// serve needs no session: the sign-in page uses these files, and they are the same
// on every host. It ignores a range, which HTTP allows: nothing resumes such small files.
func (a *assets) serve(w http.ResponseWriter, r *http.Request) {
	file, found := a.files[r.URL.Path]
	if !found {
		http.NotFound(w, r)
		return
	}
	chosen, encoding := file.plain, ""
	if acceptsGzip(r.Header.Values("Accept-Encoding")) {
		chosen, encoding = file.gzip, "gzip"
	}
	header := w.Header()
	header.Set("Cache-Control", "public, max-age=31536000, immutable")
	header.Set("Vary", "Accept-Encoding")
	header.Set("ETag", chosen.etag)
	if matchesETag(r.Header.Values("If-None-Match"), chosen.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Accept-Ranges", "none")
	header.Set("Content-Type", file.contentType)
	header.Set("Content-Length", strconv.Itoa(len(chosen.content)))
	if encoding != "" {
		header.Set("Content-Encoding", encoding)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(chosen.content) // It fails only when the browser has left.
	}
}

// matchesETag reads If-None-Match, which compares weakly.
func matchesETag(headers []string, etag string) bool {
	for one := range strings.SplitSeq(strings.Join(headers, ","), ",") {
		if one = strings.TrimSpace(one); one == "*" || strings.TrimPrefix(one, "W/") == etag {
			return true
		}
	}
	return false
}

// acceptsGzip reads Accept-Encoding. A client can refuse gzip with a weight of 0, or
// prefer the file as it is. A weight that cannot be read counts as 0.
func acceptsGzip(headers []string) bool {
	weights := map[string]float64{}
	for one := range strings.SplitSeq(strings.ToLower(strings.Join(headers, ",")), ",") {
		coding, parameter, weighted := strings.Cut(one, ";")
		weight := 1.0
		if weighted {
			value, found := strings.CutPrefix(strings.TrimSpace(parameter), "q=")
			parsed, err := strconv.ParseFloat(value, 64)
			if !found || err != nil || !(parsed >= 0 && parsed <= 1) {
				parsed = 0
			}
			weight = parsed
		}
		weights[strings.TrimSpace(coding)] = weight
	}
	for _, name := range []string{"gzip", "x-gzip", "*"} {
		if weight, found := weights[name]; found {
			return weight > 0 && weight >= weights["identity"]
		}
	}
	return false
}
