package authcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/fdefilippo/resman/internal/reportapi"
)

func testChecker(pam PAM) Checker {
	return Checker{PAM: pam, Policy: policyOf("operators"), Groups: testGroups()}
}

func requestLine(t *testing.T, request Request) string {
	t.Helper()
	line, err := encodeLine(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

func decodeResponse(t *testing.T, output string) Response {
	t.Helper()
	line, rest, ended := strings.Cut(output, "\n")
	var response Response
	if err := json.Unmarshal([]byte(line), &response); err != nil || !ended || rest != "" {
		t.Fatalf("answer %q is not one JSON line: %v", output, err)
	}
	return response
}

func TestServeProtocol(t *testing.T) {
	login := func(username string) Request {
		return Request{Operation: OperationLogin, Username: username, Password: testPassword, RemoteAddress: "192.0.2.7"}
	}
	// A line of exactly the given length, including its newline.
	padded := func(length int) string {
		line := strings.TrimSuffix(requestLine(t, login("anna")), "\n")
		return line + strings.Repeat(" ", length-len(line)-1) + "\n"
	}
	unknown := login("anna")
	unknown.Operation = "chauthtok"
	tests := []struct {
		name     string
		input    string
		want     Outcome
		pamCalls int
	}{
		{name: "accepted", input: requestLine(t, login("anna")), want: OutcomeAccepted, pamCalls: 1},
		{name: "only the first line counts", input: requestLine(t, login("anna")) + requestLine(t, login("bruno")), want: OutcomeAccepted, pamCalls: 1},
		{name: "longest line", input: padded(4096), want: OutcomeAccepted, pamCalls: 1},
		{name: "oversized line", input: padded(4097), want: OutcomeRefused},
		{name: "oversized without a newline", input: strings.Repeat("a", 5000), want: OutcomeRefused},
		{name: "empty input", want: OutcomeRefused},
		{name: "incomplete line", input: strings.TrimSuffix(requestLine(t, login("anna")), "\n"), want: OutcomeRefused},
		{name: "not JSON", input: testPassword + "\n", want: OutcomeRefused},
		{name: "wrong JSON type", input: `{"operation":"login","username":"anna","password":["` + testPassword + `"]}` + "\n", want: OutcomeRefused},
		{name: "two values on one line", input: strings.TrimSuffix(requestLine(t, login("anna")), "\n") + "{}\n", want: OutcomeRefused},
		{name: "unknown operation", input: requestLine(t, unknown), want: OutcomeRefused},
		{name: "missing operation", input: requestLine(t, Request{Username: "anna", Password: testPassword, RemoteAddress: "192.0.2.7"}), want: OutcomeRefused},
		{name: "control character in the name", input: requestLine(t, login("anna\nroot")), want: OutcomeRefused},
		{name: "NUL in the name", input: requestLine(t, login("anna\x00")), want: OutcomeRefused},
		{name: "C1 control in the name", input: requestLine(t, login("anna\u0085")), want: OutcomeRefused},
		{name: "longest name", input: requestLine(t, login(strings.Repeat("a", 256))), want: OutcomeRefused, pamCalls: 1},
		{name: "name too long", input: requestLine(t, login(strings.Repeat("a", 257))), want: OutcomeRefused},
		{name: "wide name too long", input: requestLine(t, login(strings.Repeat("é", 129))), want: OutcomeRefused},
		{name: "control character in the address", input: requestLine(t, Request{Operation: OperationLogin, Username: "anna",
			Password: testPassword, RemoteAddress: "192.0.2.7\nx"}), want: OutcomeRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output, logged bytes.Buffer
			pam := &fakePAM{}
			log := slog.New(slog.NewTextHandler(&logged, nil))
			if err := Serve(t.Context(), strings.NewReader(tt.input), &output, testChecker(pam), log); err != nil {
				t.Fatal(err)
			}
			if response := decodeResponse(t, output.String()); response.Outcome != tt.want {
				t.Errorf("outcome = %q, want %q; log: %s", response.Outcome, tt.want, &logged)
			}
			if pam.logins != tt.pamCalls {
				t.Errorf("PAM was called %d times, want %d", pam.logins, tt.pamCalls)
			}
			if strings.Contains(logged.String(), testPassword) || strings.Contains(output.String(), testPassword) {
				t.Errorf("the password was disclosed; log: %s output: %s", &logged, &output)
			}
			if strings.Count(logged.String(), "\n") != 1 || !strings.Contains(logged.String(), "outcome="+string(tt.want)) {
				t.Errorf("log = %q, want one line with the outcome", &logged)
			}
		})
	}
}

type recordingGroups struct {
	fakeGroups
	profiled string
}

func (g *recordingGroups) Account(name string) (Account, error) {
	g.profiled = name
	return g.fakeGroups.Account(name)
}

func TestServeAccessStages(t *testing.T) {
	for _, tt := range []struct {
		name      string
		pamErr    error
		group     string
		canonical string
		stage     string
		want      Outcome
	}{
		{"wrong password", &pamFailure{stagePAMAuth, ErrRefused}, "operators", "", "pam_auth", OutcomeRefused},
		{"account denied", &pamFailure{stagePAMAccount, ErrRefused}, "operators", "", "pam_account", OutcomeRefused},
		{"unknown profile", nil, "operators", "absent", "nss_profile", OutcomeRefused},
		{"unknown group", nil, "missing", "anna", "nss_groups", OutcomeRefused},
		{"nonmember", nil, "auditors", "anna", "report_groups", OutcomeRefused},
		{"primary group", nil, "bruno", "bruno", "report_groups", OutcomeAccepted},
		{"supplementary group", nil, "operators", "anna", "report_groups", OutcomeAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pam := &fakePAM{err: tt.pamErr, canonical: map[string]string{"alias": tt.canonical}}
			groups := &recordingGroups{fakeGroups: testGroups()}
			checker := Checker{PAM: pam, Policy: policyOf(tt.group), Groups: groups}
			req := Request{Operation: OperationLogin, Username: "alias", Password: testPassword, RemoteAddress: "192.0.2.7"}
			var output, logged bytes.Buffer
			if err := Serve(t.Context(), strings.NewReader(requestLine(t, req)), &output, checker, slog.New(slog.NewTextHandler(&logged, nil))); err != nil {
				t.Fatal(err)
			}
			if groups.profiled != tt.canonical {
				t.Errorf("profiled %q, want %q", groups.profiled, tt.canonical)
			}
			if !strings.Contains(logged.String(), "stage="+tt.stage) {
				t.Errorf("missing stage %q in %s", tt.stage, &logged)
			}
			want := Response{Outcome: tt.want, Generation: reportapi.NewAccessPolicy([]string{tt.group}).Generation}
			if tt.want == OutcomeAccepted {
				want.Username = tt.canonical
			}
			line, err := encodeLine(want)
			if err != nil || !bytes.Equal(output.Bytes(), line) {
				t.Fatalf("unexpected socket response: %s (%v)", &output, err)
			}
		})
	}
}

