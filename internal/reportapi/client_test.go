package reportapi

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// serveUnix answers on a real Unix socket. The directory is created directly
// because a test name in the path can exceed the socket address limit.
func serveUnix(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "rapi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	path := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-done
	})
	return path
}

func answer(protocol string, status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if protocol != "" {
			w.Header().Set(ProtocolHeader, protocol)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestClient(t *testing.T) {
	current := strconv.Itoa(ProtocolVersion)
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    error  // Matched with errors.Is.
		message string // Matched as a substring.
	}{
		{name: "missing socket", want: ErrUnreachable},
		{name: "closed without an answer", want: ErrUnreachable, handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
		{name: "newer protocol", want: ErrProtocolMismatch, handler: answer("2", http.StatusOK, "{}")},
		{name: "absent protocol", want: ErrProtocolMismatch, handler: answer("", http.StatusOK, "{}")},
		{name: "oversized body", message: "exceeds", handler: answer(current, http.StatusOK, `"`+strings.Repeat("a", MaxResponseBytes)+`"`)},
		{name: "forbidden", message: "403", handler: answer(current, http.StatusForbidden, "")},
		{name: "malformed body", message: "decode", handler: answer(current, http.StatusOK, "{")},
		{name: "redirect is not followed", message: "302", handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(ProtocolHeader, current)
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "absent")
			if tt.handler != nil {
				path = serveUnix(t, tt.handler)
			}
			_, err := NewClient(path).Status(t.Context())
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("Status() error = %v, want %v containing %q", err, tt.want, tt.message)
			}
			if tt.want == nil && (errors.Is(err, ErrUnreachable) || errors.Is(err, ErrProtocolMismatch)) {
				t.Fatalf("Status() error = %v misreports the cause", err)
			}
		})
	}
}

func TestClientReportsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	path := serveUnix(t, answer(strconv.Itoa(ProtocolVersion), http.StatusOK, "{}"))
	if _, err := NewClient(path).Status(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Status() error = %v, want the caller's cancellation", err)
	}
}

func TestClientDecodesEveryRoute(t *testing.T) {
	cpu, memory, processes, read := 12.5, uint64(4096), 3, uint64(7)
	since := time.Date(2026, 12, 26, 14, 2, 0, 0, time.UTC)
	policy := NewAccessPolicy([]string{"wheel"})
	listener := Listener{Host: "127.0.0.1", Port: 1975, CertFile: "/c", KeyFile: "/k"}
	status := Status{Host: "host01", Now: since, SampledAt: since, CPULimitsActive: true, CPULimitsSince: &since,
		HostCPUPercent: &cpu, HostCPUSampledAt: &since, TotalCores: 4, PolicyGeneration: policy.Generation}
	users := []CurrentUser{{UID: 1000, Username: "anna", CPUPercent: &cpu, MemoryBytes: &memory, Processes: &processes,
		IOReadBytes: &read, CPU: LimitState{Eligible: true, Requested: true}, CPUPointsClass: "guaranteed"}}
	routes := map[string]any{PathAccessPolicy: policy, PathListener: listener, PathStatus: status, PathCurrentUsers: users}
	client := NewClient(serveUnix(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(routes[r.URL.Path])
	}))

	if got, err := client.AccessPolicy(t.Context()); err != nil || !reflect.DeepEqual(got, policy) {
		t.Errorf("AccessPolicy() = %+v, %v", got, err)
	}
	if got, err := client.Listener(t.Context()); err != nil || got != listener {
		t.Errorf("Listener() = %+v, %v", got, err)
	}
	if got, err := client.Status(t.Context()); err != nil || !reflect.DeepEqual(got, status) {
		t.Errorf("Status() = %+v, %v", got, err)
	}
	if got, err := client.CurrentUsers(t.Context()); err != nil || !reflect.DeepEqual(got, users) {
		t.Errorf("CurrentUsers() = %+v, %v", got, err)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestClientDeadlines(t *testing.T) {
	var left time.Duration
	client := &Client{http: &http.Client{Transport: roundTripper(func(request *http.Request) (*http.Response, error) {
		deadline, _ := request.Context().Deadline()
		left = time.Until(deadline)
		return nil, errors.New("not sent")
	})}}
	end := time.Now()
	for _, tt := range []struct {
		name string
		call func() error
		want time.Duration
	}{
		{"status", func() error { _, err := client.Status(t.Context()); return err }, 10 * time.Second},
		{"usage", func() error { _, err := client.Usage(t.Context(), end.Add(-time.Hour), end); return err }, 40 * time.Second},
	} {
		if err := tt.call(); !errors.Is(err, ErrUnreachable) || left > tt.want || left < tt.want-5*time.Second {
			t.Errorf("%s: error = %v with %s left, want about %s", tt.name, err, left, tt.want)
		}
	}
}

func TestAccessPolicyGeneration(t *testing.T) {
	base := NewAccessPolicy([]string{"a", "b"}).Generation
	if len(base) != 64 {
		t.Fatalf("generation = %q, want a hexadecimal SHA-256", base)
	}
	tests := []struct {
		name   string
		groups []string
		same   bool
	}{
		{name: "order is irrelevant", groups: []string{"b", "a"}, same: true},
		{name: "joined by the separator", groups: []string{"a,b"}},
		{name: "concatenated", groups: []string{"ab"}},
		{name: "embedded length prefix", groups: []string{"a1:b"}},
		{name: "empty", groups: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewAccessPolicy(tt.groups).Generation; (got == base) != tt.same {
				t.Fatalf("generation equal = %v, want %v", got == base, tt.same)
			}
		})
	}
	input := []string{"b", "a"}
	NewAccessPolicy(input)
	if input[0] != "b" {
		t.Fatal("NewAccessPolicy() reordered the caller's groups")
	}
}
