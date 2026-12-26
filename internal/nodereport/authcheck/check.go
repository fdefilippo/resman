// Package authcheck decides who may sign in to the node report. The privileged
// side (Serve) runs as root, one process per check; the web service reaches it
// through Client.
package authcheck

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/fdefilippo/resman/internal/reportapi"
)

// Operation selects what a check does.
type Operation string

const (
	// OperationLogin verifies a password, the account and its groups.
	OperationLogin Operation = "login"
	// OperationRecheck repeats the account and group steps without a password.
	OperationRecheck Operation = "recheck"
)

// Outcome is the only result of a check that leaves the host's journal.
type Outcome string

const (
	OutcomeAccepted Outcome = "accepted"
	OutcomeRefused  Outcome = "refused"
	// OutcomeUnavailable means that the check could not be completed.
	OutcomeUnavailable Outcome = "unavailable"
)

// maxNameBytes bounds a user name and a browser address.
const maxNameBytes = 256

// Request asks for one check.
type Request struct {
	Operation Operation `json:"operation"`
	Username  string    `json:"username"`
	Password  string    `json:"password,omitempty"`
	// RemoteAddress is the IP address of the browser, without a port. Both
	// operations require it: PAM modules treat a missing remote host as a local
	// login, and an origin rule must decide alike in both.
	RemoteAddress string `json:"remote_address"`
}

// Response answers one check.
type Response struct {
	Outcome Outcome `json:"outcome"`
	// Username is the canonical account name, set only when accepted.
	Username string `json:"username,omitempty"`
	// Generation identifies the access policy that this check applied. It is
	// empty when the check ended before reading the policy.
	Generation string `json:"generation,omitempty"`
}

// ErrRefused marks a PAM result that denies access. Any other PAM error means
// that the check could not be completed.
var ErrRefused = errors.New("refused by the PAM service")

// PAM verifies accounts. Both methods return the canonical account name.
type PAM interface {
	Login(username, password, remote string) (canonical string, err error)
	Recheck(username, remote string) (canonical string, err error)
}

// Checker performs one check.
type Checker struct {
	PAM    PAM
	Policy func(context.Context) (reportapi.AccessPolicy, error)
	Groups GroupResolver
}

// Check decides one request. The reason is for the journal only: it contains neither
// the password nor a user name that does not exist, and the browser must not see it.
//
// Check sets known as soon as the user name turns out to be an account. The caller
// may read it while Check still runs.
func (c Checker) Check(ctx context.Context, request Request, known *atomic.Bool) (Response, string) {
	if problem := invalidRequest(request); problem != "" {
		return Response{Outcome: OutcomeRefused}, problem
	}
	policy, err := c.Policy(ctx)
	if err != nil {
		return Response{Outcome: OutcomeUnavailable}, fmt.Sprintf("read the access policy: %v", err)
	}
	username, outcome, reason := c.decide(request, policy.Groups, known)
	return Response{Outcome: outcome, Username: username, Generation: policy.Generation}, reason
}

// decide returns the canonical name only with OutcomeAccepted.
func (c Checker) decide(request Request, allowed []string, known *atomic.Bool) (string, Outcome, string) {
	if len(allowed) == 0 {
		return "", OutcomeRefused, "no group is allowed to sign in"
	}
	// PAM may still translate a name that the name service does not know.
	uid, err := c.Groups.UserID(request.Username)
	switch {
	case errors.Is(err, ErrUnknown):
	case err != nil:
		return "", OutcomeUnavailable, err.Error()
	case uid == 0:
		known.Store(true)
		return "", OutcomeRefused, "UID 0 cannot sign in"
	default:
		known.Store(true)
	}

	var username string
	if request.Operation == OperationLogin {
		username, err = c.PAM.Login(request.Username, request.Password, request.RemoteAddress)
	} else {
		username, err = c.PAM.Recheck(request.Username, request.RemoteAddress)
	}
	switch {
	case errors.Is(err, ErrRefused):
		return "", OutcomeRefused, err.Error()
	case err != nil:
		return "", OutcomeUnavailable, err.Error()
	case !validText(username):
		return "", OutcomeRefused, "PAM returned an unusable account name"
	}

	outcome, reason := c.authorize(username, allowed, known)
	if outcome != OutcomeAccepted {
		username = ""
	}
	return username, outcome, reason
}

// authorize requires membership of one allowed group. It compares GIDs, because
// two group names can share one. One match is enough, whatever happens to the
// other names. An allowed name unknown to the name service grants nothing and is
// part of the reason: the daemon does not resolve names, so nothing else reports
// it.
func (c Checker) authorize(username string, allowed []string, known *atomic.Bool) (Outcome, string) {
	account, err := c.Groups.Account(username)
	if err != nil {
		return lookupFailure(err)
	}
	known.Store(true) // PAM translated the typed name into this account.
	if account.UID == 0 {
		return OutcomeRefused, "UID 0 cannot sign in"
	}
	member := false
	var unknown []string
	var failure error
	for _, name := range allowed {
		gid, err := c.Groups.GroupID(name)
		switch {
		case errors.Is(err, ErrUnknown):
			unknown = append(unknown, name)
		case err != nil:
			failure = errors.Join(failure, err)
		case slices.Contains(account.GIDs, gid):
			member = true
		}
	}
	outcome, reason := OutcomeRefused, "the account is in no allowed group"
	switch {
	case member:
		outcome, reason = OutcomeAccepted, "the account is in an allowed group"
	case failure != nil:
		outcome, reason = OutcomeUnavailable, "the account is in no allowed group that could be looked up"
	}
	if failure != nil {
		reason += fmt.Sprintf("; failed lookups: %v", failure)
	}
	if len(unknown) > 0 {
		reason += fmt.Sprintf("; allowed groups unknown to the name service: %q", unknown)
	}
	return outcome, reason
}

func lookupFailure(err error) (Outcome, string) {
	if errors.Is(err, ErrUnknown) {
		return OutcomeRefused, err.Error()
	}
	return OutcomeUnavailable, err.Error()
}

// invalidRequest describes why a request cannot reach PAM, without quoting it.
func invalidRequest(request Request) string {
	login := request.Operation == OperationLogin
	switch {
	case !login && request.Operation != OperationRecheck:
		return "unknown operation"
	case !validText(request.Username):
		return "invalid user name"
	case !validAddress(request.RemoteAddress):
		return "invalid browser address"
	case login && request.Password == "":
		return "empty password"
	case strings.ContainsRune(request.Password, 0):
		// PAM would verify only the part before the NUL.
		return "the password contains a NUL character"
	case !login && request.Password != "":
		return "a recheck takes no password"
	}
	return ""
}

// validAddress also applies the text rule, because an IPv6 zone is free text.
func validAddress(text string) bool {
	_, err := netip.ParseAddr(text)
	return err == nil && validText(text)
}

func validText(text string) bool {
	return text != "" && len(text) <= maxNameBytes && !strings.ContainsFunc(text, unicode.IsControl)
}