func TestServeReportsBrokenConnection(t *testing.T) {
	broken := errors.New("connection reset")
	log := slog.New(slog.DiscardHandler)

	var output bytes.Buffer
	if err := Serve(t.Context(), iotest.ErrReader(broken), &output, testChecker(&fakePAM{}), log); err != nil {
		t.Fatal(err)
	}
	if response := decodeResponse(t, output.String()); response.Outcome != OutcomeUnavailable {
		t.Errorf("outcome after a read error = %q, want unavailable", response.Outcome)
	}

	input := strings.NewReader(requestLine(t, Request{Operation: OperationRecheck, Username: "anna", RemoteAddress: "192.0.2.7"}))
	reader, writer := io.Pipe()
	_ = reader.CloseWithError(broken)
	if err := Serve(t.Context(), input, writer, testChecker(&fakePAM{}), log); !errors.Is(err, broken) {
		t.Errorf("Serve() error = %v, want the write error", err)
	}
}

func TestServeAnswersWithinItsBound(t *testing.T) {
	if checkTimeout >= 30*time.Second {
		t.Fatalf("checkTimeout = %s, want less than the unit's RuntimeMaxSec=30", checkTimeout)
	}
	tests := []struct {
		name  string
		hang  bool // PAM never returns; otherwise the request never arrives.
		inLog string
	}{
		{name: "PAM module hangs", hang: true, inLog: "user=anna"},
		{name: "request never arrives", inLog: "outcome=unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				defer func() { _ = writer.Close() }()
				var input io.Reader = reader
				pam := &fakePAM{hang: make(chan struct{})}
				defer close(pam.hang)
				if tt.hang {
					input = strings.NewReader(requestLine(t, Request{Operation: OperationRecheck, Username: "anna", RemoteAddress: "192.0.2.7"}))
				}
				var output, logged bytes.Buffer
				start := time.Now()
				if err := Serve(t.Context(), input, &output, testChecker(pam), slog.New(slog.NewTextHandler(&logged, nil))); err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(start); elapsed != checkTimeout {
					t.Errorf("Serve() took %s, want %s", elapsed, checkTimeout)
				}
				if response := decodeResponse(t, output.String()); response.Outcome != OutcomeUnavailable {
					t.Errorf("outcome = %q, want unavailable", response.Outcome)
				}
				if !strings.Contains(logged.String(), tt.inLog) {
					t.Errorf("log = %q, want %q", &logged, tt.inLog)
				}
			})
		})
	}
}

