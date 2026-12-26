package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// journal is a log that a test reads while serve runs.
type journal struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (j *journal) Write(line []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.Write(line)
}

func (j *journal) String() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.String()
}

// writeCertificate creates a self-signed certificate for loopback addresses.
func writeCertificate(t *testing.T, directory string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}, BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(directory, "server.crt"), filepath.Join(directory, "server.key")
	for path, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: certificate},
		keyFile:  {Type: "PRIVATE KEY", Bytes: encodedKey},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

func unixSocket(t *testing.T, path string) net.Listener {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// startDaemon answers on a report socket like the daemon.
func startDaemon(t *testing.T, socket string, version int, settings reportapi.Listener) {
	t.Helper()
	mux := http.NewServeMux()
	for path, answer := range map[string]any{
		reportapi.PathListener: settings,
		reportapi.PathStatus:   reportapi.Status{Host: "host01", PolicyGeneration: "g1"},
	} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(reportapi.ProtocolHeader, strconv.Itoa(version))
			_ = json.NewEncoder(w).Encode(answer)
		})
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	listener := unixSocket(t, socket)
	go func() { _ = server.Serve(listener) }()
}

// startAuthenticator accepts every sign-in as "anna".
func startAuthenticator(t *testing.T, socket string) {
	t.Helper()
	listener := unixSocket(t, socket)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_ = json.NewEncoder(conn).Encode(authcheck.Response{Outcome: authcheck.OutcomeAccepted, Username: "anna", Generation: "g1"})
			_ = conn.Close()
		}
	}()
}

var listeningAddress = regexp.MustCompile(`address=(\S+)`)

func TestServeStartup(t *testing.T) {
	directory := t.TempDir()
	certFile, keyFile := writeCertificate(t, directory)
	absent := filepath.Join(directory, "absent")
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	occupiedPort := occupied.Addr().(*net.TCPAddr).Port

	for _, tt := range []struct {
		name      string
		noDaemon  bool
		version   int
		settings  reportapi.Listener
		notifyErr error
		notified  bool
		code      int
		message   string
	}{
		{name: "absent socket", noDaemon: true, code: 75, message: "not reachable"},
		{name: "other protocol", version: reportapi.ProtocolVersion + 1, code: 75, message: "different report protocol"},
		{name: "missing certificate", settings: reportapi.Listener{Host: "127.0.0.1", CertFile: absent, KeyFile: keyFile}, code: 78, message: absent},
		{name: "missing key", settings: reportapi.Listener{Host: "127.0.0.1", CertFile: certFile, KeyFile: absent}, code: 78, message: absent},
		{name: "not a certificate", settings: reportapi.Listener{Host: "127.0.0.1", CertFile: keyFile, KeyFile: keyFile}, code: 78, message: "loading TLS"},
		{name: "address in use", settings: reportapi.Listener{Host: "127.0.0.1", Port: occupiedPort, CertFile: certFile, KeyFile: keyFile}, code: 1, message: "address already in use"},
		{
			name: "readiness not delivered", settings: reportapi.Listener{Host: "127.0.0.1", CertFile: certFile, KeyFile: keyFile},
			notifyErr: errors.New("no service manager"), notified: true, code: 1, message: "no service manager",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "daemon.sock")
			if !tt.noDaemon {
				startDaemon(t, socket, max(tt.version, reportapi.ProtocolVersion), tt.settings)
			}
			var log journal
			notified := false
			code := serve(t.Context(), socket, absent, &log, func(string) error {
				notified = true
				return tt.notifyErr
			})
			if code != tt.code || notified != tt.notified || !strings.Contains(log.String(), tt.message) {
				t.Fatalf("exit = %d, notified = %v, log = %s", code, notified, log.String())
			}
		})
	}
}

func TestServeSignInAndStop(t *testing.T) {
	directory := t.TempDir()
	certFile, keyFile := writeCertificate(t, directory)
	certificate, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certificate)
	authSocket := filepath.Join(directory, "auth.sock")
	startAuthenticator(t, authSocket)

	for _, tt := range []struct {
		host   string
		signal syscall.Signal
	}{
		{"127.0.0.1", syscall.SIGTERM},
		{"::1", syscall.SIGINT},
	} {
		t.Run(tt.host, func(t *testing.T) {
			if probe, err := net.Listen("tcp", net.JoinHostPort(tt.host, "0")); err != nil {
				t.Skipf("this host has no %s: %v", tt.host, err)
			} else {
				_ = probe.Close()
			}
			socket := filepath.Join(t.TempDir(), "daemon.sock")
			startDaemon(t, socket, reportapi.ProtocolVersion, reportapi.Listener{Host: tt.host, CertFile: certFile, KeyFile: keyFile})

			var log journal
			ready, exited := make(chan string, 1), make(chan int, 1)
			go func() {
				exited <- serve(context.Background(), socket, authSocket, &log, func(state string) error {
					if !strings.HasPrefix(state, "READY=1\n") {
						t.Errorf("state = %q", state)
					}
					match := listeningAddress.FindStringSubmatch(log.String())
					if match == nil {
						t.Errorf("no address in %s", log.String())
						ready <- ""
						return nil
					}
					// The listener must accept connections already.
					conn, err := net.Dial("tcp", match[1])
					if err != nil {
						t.Errorf("ready before listening: %v", err)
					} else {
						_ = conn.Close()
					}
					ready <- match[1]
					return nil
				})
			}()
			var site string
			select {
			case address := <-ready:
				site = "https://" + address
			case code := <-exited:
				t.Fatalf("exit = %d, log = %s", code, log.String())
			}

			jar, err := cookiejar.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Jar: jar}
			page := fetch(t)(client.Get(site + "/"))
			token := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)
			if token == nil {
				t.Fatalf("no form in %s", page)
			}
			page = fetch(t)(client.PostForm(site+"/login", url.Values{"csrf": {token[1]}, "username": {"anna"}, "password": {"x"}}))
			if !strings.Contains(page, "host01") || !strings.Contains(page, "anna") {
				t.Fatalf("page after sign-in: %s", page)
			}
			old := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}}}
			if response, err := old.Get(site + "/login"); err == nil {
				_ = response.Body.Close()
				t.Error("TLS 1.1 was accepted")
			}

			if err := syscall.Kill(os.Getpid(), tt.signal); err != nil {
				t.Fatal(err)
			}
			if code := <-exited; code != 0 || !strings.Contains(log.String(), `msg="Report service stopped"`) {
				t.Fatalf("exit = %d, log = %s", code, log.String())
			}
			if response, err := client.Get(site + "/login"); err == nil {
				_ = response.Body.Close()
				t.Error("the service still answers")
			}
		})
	}
}

// fetch returns the body of a successful answer.
func fetch(t *testing.T) func(*http.Response, error) string {
	return func(response *http.Response, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK || response.ProtoMajor != 2 {
			t.Fatalf("%s %s: %v, body %s", response.Proto, response.Status, err, body)
		}
		return string(body)
	}
}
