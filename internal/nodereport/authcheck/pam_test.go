package authcheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/msteinert/pam/v2"
)

func TestConversation(t *testing.T) {
	password := testPassword
	type message struct {
		style pam.Style
		want  string
		fails bool
	}
	tests := []struct {
		name     string
		password *string
		messages []message
		refused  bool
	}{
		{name: "one hidden prompt", password: &password, messages: []message{{style: pam.PromptEchoOff, want: password}}},
		{name: "second hidden prompt", password: &password, refused: true,
			messages: []message{{style: pam.PromptEchoOff, want: password}, {style: pam.PromptEchoOff, fails: true}}},
		{name: "visible prompt", password: &password, refused: true, messages: []message{{style: pam.PromptEchoOn, fails: true}}},
		{name: "visible prompt after the password", password: &password, refused: true,
			messages: []message{{style: pam.PromptEchoOff, want: password}, {style: pam.PromptEchoOn, fails: true}}},
		{name: "unknown style", password: &password, refused: true, messages: []message{{style: pam.Style(99), fails: true}}},
		{name: "messages are ignored", password: &password,
			messages: []message{{style: pam.TextInfo}, {style: pam.ErrorMsg}, {style: pam.PromptEchoOff, want: password}, {style: pam.TextInfo}}},
		{name: "a recheck has no password", refused: true, messages: []message{{style: pam.PromptEchoOff, fails: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &conversation{password: tt.password}
			for i, message := range tt.messages {
				got, err := c.RespondPAM(message.style, "text")
				if got != message.want || (err != nil) != message.fails {
					t.Errorf("message %d: RespondPAM() = %q, %v", i, got, err)
				}
			}
			// The library reduces a callback error to a code that a module may
			// replace or ignore, so the refusal must outlive success.
			for _, status := range []error{nil, pam.ErrSystem} {
				if got := errors.Is(c.verdict("authenticate", status), ErrRefused); got != tt.refused {
					t.Errorf("verdict(%v) refused = %v, want %v", status, got, tt.refused)
				}
			}
		})
	}

	c := &conversation{password: &password}
	if _, err := c.RespondPAMBinary(nil); err == nil || !errors.Is(c.verdict("authenticate", nil), ErrRefused) {
		t.Error("a binary prompt was not refused")
	}
}

func TestPAMStatus(t *testing.T) {
	unavailable := map[pam.Error]bool{
		pam.ErrSystem: true, pam.ErrAuthinfoUnavail: true, pam.ErrService: true, pam.ErrBuf: true, pam.ErrAbort: true,
	}
	for status := pam.Error(1); status < 32; status++ {
		err := classify("authenticate", status)
		if err == nil || errors.Is(err, ErrRefused) == unavailable[status] || !errors.Is(err, status) {
			t.Errorf("classify(%d %v) = %v, want unavailable = %v", int(status), status, err, unavailable[status])
		}
	}
	if err := classify("authenticate", nil); err != nil {
		t.Errorf("classify(nil) = %v", err)
	}
	if err := classify("start", fmt.Errorf("%w: old library", pam.ErrSystem)); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("a wrapped system error = %v, want unavailable", err)
	}
	if err := classify("start", errors.New("not a PAM status")); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("an unexpected error = %v, want unavailable", err)
	}
}

// TestRealPAM runs the installed PAM library with services of a private
// directory. No system account, password or service takes part.
func TestRealPAM(t *testing.T) {
	if !pam.CheckPamHasStartConfdir() {
		t.Skip("this PAM library cannot read services from a private directory (pam_start_confdir, Linux-PAM 1.4)")
	}
	directory := t.TempDir()
	// pam_exec asks one hidden question, stores the answer and passes it to the
	// script on standard input.
	script := filepath.Join(directory, "verify")
	content := fmt.Sprintf("#!/bin/sh\n[ \"$(tr -d '\\000')\" = '%s' ] && [ \"$PAM_RHOST\" = 192.0.2.7 ] && [ \"$PAM_SERVICE\" = resman-report ]\n", testPassword)
	if err := os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	// Any pam_exec failure is a system error, so the denial comes from pam_deny.
	verify := "auth [success=1 default=ignore] pam_exec.so quiet expose_authtok " + script +
		"\nauth requisite pam_deny.so\nauth required pam_permit.so\n"
	const permitted = "account required pam_permit.so\n"

	const refused, failed = "refused", "failed"
	tests := []struct {
		name     string
		login    string // Service file; the recheck runs when it is empty.
		recheck  string
		username string
		password string
		want     string
	}{
		{name: "password and address reach the module", login: verify + permitted, username: "anna", password: testPassword},
		{name: "wrong password", login: verify + permitted, username: "anna", password: "wrong", want: refused},
		{name: "later modules reuse the password", login: verify + verify + permitted, username: "anna", password: testPassword},
		{name: "denied authentication", login: "auth required pam_deny.so\n" + permitted, username: "anna", password: testPassword, want: refused},
		{name: "denied account", login: verify + "account required pam_deny.so\n", username: "anna", password: testPassword, want: refused},
		{name: "expired password", login: verify + "account required pam_debug.so acct=new_authtok_reqd\n", username: "anna", password: testPassword, want: refused},
		{name: "directory outage", login: "auth required pam_debug.so auth=authinfo_unavail\n" + permitted, username: "anna", password: testPassword, want: failed},
		{name: "module failure", login: "auth required pam_exec.so quiet expose_authtok " + script + "\n" + permitted, username: "anna", password: "wrong", want: failed},
		{name: "account system error", login: verify + "account required pam_debug.so acct=system_err\n", username: "anna", password: testPassword, want: failed},
		{name: "visible question", login: "auth required pam_permit.so\n" + permitted, password: testPassword, want: refused},
		{name: "ignored visible question", login: "auth optional pam_exec.so /bin/true\nauth required pam_debug.so\n" + permitted, password: testPassword, want: refused},
		{name: "recheck", recheck: permitted, username: "anna"},
		{name: "recheck ignores authentication", recheck: "auth required pam_deny.so\n" + permitted, username: "anna"},
		{name: "recheck denied", recheck: "account required pam_deny.so\n", username: "anna", want: refused},
		{name: "recheck outage", recheck: "account required pam_debug.so acct=authinfo_unavail\n", username: "anna", want: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			services := t.TempDir()
			service, text := "resman-report", tt.login
			if tt.login == "" {
				service, text = "resman-report-recheck", tt.recheck
			}
			if err := os.WriteFile(filepath.Join(services, service), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			p := systemPAM{confDir: services}
			var canonical string
			var err error
			if tt.login != "" {
				canonical, err = p.Login(tt.username, tt.password, "192.0.2.7")
			} else {
				canonical, err = p.Recheck(tt.username)
			}
			got := ""
			if err != nil {
				got = failed
				if errors.Is(err, ErrRefused) {
					got = refused
				}
			}
			if got != tt.want || (err == nil && canonical != tt.username) {
				t.Errorf("result = %q (name %q, error %v), want %q", got, canonical, err, tt.want)
			}
		})
	}
}