// TestServeLogsNoPasswordTypedAsName covers both the user and the reason.
func TestServeLogsNoPasswordTypedAsName(t *testing.T) {
	const typed = "Summer2026!"
	outage := errors.New("directory did not answer")
	for _, tt := range []struct {
		name      string
		operation Operation
		username  string
		password  string
		failed    map[string]error
		policy    error
		hang      bool
		outcome   Outcome
		logged    bool
	}{
		{name: "refused", username: typed, password: "wrong", outcome: OutcomeRefused},
		{name: "refused before PAM", username: typed, outcome: OutcomeRefused},
		{name: "unknown after PAM", username: typed, password: testPassword, outcome: OutcomeRefused},
		{name: "name service outage", username: typed, password: "wrong", failed: map[string]error{typed: outage}, outcome: OutcomeUnavailable},
		{name: "daemon stopped", username: typed, password: "wrong", policy: reportapi.ErrUnreachable, outcome: OutcomeUnavailable},
		{name: "timed out", username: typed, password: testPassword, hang: true, outcome: OutcomeUnavailable},
		{name: "unknown operation", operation: "chauthtok", username: typed, outcome: OutcomeRefused},

		{name: "existing account refused", username: "DOMAIN\\Anna", password: "wrong", outcome: OutcomeRefused, logged: true},
		{name: "existing account timed out", username: "DOMAIN\\Anna", password: testPassword, hang: true, outcome: OutcomeUnavailable, logged: true},
		{name: "plausible name", username: "ghost", password: "wrong", outcome: OutcomeRefused, logged: true},
		{name: "recheck", operation: OperationRecheck, username: "DOMAIN\\Gone", outcome: OutcomeRefused, logged: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				groups := testGroups()
				groups.users["DOMAIN\\Anna"] = 1002
				groups.failed = tt.failed
				pam := &fakePAM{}
				if tt.hang {
					pam.hang = make(chan struct{})
					defer close(pam.hang)
				}
				checker := Checker{PAM: pam, Policy: policyOf("operators"), Groups: groups}
				if tt.policy != nil {
					checker.Policy = func(context.Context) (reportapi.AccessPolicy, error) { return reportapi.AccessPolicy{}, tt.policy }
				}
				request := Request{Operation: tt.operation, Username: tt.username, Password: tt.password, RemoteAddress: "192.0.2.7"}
				if request.Operation == "" {
					request.Operation = OperationLogin
				}
				var output, logged bytes.Buffer
				if err := Serve(t.Context(), strings.NewReader(requestLine(t, request)), &output, checker, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
					t.Fatal(err)
				}
				if response := decodeResponse(t, output.String()); response.Outcome != tt.outcome {
					t.Errorf("outcome = %q, want %q", response.Outcome, tt.outcome)
				}
				var line struct{ User, Reason string }
				if err := json.Unmarshal(logged.Bytes(), &line); err != nil {
					t.Fatal(err)
				}
				want := tt.username
				if !tt.logged {
					want = unloggedName
				}
				if line.User != want || (!tt.logged && strings.Contains(logged.String(), tt.username)) {
					t.Errorf("log = %s, want user %q", &logged, want)
				}
			})
		})
	}
}

func TestCheckable(t *testing.T) {
	valid := Request{Operation: OperationLogin, Username: "anna", Password: testPassword, RemoteAddress: "192.0.2.7"}
	for name, tt := range map[string]struct {
		change func(*Request)
		want   bool
	}{
		"valid":              {func(*Request) {}, true},
		"empty name":         {func(r *Request) { r.Username = "" }, false},
		"empty password":     {func(r *Request) { r.Password = "" }, false},
		"longest name":       {func(r *Request) { r.Username = strings.Repeat("a", 256) }, true},
		"oversized name":     {func(r *Request) { r.Username = strings.Repeat("a", 257) }, false},
		"oversized password": {func(r *Request) { r.Password = strings.Repeat("a", 4096) }, false},
	} {
		request := valid
		tt.change(&request)
		if got := request.Checkable(); got != tt.want {
			t.Errorf("%s: Checkable() = %v, want %v", name, got, tt.want)
		}
	}
}

