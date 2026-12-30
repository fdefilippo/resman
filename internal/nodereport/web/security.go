package web

import (
	"crypto/rand"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// The browser accepts a name with this prefix only from this host over HTTPS, for
// the whole host name and every path.
const (
	sessionCookie = "__Host-resman_report"
	loginCookie   = "__Host-resman_report_login"
	csvCookie     = "__Host-resman_report_csv"
)

// maxFormBytes fits the longest request that the authentication service reads,
// also when the browser escapes every byte.
const maxFormBytes = 16 << 10

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"frame-ancestors 'none'; form-action 'self'; base-uri 'none'"

// setSecurityHeaders applies to every response of the handler. net/http answers some
// malformed requests by itself, without these headers. Only the handler of the embedded
// assets replaces one, Cache-Control, and only it may compress: see assets.
func setSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", contentSecurityPolicy)
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
}

// sameOrigin reports whether a form was sent by a page of this site. The site has
// several names, so the origin is compared with the name that the browser used.
//
// Because of our "no-referrer" policy, browsers send "Origin: null" with our own
// forms. That value is accepted only together with "Sec-Fetch-Site: same-origin".
// A client that sends neither header is not a current browser; it passes here,
// and the form token, which is always required, decides.
func sameOrigin(r *http.Request) bool {
	site, origin := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin")
	if site != "" && site != "same-origin" {
		return false
	}
	if origin == "" || (origin == "null" && site != "") {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Scheme == "https" && strings.EqualFold(parsed.Host, r.Host)
}

// readForm parses the body of a form that this site sent. Otherwise it answers the
// request and returns false.
func readForm(w http.ResponseWriter, r *http.Request) bool {
	if !sameOrigin(r) {
		http.Error(w, "This request did not come from a page of this site.", http.StatusForbidden)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "This form cannot be read.", http.StatusBadRequest)
		return false
	}
	return true
}

// remoteAddress returns the address of the peer without its port, IPv4 also when
// the listener is an IPv6 one. Headers such as X-Forwarded-For are ignored: any
// client can write them, and the report does not support a proxy.
func remoteAddress(r *http.Request) (string, error) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "", err
	}
	return peer.Addr().Unmap().String(), nil
}

func setCookie(w http.ResponseWriter, name, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// markCSV tells the page that its file has arrived: the value is another one after each
// file. A download has no other sign for a script. The cookie holds no secret and nothing
// on the server reads it, so unlike the others it is open to app.js.
func markCSV(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: csvCookie, Value: rand.Text(), Path: "/", Secure: true, SameSite: http.SameSiteStrictMode,
	})
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
}

// cookieValue returns a cookie, or "" when there is none.
func cookieValue(r *http.Request, name string) string {
	cookie, err := r.Cookie(name)
	if err != nil {
		return "" // The only error is http.ErrNoCookie.
	}
	return cookie.Value
}
