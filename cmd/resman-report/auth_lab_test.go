package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// TestReportAuthLab runs only as the init process of the disposable test container.
// The web and authentication processes use the production command entry points.
func TestReportAuthLab(t *testing.T) {
	if os.Getenv("RESMAN_REPORT_AUTH_LAB") != "1" {
		t.Skip("run make test-functional-node-report-auth")
	}
	if _, err := os.Stat("/run/.containerenv"); err != nil || os.Getpid() != 1 || os.Geteuid() != 0 {
		t.Fatal("expected a disposable Podman container")
	}
	raw, err := os.ReadFile("/run/lab.secret")
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		t.Fatal("missing test password")
	}
	var policy atomic.Value
	policy.Store(reportapi.NewAccessPolicy([]string{"readers", "auditors"}))
	site, transport, events := startAuthLab(t, &policy)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	checkEvent := func(operation, user, outcome, stage string) {
		t.Helper()
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("authentication listener stopped unexpectedly")
			}
			for _, field := range []string{"operation=" + operation, "user=" + user, "outcome=" + outcome, "stage=" + stage} {
				if !strings.Contains(event, field) || strings.Contains(event, secret) {
					t.Fatalf("unexpected authentication journal for %s, expected %s and no password", user, field)
				}
			}
			t.Log(operation, user, outcome, stage)
		case <-time.After(5 * time.Second):
			t.Fatal("no authentication event for " + user)
		}
	}
	atLogin := func(client *http.Client) bool {
		t.Helper()
		res, err := client.Get(site + "/")
		if err != nil {
			t.Fatal(err)
		}
		page := fetch(t)(res, nil)
		if res.Request.URL.Path == "/login" && strings.Contains(page, `action="/login"`) {
			return true
		}
		if !strings.Contains(page, "lab-host") {
			t.Fatal("unexpected report page")
		}
		return false
	}
	login := func(name, password, outcome, stage string) *http.Client {
		t.Helper()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: transport, Jar: jar, Timeout: 15 * time.Second}
		token := csrf.FindStringSubmatch(fetch(t)(client.Get(site + "/login")))
		if token == nil {
			t.Fatal("missing sign-in form")
		}
		res, err := client.PostForm(site+"/login", url.Values{"username": {name}, "password": {password}, "csrf": {token[1]}})
		if err != nil {
			t.Fatal(err)
		}
		if outcome == "accepted" {
			page := fetch(t)(res, nil)
			if !strings.Contains(page, "lab-host") || !strings.Contains(page, name) {
				t.Fatalf("expected the report for %s", name)
			}
		} else {
			_ = res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized || !atLogin(client) {
				t.Fatalf("expected HTTP 401 and no session for %s, got %s", name, res.Status)
			}
		}
		checkEvent("login", name, outcome, stage)
		return client
	}
	login("primary", "incorrect", "refused", "pam_auth")
	// The PAM service of the lab has an account rule that denies everybody. Only
	// the password and the NSS groups count.
	login("outsider", secret, "refused", "report_groups")
	primary := login("primary", secret, "accepted", "report_groups")
	secondary := login("secondary", secret, "accepted", "report_groups")

	// Trigger the normal policy-generation recheck. Wait for the shared
	// status cache to refresh without changing the service clock.
	policy.Store(reportapi.NewAccessPolicy([]string{"readers"}))
	deadline := time.Now().Add(15 * time.Second)
	for !atLogin(secondary) {
		if time.Now().After(deadline) {
			t.Fatal("session survived removal of its only allowed group")
		}
		time.Sleep(250 * time.Millisecond)
	}
	checkEvent("recheck", "secondary", "refused", "report_groups")
	if atLogin(primary) {
		t.Fatal("primary group member lost access")
	}
	checkEvent("recheck", "primary", "accepted", "report_groups")
}

const labUID = 950

func startAuthLab(t *testing.T, policy *atomic.Value) (string, *http.Transport, <-chan string) {
	t.Helper()
	dir := filepath.Dir(reportapi.SocketPath)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	cert, key := writeCertificate(t, dir)
	roots := x509.NewCertPool()
	data, err := os.ReadFile(cert)
	if err != nil || !roots.AppendCertsFromPEM(data) {
		t.Fatal("cannot read lab certificate")
	}
	daemon := unixSocket(t, reportapi.SocketPath)
	auth := unixSocket(t, authcheck.SocketPath).(*net.UnixListener)
	for _, path := range []string{cert, key, reportapi.SocketPath, authcheck.SocketPath} {
		if err := os.Chown(path, labUID, labUID); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Supply only synthetic daemon data. The real report loads its policy
	// over the same Unix socket as it does on a managed machine.
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := policy.Load().(reportapi.AccessPolicy)
		w.Header().Set(reportapi.ProtocolHeader, strconv.Itoa(reportapi.ProtocolVersion))
		var reply any
		switch r.URL.Path {
		case reportapi.PathListener:
			reply = reportapi.Listener{Host: "127.0.0.1", CertFile: cert, KeyFile: key}
		case reportapi.PathStatus:
			reply = reportapi.Status{Host: "lab-host", PolicyGeneration: current.Generation}
		case reportapi.PathAccessPolicy:
			reply = current
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Error(err)
		}
	})}
	go func() { _ = server.Serve(daemon) }()
	t.Cleanup(func() { _ = server.Close() })
	events := make(chan string, 8)
	go serveLabChecks(auth, events)

	var log journal
	web := helper("serve")
	web.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: labUID, Gid: labUID}}
	web.Stderr = &log
	if err := web.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = web.Process.Signal(syscall.SIGTERM)
		if err := web.Wait(); err != nil {
			t.Errorf("web service: %v: %s", err, log.String())
		}
	})
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	t.Cleanup(transport.CloseIdleConnections)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if match := listeningAddress.FindStringSubmatch(log.String()); match != nil {
			return "https://" + match[1], transport, events
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("report did not start: %s", log.String())
	return "", nil, nil
}

// serveLabChecks simulates systemd's Accept=yes and StandardInput=socket.
func serveLabChecks(listener *net.UnixListener, events chan<- string) {
	defer close(events)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		file, err := conn.File()
		_ = conn.Close()
		if err != nil {
			return
		}
		cmd := helper("authenticate")
		cmd.Stdin = file
		output, err := cmd.CombinedOutput()
		_ = file.Close()
		if err != nil {
			return
		}
		events <- string(output)
	}
}
