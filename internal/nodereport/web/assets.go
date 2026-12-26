package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"time"
)

//go:embed assets/*.css assets/*.js assets/*.svg
var assetFiles embed.FS

// assetTypes does not depend on the MIME tables of the host.
var assetTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".svg": "image/svg+xml",
}

type asset struct {
	contentType string
	content     []byte
}

// assets holds the embedded files. The URL of a file contains its checksum, so a
// browser can keep it for good and an upgrade is seen at once.
type assets struct {
	urls  map[string]string // By file name.
	files map[string]asset  // By URL.
}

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
		sum := sha256.Sum256(content)
		base := path.Base(name)
		url := "/assets/" + hex.EncodeToString(sum[:8]) + "/" + base
		result.urls[base] = url
		result.files[url] = asset{contentType: contentType, content: content}
	}
	return result, nil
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
// on every host.
func (a *assets) serve(w http.ResponseWriter, r *http.Request) {
	file, found := a.files[r.URL.Path]
	if !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", file.contentType)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file.content))
}
