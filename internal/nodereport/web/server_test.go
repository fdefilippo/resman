package web

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// startServer runs a server of NewServer with the certificate of httptest.
func startServer(t *testing.T, handler http.Handler, journal io.Writer) *httptest.Server {
	t.Helper()
	site := httptest.NewUnstartedServer(nil)
	site.Config = NewServer(handler, nil, slog.New(slog.NewTextHandler(journal, nil)))
	site.EnableHTTP2 = true
	site.StartTLS()
	t.Cleanup(site.Close)
	return site
}

// What a client sends first on an HTTP/2 connection.
const (
	http2Preface  = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	emptySettings = "\x00\x00\x00\x04\x00\x00\x00\x00\x00"
)

// dialHTTP2 opens a connection on which the test writes the frames itself.
func dialHTTP2(site *httptest.Server) (*tls.Conn, error) {
	config := site.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	config.NextProtos = []string{"h2"}
	conn, err := tls.Dial("tcp", site.Listener.Addr().String(), config)
	if err != nil {
		return nil, err
	}
	return conn, conn.SetDeadline(time.Now().Add(10 * time.Second))
}

// The server announces its limit, which a browser respects, and also applies it to a
// client that does not.
func TestServerLimitsRequestsOfAConnection(t *testing.T) {
	const requests = 2 * maxStreams
	entered, leave := make(chan struct{}, requests), make(chan struct{})
	site := startServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		entered <- struct{}{}
		<-leave
	}), io.Discard)
	t.Cleanup(func() { close(leave) }) // Before the server closes, which waits for its requests.
	conn, err := dialHTTP2(site)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	frames := []byte(http2Preface + emptySettings)
	for i := range requests {
		// HEADERS that end the stream: GET https://x/
		frames = append(frames, 0, 0, 6, 1, 5, 0, 0, 0, byte(2*i+1), 0x82, 0x87, 0x84, 0x41, 1, 'x')
	}
	if _, err := conn.Write(frames); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 9)
	if _, err := io.ReadFull(conn, header); err != nil || header[3] != 4 {
		t.Fatalf("first frame = %v, %v; want SETTINGS", header, err)
	}
	settings := make([]byte, binary.BigEndian.Uint16(header[1:]))
	if _, err := io.ReadFull(conn, settings); err != nil {
		t.Fatal(err)
	}
	announced := uint32(0)
	for setting := range slices.Chunk(settings, 6) {
		if binary.BigEndian.Uint16(setting) == 3 { // SETTINGS_MAX_CONCURRENT_STREAMS
			announced = binary.BigEndian.Uint32(setting[2:])
		}
	}
	if announced != maxStreams {
		t.Errorf("the server announces %d requests, want %d", announced, maxStreams)
	}
	for range maxStreams {
		<-entered
	}
	select {
	case <-entered:
		t.Errorf("more than %d requests of one connection run at a time", maxStreams)
	case <-time.After(200 * time.Millisecond):
	}
}

// Anyone can complete a TLS handshake and then send what is not HTTP/2. The messages come
// from net/http itself, so this also notices when a new Go release words them differently.
func TestServerLimitsLinesAboutInvalidHTTP2(t *testing.T) {
	for _, tt := range []struct{ name, sent, message string }{
		{"no preface", strings.Repeat("x", len(http2Preface)), "bogus greeting"},
		{"no settings", http2Preface + "\x00\x00\x08\x06\x00\x00\x00\x00\x0012345678", "connection error"},
		{"frame on a wrong stream", http2Preface + emptySettings + "\x00\x00\x01\x00\x00\x00\x00\x00\x00x", "connection error"},
		{"GOAWAY with an error", http2Preface + emptySettings + strings.Repeat("\x00\x00\x08\x07\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01", 3), "received GOAWAY"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			journal := &fixture{t: t}
			site := startServer(t, http.NotFoundHandler(), journal)
			var clients sync.WaitGroup
			for range 5 {
				clients.Go(func() {
					conn, err := dialHTTP2(site)
					if err != nil {
						t.Error(err)
						return
					}
					defer func() { _ = conn.Close() }()
					if _, err := io.WriteString(conn, tt.sent); err != nil {
						t.Error(err)
					}
					// The server writes its line before it closes the connection.
					if _, err := io.Copy(io.Discard, conn); errors.Is(err, os.ErrDeadlineExceeded) {
						t.Error("the server keeps the connection")
					}
				})
			}
			clients.Wait()
			if got := journal.logged(); strings.Count(got, "\n") != 1 || !strings.Contains(got, tt.message) || !strings.Contains(got, "omitted_since_last=0") {
				t.Errorf("journal = %s", got)
			}
		})
	}
}
