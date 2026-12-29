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
	"sync/atomic"
	"testing"

	"github.com/fdefilippo/resman/internal/reportapi"
)

const testPassword = "correct horse"

// fakePAM accepts one password and renames the accounts listed in canonical.
type fakePAM struct {
	canonical map[string]string
	err       error
	logins    int
	remote    string
	hang      chan struct{}
}

func (f *fakePAM) Login(username, password, remote string) (string, error) {
	f.logins++
	f.remote = remote
	if password != testPassword {
		return "", fmt.Errorf("%w: authenticate", ErrRefused)
	}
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
		return entry, ErrUnknown
	}
	return entry, nil
}

func (f fakeGroups) UserID(name string) (uint32, error)  { return lookup(f, f.users, name) }
func (f fakeGroups) GroupID(name string) (uint32, error) { return lookup(f, f.groups, name) }
func (f fakeGroups) Account(name string) (Account, error) {
	uid, err := lookup(f, f.users, name)
	return Account{UID: uid, GIDs: f.members[name]}, err
}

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
	recheck := func(username string) Request {
		return Request{Operation: OperationRecheck, Username: username, RemoteAddress: "192.0.2.7"}
	}
	from := func(request Request, address string) Request {
		request.RemoteAddress = address
		return request
	}
	recheckWithPassword := recheck("anna")
	recheckWithPassword.Password = testPassword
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
		{name: "recheck", request: recheck("anna"), allowed: []string{"operators"}, want: OutcomeAccepted, username: "anna"},
		{name: "recheck of a primary group", request: recheck("bruno"), allowed: []string{"bruno"}, want: OutcomeAccepted, username: "bruno"},
		{name: "recheck does not ask PAM", request: recheck("anna"), allowed: []string{"operators"},
			pam: fakePAM{err: ErrRefused}, want: OutcomeAccepted, username: "anna"},
		{name: "recheck without a common group", request: recheck("anna"), allowed: []string{"auditors"}, want: OutcomeRefused, reason: "no allowed group"},
		{name: "recheck of a removed account", request: recheck("ghost"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "unknown"},
		{name: "recheck during an outage", request: recheck("anna"), allowed: []string{"operators"},
			failed: map[string]error{"anna": outage}, want: OutcomeUnavailable, reason: "did not answer"},
		{name: "canonical name", request: login("ANNA@example.org"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"ANNA@example.org": "anna"}}, want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "unknown allowed group beside a match", request: login("anna"), allowed: []string{"missing one", "operators"},
			want: OutcomeAccepted, username: "anna", reason: `"missing one"`, pamCalls: 1},

		{name: "wrong password", request: Request{Operation: OperationLogin, Username: "anna", Password: "wrong", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "authenticate", pamCalls: 1},
		{name: "membership cannot replace the password", request: login("bruno"), allowed: []string{"bruno"},
			pam: fakePAM{err: ErrRefused}, want: OutcomeRefused, reason: ErrRefused.Error(), pamCalls: 1},
		{name: "no common group", request: login("anna"), allowed: []string{"auditors", "bruno"}, want: OutcomeRefused, reason: "no allowed group", pamCalls: 1},
		{name: "only an unknown group", request: login("anna"), allowed: []string{"missing"}, want: OutcomeRefused, reason: `"missing"`, pamCalls: 1},
		{name: "group name differs in case", request: login("anna"), allowed: []string{"Operators"}, want: OutcomeRefused, reason: `"Operators"`, pamCalls: 1},
		{name: "empty policy", request: login("anna"), want: OutcomeRefused, reason: "no group is allowed"},
		{name: "UID 0", request: login("root"), allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "UID 0 under another name", request: login("toor"), allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "UID 0 recheck", request: recheck("root"), allowed: []string{"root"}, want: OutcomeRefused, reason: "UID 0"},
		{name: "canonical name with UID 0", request: login("admin@example.org"), allowed: []string{"root"},
			pam: fakePAM{canonical: map[string]string{"admin@example.org": "toor"}}, want: OutcomeRefused, reason: "UID 0", pamCalls: 1},
		{name: "account unknown to the name service", request: login("ghost"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "unknown", pamCalls: 1},
		{name: "empty canonical name", request: login("anna"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"anna": ""}}, want: OutcomeRefused, reason: "account name", pamCalls: 1},
		{name: "empty password", request: Request{Operation: OperationLogin, Username: "anna", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "password"},
		{name: "password cut by NUL", request: Request{Operation: OperationLogin, Username: "anna", Password: testPassword + "\x00x", RemoteAddress: "192.0.2.7"},
			allowed: []string{"operators"}, want: OutcomeRefused, reason: "password"},
		{name: "empty address", request: from(login("anna"), ""), allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "recheck without an address", request: from(recheck("anna"), ""), allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "address with a port", request: from(login("anna"), "192.0.2.7:51234"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "host name as address", request: from(login("anna"), "localhost"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "control character in the address zone", request: from(login("anna"), "fe80::1%a\nb"), allowed: []string{"operators"}, want: OutcomeRefused, reason: "address"},
		{name: "IPv6 address", request: from(login("anna"), "fe80::1%eth0"), allowed: []string{"operators"}, want: OutcomeAccepted, username: "anna", pamCalls: 1},
		{name: "recheck with a password", request: recheckWithPassword, allowed: []string{"operators"}, want: OutcomeRefused, reason: "password"},
		{name: "empty name", request: login(""), allowed: []string{"operators"}, want: OutcomeRefused, reason: "user name"},

		{name: "policy fetch error", request: login("anna"), policy: reportapi.ErrUnreachable, want: OutcomeUnavailable, reason: "not reachable"},
		{name: "name service error before PAM", request: login("anna"), allowed: []string{"operators"},
			failed: map[string]error{"anna": outage}, want: OutcomeUnavailable, reason: "did not answer"},
		{name: "name service error after PAM", request: login("ANNA"), allowed: []string{"operators"},
			pam: fakePAM{canonical: map[string]string{"ANNA": "anna"}}, failed: map[string]error{"anna": outage},
			want: OutcomeUnavailable, reason: "did not answer", pamCalls: 1},
		{name: "group lookup failure without a match", request: login("anna"), allowed: []string{"auditors", "missing", "operators"},
			failed: map[string]error{"operators": outage}, want: OutcomeUnavailable, reason: "did not answer", pamCalls: 1},
		{name: "group lookup failure before a match", request: login("anna"), allowed: []string{"auditors", "operators"},
			failed: map[string]error{"auditors": outage}, want: OutcomeAccepted, username: "anna", reason: "did not answer", pamCalls: 1},
		{name: "group lookup failure after a match", request: login("anna"), allowed: []string{"operators", "zeta"},
			failed: map[string]error{"zeta": outage}, want: OutcomeAccepted, username: "anna", reason: "did not answer", pamCalls: 1},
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
			checked := Checker{PAM: &tt.pam, Policy: policy, Groups: groups}.check(t.Context(), tt.request, new(atomic.Bool))
			response, reason := checked.response, checked.reason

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
			if tt.pam.logins != tt.pamCalls {
				t.Errorf("PAM was called %d times, want %d", tt.pam.logins, tt.pamCalls)
			}
			if tt.pamCalls > 0 && tt.pam.remote != tt.request.RemoteAddress {
				t.Errorf("PAM received the address %q, want %q", tt.pam.remote, tt.request.RemoteAddress)
			}
		})
	}
}

