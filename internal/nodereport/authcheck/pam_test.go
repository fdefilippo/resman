package authcheck

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
		pam.ErrOpen: true, pam.ErrSymbol: true, pam.ErrModuleUnknown: true, pam.ErrCredInsufficient: true,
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

// buildTestModule compiles a PAM module for what no installed module does alone.
// Its argument selects the action: "rename" sets PAM_USER to "anna", as a
// directory module does with an alias; "hidden" and "visible" ask a question and
// succeed without an answer. The headers are those of the PAM binding.
func buildTestModule(t *testing.T, directory string) string {
	t.Helper()
	const source = `#include <stdlib.h>
#include <string.h>
#include <security/pam_modules.h>
#include <security/pam_ext.h>
static int act(pam_handle_t *pamh, int argc, const char **argv) {
	char *answer = NULL;
	if (argc != 1) return PAM_SERVICE_ERR;
	if (!strcmp(argv[0], "rename")) return pam_set_item(pamh, PAM_USER, "anna");
	pam_prompt(pamh, strcmp(argv[0], "hidden") ? PAM_PROMPT_ECHO_ON : PAM_PROMPT_ECHO_OFF, &answer, "Code: ");
	free(answer);
	return PAM_SUCCESS;
}
int pam_sm_authenticate(pam_handle_t *pamh, int flags, int argc, const char **argv) { return act(pamh, argc, argv); }
int pam_sm_acct_mgmt(pam_handle_t *pamh, int flags, int argc, const char **argv) { return act(pamh, argc, argv); }
int pam_sm_setcred(pam_handle_t *pamh, int flags, int argc, const char **argv) { return PAM_SUCCESS; }
`
	input, module := filepath.Join(directory, "module.c"), filepath.Join(directory, "module.so")
	if err := os.WriteFile(input, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("gcc", "-shared", "-fPIC", "-o", module, input, "-lpam").CombinedOutput(); err != nil {
		t.Fatalf("compile the test module: %v\n%s", err, output)
	}
	return module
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
	origin := filepath.Join(directory, "origin")
	if err := os.WriteFile(origin, []byte("#!/bin/sh\n[ \"$PAM_RHOST\" = 192.0.2.7 ] && [ \"$PAM_TYPE\" = account ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fromOrigin := "account [success=1 default=ignore] pam_exec.so quiet " + origin +
		"\naccount requisite pam_deny.so\naccount required pam_permit.so\n"
	module := buildTestModule(t, directory)
	const missing = "/nonexistent/pam_resman_absent.so"

	const refused, failed = "refused", "failed"
	tests := []struct {
		name      string
		login     string // Service file; the recheck runs when it is empty.
		recheck   string
		username  string
		password  string
		canonical string // The user name when empty.
		remote    string // 192.0.2.7 when empty.
		want      string
		wantStage checkStage
	}{
		{name: "password and address reach the module", login: verify + permitted, username: "anna", password: testPassword},
		{name: "wrong password", wantStage: stagePAMAuth, login: verify + permitted, username: "anna", password: "wrong", want: refused},
		{name: "later modules reuse the password", login: verify + verify + permitted, username: "anna", password: testPassword},
		{name: "denied authentication", login: "auth required pam_deny.so\n" + permitted, username: "anna", password: testPassword, want: refused},
		{name: "denied account", wantStage: stagePAMAccount, login: verify + "account required pam_deny.so\n", username: "anna", password: testPassword, want: refused},
		{name: "expired password", login: verify + "account required pam_debug.so acct=new_authtok_reqd\n", username: "anna", password: testPassword, want: refused},
		{name: "directory outage", wantStage: stagePAMAuth, login: "auth required pam_debug.so auth=authinfo_unavail\n" + permitted, username: "anna", password: testPassword, want: failed},
		{name: "module failure", login: "auth required pam_exec.so quiet expose_authtok " + script + "\n" + permitted, username: "anna", password: "wrong", want: failed},
		{name: "account system error", wantStage: stagePAMAccount, login: verify + "account required pam_debug.so acct=system_err\n", username: "anna", password: testPassword, want: failed},
		{name: "visible question", login: "auth required pam_permit.so\n" + permitted, password: testPassword, want: refused},
		{name: "ignored visible question", login: verify + "auth required " + module + " visible\n" + permitted, username: "anna", password: testPassword, want: refused},
		{name: "ignored second hidden question", login: verify + "auth required " + module + " hidden\n" + permitted, username: "anna", password: testPassword, want: refused},
		{name: "question during a recheck", recheck: "account required " + module + " hidden\n", username: "anna", want: refused},
		{name: "module renames the account", login: verify + "auth required " + module + " rename\n" + permitted, username: "ANNA", password: testPassword, canonical: "anna"},
		{name: "success without a question", login: "auth required pam_permit.so\n" + permitted, username: "anna", password: testPassword, want: refused},
		{name: "missing authentication module", login: "auth required " + missing + "\n" + permitted, username: "anna", password: testPassword, want: failed},
		{name: "missing account module", login: verify + "account required " + missing + "\n", username: "anna", password: testPassword, want: failed},
		{name: "recheck", recheck: permitted, username: "anna"},
		{name: "recheck from the allowed origin", recheck: fromOrigin, username: "anna"},
		{name: "recheck from another origin", recheck: fromOrigin, username: "anna", remote: "198.51.100.1", want: refused},
		{name: "recheck renames the account", recheck: "account required " + module + " rename\n", username: "ANNA", canonical: "anna"},
		{name: "recheck with a missing module", recheck: "account required " + missing + "\n", username: "anna", want: failed},
		{name: "recheck ignores authentication", recheck: "auth required pam_deny.so\n" + permitted, username: "anna"},
		{name: "recheck denied", wantStage: stagePAMAccount, recheck: "account required pam_deny.so\n", username: "anna", want: refused},
		{name: "recheck outage", wantStage: stagePAMAccount, recheck: "account required pam_debug.so acct=authinfo_unavail\n", username: "anna", want: failed},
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
			remote, wantName := cmp.Or(tt.remote, "192.0.2.7"), cmp.Or(tt.canonical, tt.username)
			var canonical string
			var err error
			if tt.login != "" {
				canonical, err = p.Login(tt.username, tt.password, remote)
			} else {
				canonical, err = p.Recheck(tt.username, remote)
			}
			got := ""
			if err != nil {
				got = failed
				if errors.Is(err, ErrRefused) {
					got = refused
				}
			}
			if tt.wantStage != "" && err != nil {
				if stage := pamResult(err).stage; stage != tt.wantStage {
					t.Errorf("stage = %q, want %q", stage, tt.wantStage)
				}
			}
			if got != tt.want || (err == nil && canonical != wantName) {
				t.Errorf("result = %q (name %q, error %v), want %q (name %q)", got, canonical, err, tt.want, wantName)
			}
		})
	}
}
