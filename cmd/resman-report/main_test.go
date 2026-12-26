package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
)

const helperVariable = "RESMAN_REPORT_MAIN_HELPER"

func TestMainHelper(t *testing.T) {
	arguments, set := os.LookupEnv(helperVariable)
	if !set {
		return
	}
	os.Args = append([]string{"resman-report"}, strings.Fields(arguments)...)
	main()
	t.Fatal("main returned")
}

func helper(arguments string) *exec.Cmd {
	command := exec.Command(os.Args[0], "-test.run=^TestMainHelper$")
	command.Env = append(os.Environ(), helperVariable+"="+arguments)
	return command
}

func TestUsage(t *testing.T) {
	for _, arguments := range []string{"", "unknown", "authenticate extra", "serve extra"} {
		t.Run(arguments, func(t *testing.T) {
			command := helper(arguments)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			_ = command.Run()
			if code := command.ProcessState.ExitCode(); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: resman-report serve | authenticate") {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, &stdout, &stderr)
			}
		})
	}
}

// TestAuthenticateOverASocket starts the program as systemd does with
// Accept=yes. An unprivileged process gets no access policy, so PAM never runs.
func TestAuthenticateOverASocket(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the program would use the PAM services of this host")
	}
	const request = `{"operation":"login","username":"resman-report-absent","password":"correct horse","remote_address":"192.0.2.7"}` + "\n"
	for _, tt := range []struct {
		name    string
		leave   bool // The peer closes before the answer.
		code    int
		message string
	}{
		{name: "answered", message: "outcome=unavailable"},
		{name: "peer left", leave: true, code: 1, message: "broken pipe"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			peer, own := os.NewFile(uintptr(pair[0]), "peer"), os.NewFile(uintptr(pair[1]), "own")
			defer func() { _ = peer.Close() }()
			if _, err := peer.WriteString(request); err != nil {
				t.Fatal(err)
			}
			if tt.leave {
				_ = peer.Close()
			}
			command := helper("authenticate")
			// PAM modules may print; only the answer may reach the peer.
			var stdout, stderr bytes.Buffer
			command.Stdin, command.Stdout, command.Stderr = own, &stdout, &stderr
			err = command.Run()
			_ = own.Close()
			if code := command.ProcessState.ExitCode(); code != tt.code || !strings.Contains(stderr.String(), tt.message) {
				t.Fatalf("exit = %d (%v), want %d; stderr = %q, want %q", code, err, tt.code, &stderr, tt.message)
			}
			if stdout.Len() != 0 {
				t.Fatalf("standard output = %q, want the answer on standard input only", &stdout)
			}
			if strings.Contains(stderr.String(), "correct horse") {
				t.Fatalf("the log contains the password: %s", &stderr)
			}
			if tt.leave {
				return
			}
			var response authcheck.Response
			if err := json.NewDecoder(peer).Decode(&response); err != nil || response.Outcome != authcheck.OutcomeUnavailable {
				t.Fatalf("response = %+v, %v", response, err)
			}
		})
	}
}