func TestGroupIDs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		groups string
	}{
		{"primary first", "1001 51 73"},
		{"primary last", "51 73 1001"},
		{"primary omitted", "51 73"},
		{"primary repeated", "1001 51 1001 73"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := groupIDs("1001", strings.Fields(tc.groups))
			if err != nil || !slices.Equal(got, []uint32{1001, 51, 73}) {
				t.Fatalf("groupIDs() = %v, %v", got, err)
			}
		})
	}
	if got, err := groupIDs("1001", []string{"51", "bad"}); err == nil || got != nil {
		t.Fatalf("invalid group returned partial membership: %v, %v", got, err)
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
	got, err := groups.Account(account.Username)
	primaryCount := 0
	for _, gid := range got.GIDs {
		if strconv.Itoa(int(gid)) == account.Gid {
			primaryCount++
		}
	}
	if err != nil || int(got.UID) != os.Getuid() || primaryCount != 1 {
		t.Errorf("Account() = %+v, %v, want UID %d and primary group %s exactly once", got, err, os.Getuid(), account.Gid)
	}
	if gid, err := groups.GroupID("root"); err != nil || gid != 0 {
		t.Errorf("GroupID(root) = %d, %v", gid, err)
	}

	const absent = "resman-report-absent"
	_, userErr := groups.UserID(absent)
	_, accountErr := groups.Account(absent)
	_, groupErr := groups.GroupID(absent)
	for call, err := range map[string]error{"UserID": userErr, "Account": accountErr, "GroupID": groupErr} {
		if !errors.Is(err, ErrUnknown) {
			t.Errorf("%s() error = %v, want ErrUnknown", call, err)
		}
		if call != "GroupID" && strings.Contains(err.Error(), absent) {
			t.Errorf("%s() error %q contains the typed name", call, err)
		}
	}
}

func TestLookupErrorsOmitTheName(t *testing.T) {
	const typed = "Summer2026!"
	for _, tt := range []struct{ err, want string }{
		// The form of os/user, which formats its cause as text.
		{"user: lookup username " + typed + ": input/output error", "look up the user: input/output error"},
		{"another form naming " + typed, "look up the user: the name service failed"},
	} {
		if got := lookupError(typed, errors.New(tt.err)); got.Error() != tt.want {
			t.Errorf("lookupError(%q) = %q, want %q", tt.err, got, tt.want)
		}
	}
}