func TestLoggedNames(t *testing.T) {
	for typed, want := range map[string]string{
		"anna":                            "anna",
		"_backup-1":                       "_backup-1",
		"anna.rossi@example.com":          "anna.rossi@example.com",
		"machine$":                        "machine$",
		"":                                unloggedName,
		"Summer2026":                      unloggedName,
		"p4ss word":                       unloggedName,
		"s3cret!":                         unloggedName,
		"12345678":                        unloggedName,
		"anna\nmsg=forged":                unloggedName,
		"anna\n":                          unloggedName,
		"DOMAIN\\anna":                    unloggedName,
		strings.Repeat("a", 33):           unloggedName,
		"anna@" + strings.Repeat("a", 65): unloggedName,
	} {
		if got := LoggedName(typed); got != want {
			t.Errorf("LoggedName(%q) = %q, want %q", typed, got, want)
		}
	}
}

// listenUnix hands every connection to handle. The directory is created directly
// because a test name in the path can exceed the socket address limit.
func listenUnix(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "auth")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	path := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			handle(conn)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return path
}

func TestClientAndServe(t *testing.T) {
	path := listenUnix(t, func(conn net.Conn) {
		_ = Serve(context.Background(), conn, conn, testChecker(&fakePAM{}), slog.New(slog.DiscardHandler))
	})
	client := NewClient(path)
	generation := testPolicyGeneration()
	for _, tt := range []struct {
		name     string
		password string
		want     Response
	}{
		{name: "accepted", password: testPassword, want: Response{Outcome: OutcomeAccepted, Username: "anna", Generation: generation}},
		{name: "wrong password", password: "wrong", want: Response{Outcome: OutcomeRefused, Generation: generation}},
		{name: "characters that JSON for HTML would escape", password: strings.Repeat("<", 3900), want: Response{Outcome: OutcomeRefused, Generation: generation}},
		{name: "password beyond the request bound", password: strings.Repeat("a", 5000), want: Response{Outcome: OutcomeRefused}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := client.Check(t.Context(), Request{Operation: OperationLogin, Username: "anna", Password: tt.password, RemoteAddress: "::1"})
			if err != nil || got != tt.want {
				t.Fatalf("Check() = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func testPolicyGeneration() string {
	policy, _ := policyOf("operators")(context.Background())
	return policy.Generation
}

func TestClientRejectsUnusableAnswers(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer string
	}{
		{name: "no answer"},
		{name: "not JSON", answer: "accepted\n"},
		{name: "incomplete line", answer: `{"outcome":"accepted","username":"anna","generation":"g"}`},
		{name: "unknown outcome", answer: `{"outcome":"maybe","username":"anna","generation":"g"}` + "\n"},
		{name: "missing outcome", answer: "{}\n"},
		{name: "accepted without a name", answer: `{"outcome":"accepted","generation":"g"}` + "\n"},
		{name: "accepted without a generation", answer: `{"outcome":"accepted","username":"anna"}` + "\n"},
		{name: "oversized", answer: `{"outcome":"accepted","username":"anna","generation":"` + strings.Repeat("g", 5000) + `"}` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := listenUnix(t, func(conn net.Conn) {
				_, _ = readLine(conn)
				_, _ = io.WriteString(conn, tt.answer)
			})
			got, err := NewClient(path).Check(t.Context(), Request{Operation: OperationLogin, Username: "anna", Password: testPassword})
			if err == nil || got != (Response{Outcome: OutcomeUnavailable}) || strings.Contains(err.Error(), testPassword) {
				t.Fatalf("Check() = %+v, %v, want unavailable and an error", got, err)
			}
		})
	}
}

func TestClientStopsWaiting(t *testing.T) {
	if _, err := NewClient(filepath.Join(t.TempDir(), "absent")).Check(t.Context(), Request{}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Check() without a socket: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	path := listenUnix(t, func(conn net.Conn) {
		_, _ = readLine(conn)
		cancel()
		_, _ = conn.Read(make([]byte, 1)) // Ends when the client leaves.
	})
	if _, err := NewClient(path).Check(ctx, Request{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Check() after cancellation: %v", err)
	}
}
