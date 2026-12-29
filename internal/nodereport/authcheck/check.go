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
	// OperationLogin verifies a password through PAM and the groups through NSS.
	OperationLogin Operation = "login"
	// OperationRecheck repeats the NSS step for an account that has signed in.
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
	// RemoteAddress is the IP address of the browser, without a port. A sign-in
	// passes it to PAM, whose modules treat a missing remote host as a local
	// login. Both operations log it.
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

// PAM verifies passwords. Login returns the canonical account name.
type PAM interface {
	Login(username, password, remote string) (canonical string, err error)
}

// Checker performs one check.
type Checker struct {
	PAM    PAM
	Policy func(context.Context) (reportapi.AccessPolicy, error)
	Groups GroupResolver
}

type checkStage string

const (
	stageRequest       checkStage = "request"
	stagePolicy        checkStage = "policy"
	stageNSSIdentity   checkStage = "nss_identity"
	stagePAM           checkStage = "pam"
	stagePAMAuth       checkStage = "pam_auth"
	stageNSSProfile    checkStage = "nss_profile"
	stageNSSGroups     checkStage = "nss_groups"
	stageAuthorization checkStage = "report_groups"
	stageTimeout       checkStage = "timeout"
)

// checkResult keeps diagnostics local. Only response travels over the socket.
type checkResult struct {
	response Response
	stage    checkStage
	reason   string
}

func result(outcome Outcome, stage checkStage, reason string) checkResult {
	return checkResult{response: Response{Outcome: outcome}, stage: stage, reason: reason}
}

// check sets known as soon as the user name turns out to be an account. The
// caller may read it even when a name service or PAM module hangs.
func (c Checker) check(ctx context.Context, request Request, known *atomic.Bool) checkResult {
	if problem := invalidRequest(request); problem != "" {
		return result(OutcomeRefused, stageRequest, problem)
	}
	policy, err := c.Policy(ctx)
	if err != nil {
		return result(OutcomeUnavailable, stagePolicy, fmt.Sprintf("read the access policy: %v", err))
	}
	checked := c.decide(request, policy.Groups, known)
	checked.response.Generation = policy.Generation
	return checked
}

func (c Checker) decide(request Request, allowed []string, known *atomic.Bool) checkResult {
	if len(allowed) == 0 {
		return result(OutcomeRefused, stagePolicy, "no group is allowed to sign in")
	}
	username := request.Username
	if request.Operation == OperationLogin {
		var ended *checkResult
		if username, ended = c.authenticate(request, known); ended != nil {
			return *ended
		}
	}
	// Only NSS decides who is authorized. A recheck starts here, with the
	// canonical name that PAM returned at sign-in.
	account, err := c.Groups.Account(username)
	if err != nil {
		if errors.Is(err, ErrUnknown) {
			return result(OutcomeRefused, stageNSSProfile, err.Error())
		}
		return result(OutcomeUnavailable, stageNSSProfile, err.Error())
	}
	known.Store(true)
	if account.UID == 0 {
		return result(OutcomeRefused, stageNSSProfile, "UID 0 cannot sign in")
	}

	checked := resolveGroups(c.Groups, allowed).authorize(account)
	if checked.response.Outcome == OutcomeAccepted {
		checked.response.Username = username
	}
	return checked
}

// authenticate returns the canonical name of an account whose password PAM
// accepted, or the result that ends the check.
func (c Checker) authenticate(request Request, known *atomic.Bool) (string, *checkResult) {
	end := func(checked checkResult) (string, *checkResult) { return "", &checked }
	// Reject UID 0 before sending a password to PAM. PAM may translate an
	// alias that NSS does not know, so defer profiling until it returns.
	uid, err := c.Groups.UserID(request.Username)
	switch {
	case errors.Is(err, ErrUnknown):
	case err != nil:
		return end(result(OutcomeUnavailable, stageNSSIdentity, err.Error()))
	case uid == 0:
		known.Store(true)
		return end(result(OutcomeRefused, stageNSSIdentity, "UID 0 cannot sign in"))
	default:
		known.Store(true)
	}
	username, err := c.PAM.Login(request.Username, request.Password, request.RemoteAddress)
	if err != nil {
		return end(pamResult(err))
	}
	if !validText(username) {
		return end(result(OutcomeRefused, stagePAM, "PAM returned an unusable account name"))
	}
	return username, nil
}

func pamResult(err error) checkResult {
	stage := stagePAM
	if failure, ok := errors.AsType[*pamFailure](err); ok {
		stage = failure.stage
	}
	if errors.Is(err, ErrRefused) {
		return result(OutcomeRefused, stage, err.Error())
	}
	return result(OutcomeUnavailable, stage, err.Error())
}

// authorize compares numeric memberships only. A matching GID suffices even
// when another configured name is unknown or its lookup failed.
func (g resolvedGroups) authorize(account Account) checkResult {
	checked := result(OutcomeRefused, stageAuthorization, "the account is in no allowed group")
	for _, gid := range g.gids {
		if slices.Contains(account.GIDs, gid) {
			checked = result(OutcomeAccepted, stageAuthorization, "the account is in an allowed group")
			break
		}
	}
	if g.failure != nil {
		if checked.response.Outcome != OutcomeAccepted {
			checked = result(OutcomeUnavailable, stageNSSGroups, "the account is in no allowed group that could be looked up")
		}
		checked.reason += fmt.Sprintf("; failed lookups: %v", g.failure)
	}
	if len(g.unknown) > 0 {
		if len(g.gids) == 0 {
			checked.stage = stageNSSGroups
		}
		checked.reason += fmt.Sprintf("; allowed groups unknown to the name service: %q", g.unknown)
	}
	return checked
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
