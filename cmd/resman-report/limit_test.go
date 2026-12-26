package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

func dial(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestLimitedListener(t *testing.T) {
	open := func(t *testing.T) (net.Listener, chan net.Conn, chan error) {
		t.Helper()
		inner, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listener := limitConnections(inner, 2)
		t.Cleanup(func() { _ = listener.Close() })
		accepted, ended := make(chan net.Conn), make(chan error, 1)
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					ended <- err
					return
				}
				accepted <- conn
			}
		}()
		return listener, accepted, ended
	}

	t.Run("one connection ends for each further one", func(t *testing.T) {
		listener, accepted, _ := open(t)
		for range 4 {
			dial(t, listener.Addr().String())
		}
		first, second := <-accepted, <-accepted
		none := func() {
			t.Helper()
			select {
			case <-accepted:
				t.Fatal("a connection beyond the limit was accepted")
			case <-time.After(100 * time.Millisecond):
			}
		}
		none()
		// net/http closes some connections twice. That must free one place only.
		_ = first.Close()
		_ = first.Close()
		third := <-accepted
		none()
		_ = second.Close()
		_ = third.Close()
		_ = (<-accepted).Close()
	})

	t.Run("closing ends a wait for a place", func(t *testing.T) {
		listener, accepted, ended := open(t)
		for range 2 {
			dial(t, listener.Addr().String())
			defer func(conn net.Conn) { _ = conn.Close() }(<-accepted)
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		if err := listener.Close(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("second close = %v", err)
		}
		if err := <-ended; !errors.Is(err, net.ErrClosed) {
			t.Errorf("accept = %v, want %v", err, net.ErrClosed)
		}
	})
}

// site is a running service with one account, "anna".
type site struct {
	address string
	roots   *x509.CertPool
	log     *journal
	stop    context.CancelFunc
	exited  chan int
}

func startSite(t *testing.T) *site {
	t.Helper()
	directory := t.TempDir()
	certFile, keyFile := writeCertificate(t, directory)
	certificate, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	s := &site{roots: x509.NewCertPool(), log: new(journal), exited: make(chan int, 1)}
	s.roots.AppendCertsFromPEM(certificate)
	socket, authSocket := filepath.Join(directory, "daemon.sock"), filepath.Join(directory, "auth.sock")
	startDaemon(t, socket, reportapi.ProtocolVersion, reportapi.Listener{Host: "127.0.0.1", CertFile: certFile, KeyFile: keyFile})
	startAuthenticator(t, authSocket)
	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	t.Cleanup(stop)
	ready := make(chan string, 1)
	go func() {
		s.exited <- serve(ctx, socket, authSocket, s.log, func(string) error {
			ready <- listeningAddress.FindStringSubmatch(s.log.String())[1]
			return nil
		})
	}()
	s.address = <-ready
	return s
}

// browser returns a client with its own connections and the cookies of jar.
func (s *site) browser(t *testing.T, jar http.CookieJar, http2 bool) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!http2)
	protocols.SetHTTP2(http2)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: s.roots, MinVersion: tls.VersionTLS12}, Protocols: protocols}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Jar: jar, Timeout: 30 * time.Second}
}

// signIn returns a client with one open connection and its cookies.
func (s *site) signIn(t *testing.T) (*http.Client, http.CookieJar) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := s.browser(t, jar, true)
	token := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(fetch(t)(client.Get("https://" + s.address + "/")))
	fetch(t)(client.PostForm("https://"+s.address+"/login", url.Values{"csrf": {token[1]}, "username": {"anna"}, "password": {"x"}}))
	return client, jar
}

// Connections without a sign-in must not keep a signed-in user from the daemon.
func TestServeUnderConnectionFlood(t *testing.T) {
	s := startSite(t)
	signedIn, _ := s.signIn(t)
	overview := "https://" + s.address + "/"

	// One place belongs to the browser, so the last connection waits.
	flood := make([]net.Conn, maxConnections)
	for i := range flood {
		flood[i] = dial(t, s.address)
	}
	if page := fetch(t)(signedIn.Get(overview)); !strings.Contains(page, "host01") {
		t.Errorf("a signed-in user does not see the daemon: %s", page)
	}
	served := make(chan error, 1)
	go func() {
		response, err := s.browser(t, nil, true).Get(overview + "login")
		if err == nil {
			err = response.Body.Close()
		}
		served <- err
	}()
	select {
	case err := <-served:
		t.Fatalf("a connection beyond the limit was served: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	for _, conn := range flood[:4] {
		_ = conn.Close()
	}
	if err := <-served; err != nil {
		t.Errorf("a new connection after others ended: %v", err)
	}

	// The limit is reached again when the service stops.
	for range maxConnections {
		dial(t, s.address)
	}
	s.stop()
	select {
	case code := <-s.exited:
		if code != 0 {
			t.Errorf("exit = %d, log = %s", code, s.log.String())
		}
	case <-time.After(2 * stopTimeout):
		t.Fatal("the service does not stop")
	}
	if lines := strings.Count(s.log.String(), "\n"); lines > 10 {
		t.Errorf("the flood left %d lines in the journal:\n%s", lines, s.log.String())
	}
}

// Three people look at the Overview page at the same time.
func TestServeOrdinaryUse(t *testing.T) {
	const sessions, longestWait = 3, 15 * time.Second
	asset := regexp.MustCompile(`"(/assets/[^"]+)"`)
	for _, tt := range []struct {
		name  string
		http2 bool
		// connections of one browser, which stay open as those of a browser do.
		connections int
	}{
		{"h2", true, 1},
		{"h1", false, 6},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startSite(t)
			jars := make([]http.CookieJar, sessions)
			for i := range jars {
				client, jar := s.signIn(t)
				client.CloseIdleConnections()
				jars[i] = jar
			}
			began := time.Now()
			var loading sync.WaitGroup
			for _, jar := range jars {
				for range tt.connections {
					client := s.browser(t, jar, tt.http2)
					loading.Go(func() {
						get := func(path string) string {
							response, err := client.Get("https://" + s.address + path)
							if err != nil {
								t.Errorf("%s: %v", path, err)
								return ""
							}
							defer func() { _ = response.Body.Close() }()
							body, err := io.ReadAll(response.Body)
							if err != nil || response.StatusCode != http.StatusOK || (response.ProtoMajor == 2) != tt.http2 {
								t.Errorf("%s: %s %s, %v", path, response.Proto, response.Status, err)
							}
							return string(body)
						}
						page := get("/")
						assets := asset.FindAllStringSubmatch(page, -1)
						if !strings.Contains(page, "host01") || len(assets) < 3 {
							t.Errorf("not the Overview page: %s", page)
						}
						for _, match := range assets {
							get(match[1])
						}
					})
				}
			}
			loading.Wait()
			if took := time.Since(began); took > longestWait {
				t.Errorf("the pages took %s", took)
			} else {
				t.Logf("%d connections, all pages after %s", sessions*tt.connections, took.Round(time.Millisecond))
			}
		})
	}
}
