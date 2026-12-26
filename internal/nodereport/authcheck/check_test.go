package authcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/fdefilippo/resman/internal/reportapi"
)

const testPassword = "correct horse"

// fakePAM accepts one password and renames the accounts listed in canonical.
type fakePAM struct {
	canonical map[string]string
	err       error
	logins    int
	rechecks  int
	remote    string
	hang      chan struct{}
}

func (f *fakePAM) Login(username, password, remote string) (string, error) {
	f.logins++
	f.remote = remote
	if password != testPassword {
		return "", fmt.Errorf("%w: authenticate", ErrRefused)
	}
	return f.finish(username)
}

func (f *fakePAM) Recheck(username string) (string, error) {
	f.rechecks++
	return f.finish(username)
}

func (f *fakePAM) finish(username string) (string, error) {
	if f.hang != nil {
		<-f.hang
	}
	if name, renamed := f.canonical[username]; renamed {
		username = name
	}
	return username, f.err
}

type fakeGroups struct {
	users   map[string]uint32
	members map[string][]uint32 // The primary group is an ordinary entry.
	groups  map[string]uint32
	failed  map[string]error // By user or group name.
}

func lookup[T any](f fakeGroups, entries map[string]T, name string) (T, error) {
	entry, known := entries[name]
	if err := f.failed[name]; err != nil {
		return entry, err
	}
	if !known {
		return entry, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	return entry, nil
}

func (f fakeGroups) UserID(name string) (uint32, error)     { return lookup(f, f.users, name) }
func (f fakeGroups) GroupIDs(name string) ([]uint32, error) { return lookup(f, f.members, name) }
func (f fakeGroups) GroupID(name string) (uint32, error)    { return lookup(f, f.groups, name) }

func testGroups() fakeGroups {
	return fakeGroups{
		users:   map[string]uint32{"root": 0, "toor": 0, "anna": 1000, "bruno": 1001},
		members: map[string][]uint32{"root": {0}, "toor": {0}, "anna": {1000, 50}, "bruno": {1001}},
		groups:  map[string]uint32{"root": 0, "operators": 50, "operators-alias": 50, "bruno": 1001, "auditors": 60},
	}
}

func policyOf(groups ...string) func(context.Context) (reportapi.AccessPolicy, error) {
	return func(context.Context) (reportapi.AccessPolicy, error) { return reportapi.NewAccessPolicy(groups), nil }
}

func TestChecker(t *testing.T) {
	outage := errors.New("directory did not answer")
	login := func(username string) Request {
		return Request{Operation: OperationLogin, Username: username, Password: testPassword, RemoteAddress: "192.0.2.7"}
	}
	tests := []struct {
		name     string
		request  Request
		allowed  []string
		pam      fakePAM
		failed   map[string]error
		policy   error
		want     Outcome
		username string
		reason   string // Matched as a substring.
		pamCalls int
	}{
		{name: "supplementary group", request: login("anna"), allowed: []string{"operators"}, want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "primary group", request: login("bruno"), allowed: []string{"bruno"}, want: OutcomeAccepted, username: "bruno", pamCalls: 1},
		{name: "second name of the same GID", request: login("anna"), allowed: []string{"operators-alias"}, want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "recheck", request: Request{Operation: OperationRecheck, Username: "anna"}, allowed: []string{"operators"},
			want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "canonical name", request: login("ANNA@example.org"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"ANNA@example.org": "anna"}}, want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "unknown allowed group beside a match", request: login("anna"), allowed: []string{"missing one", "operators"},
			want: OutcomeAccepted, username: "anna", reason: `"missing one"`, pamCalls: 1},

		{name: "wrong password", request: Request{Operation: OperationLogin, Username: "anna", Password: "wrong", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "authenticate", pamCalls: 1},
		{name: "account refused", request: login("anna"), allowed: []string{"operators"},
			pam: fakePAM{err: fmt.Errorf("%w: account expired", ErrRefused)}, want: OutcomeRefused, reason: "account expired", pamCalls: 1},
		{name: "no common group", request: login("anna"), allowed: []string{"auditors", "bruno"}, want: OutcomeRefused, reason: "no allowed group", pamCalls: 1},
		{name: "only an unknown group", request: login("anna"), allowed: []string{"missing"}, want: OutcomeRefused, reason: `"missing"`, pamCalls: 1},
		{name: "group name differs in case", request: login("anna"), allowed: []string{"Operators"}, want: OutcomeRefused, reason: `"Operators"`, pamCalls: 1},
		{name: "empty policy", request: login("anna"), want: OutcomeRefused, reason: "no group is allowed"},
		{name: "UID 0", request: login("root"), allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "UID 0 under another name", request: login("toor"), allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "UID 0 recheck", request: Request{Operation: OperationRecheck, Username: "root"}, allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "canonical name with UID 0", request: login("admin@example.org"), allowed: []string{"root"},
			pam: fakePAM{canonical: map[string]string{"admin@example.org": "toor"}}, want: OutcomeRefused, reason: "UID 0", pamCalls: 1},
		{name: "account unknown to the name service", request: login("ghost"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "unknown", pamCalls: 1},
		{name: "empty canonical name", request: login("anna"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"anna": ""}}, want: OutcomeRefused, reason: "account name", pamCalls: 1},
		{name: "empty password", request: Request{Operation: OperationLogin, Username: "anna", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "password"},
		{name: "password cut by NUL", request: Request{Operation: OperationLogin, Username: "anna", Password: testPassword + "\x00x", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "password"},
		{name: "empty address", request: Request{Operation: OperationLogin, Username: "anna", Password: testPassword},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "empty name", request: login(""), allowed: []string{"operators"}, want: OutcomeRefused, reason: "user name"},

		{name: "policy fetch error", request: login("anna"), policy: reportapi.ErrUnreachable, want: OutcomeUnavailable, reason: "not reachable"},
		{name: "name service error before PAM", request: login("anna"), allowed: []string{"operators"},
			failed: map[string]error{"anna": outage}, want: OutcomeUnavailable, reason: "did not answer"},
		{name: "name service error after PAM", request: login("ANNA"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"ANNA": "anna"}}, failed: map[string]error{"anna": outage},
			want: OutcomeUnavailable, reason: "did not answer", pamCalls: 1},
		{name: "name service error on an allowed group", request: login("anna"), allowed: []string{"operators"},
			failed: map[string]error{"operators": outage}, want: OutcomeUnavailable, reason: "did not answer", pamCalls: 1},
		{name: "PAM system error", request: login("anna"), allowed: []string{"operators"},
			pam: fakePAM{err: errors.New("authenticate: System error")}, want: OutcomeUnavailable, reason: "System error", pamCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groups := testGroups()
			groups.failed = tt.failed
			policy := policyOf(tt.allowed...)
			if tt.policy != nil {
				policy = func(context.Context) (reportapi.AccessPolicy, error) { return reportapi.AccessPolicy{}, tt.policy }
			}
			response, reason := Checker{PAM: &tt.pam, Policy: policy, Groups: groups}.Check(t.Context(), tt.request)

			want := Response{Outcome: tt.want, Username: tt.username}
			if tt.policy == nil && response.Generation != "" {
				want.Generation = reportapi.NewAccessPolicy(tt.allowed).Generation
			}
			if response != want || (tt.want == OutcomeAccepted && response.Generation == "") {
				t.Errorf("Check() = %+v (%s), want %+v", response, reason, want)
			}
			if reason == "" || !strings.Contains(reason, tt.reason) || strings.Contains(reason, testPassword) {
				t.Errorf("reason = %q, want it to contain %q and no password", reason, tt.reason)
			}
			if calls := tt.pam.logins + tt.pam.rechecks; calls != tt.pamCalls {
				t.Errorf("PAM was called %d times, want %d", calls, tt.pamCalls)
			}
			if tt.pam.logins > 0 && tt.pam.remote != tt.request.RemoteAddress {
				t.Errorf("PAM received the address %q, want %q", tt.pam.remote, tt.request.RemoteAddress)
			}
			if tt.request.Operation == OperationRecheck && tt.pam.logins > 0 {
				t.Error("a recheck used the login service")
			}
		})
	}
}

func TestSystemGroups(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	groups := NewGroupResolver()

	uid, err := groups.UserID(account.Username)
	if err != nil || int(uid) != os.Getuid() {
		t.Errorf("UserID() = %d, %v, want %d", uid, err, os.Getuid())
	}
	gids, err := groups.GroupIDs(account.Username)
	if err != nil || !slices.ContainsFunc(gids, func(gid uint32) bool { return strconv.Itoa(int(gid)) == account.Gid }) {
		t.Errorf("GroupIDs() = %v, %v, want the primary group %s", gids, err, account.Gid)
	}
	if gid, err := groups.GroupID("root"); err != nil || gid != 0 {
		t.Errorf("GroupID(root) = %d, %v", gid, err)
	}

	const absent = "resman-report-absent"
	_, userErr := groups.UserID(absent)
	_, membersErr := groups.GroupIDs(absent)
	_, groupErr := groups.GroupID(absent)
	for call, err := range map[string]error{"UserID": userErr, "GroupIDs": membersErr, "GroupID": groupErr} {
		if !errors.Is(err, ErrUnknown) {
			t.Errorf("%s() error = %v, want ErrUnknown", call, err)
		}
	}
}
