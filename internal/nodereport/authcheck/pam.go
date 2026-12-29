package authcheck

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"

	"github.com/msteinert/pam/v2"
)

// PAM services. The recheck has its own, because pam_faillock can clear its
// failure count during account management.
const (
	loginService   = "resman-report"
	recheckService = "resman-report-recheck"
)

// systemPAM runs the PAM library of this host.
type systemPAM struct {
	confDir string // Directory of the service files; empty selects the system's.
}

// NewPAM returns the PAM library of this host.
func NewPAM() PAM { return systemPAM{} }

// pamFailure preserves the failing step without parsing localized PAM messages.
type pamFailure struct {
	stage checkStage
	cause error
}

func (e *pamFailure) Error() string { return e.cause.Error() }
func (e *pamFailure) Unwrap() error { return e.cause }

func (p systemPAM) Login(username, password, remote string) (string, error) {
	return p.run(loginService, username, remote, &conversation{password: &password})
}

func (p systemPAM) Recheck(username, remote string) (string, error) {
	return p.run(recheckService, username, remote, &conversation{})
}

func (c *conversation) authenticate(t *pam.Transaction) error {
	if err := c.verdict("authentication", t.Authenticate(pam.DisallowNullAuthtok)); err != nil {
		return err
	}
	// A module such as pam_rootok may accept the helper's own UID without
	// asking the browser's user for a password.
	if !c.answered.Load() {
		return fmt.Errorf("%w: it did not ask for the password", ErrRefused)
	}
	return nil
}

// run keeps credential and account checks in one PAM transaction. Both login
// and recheck must pass the host's account policy before NSS profiling.
func (p systemPAM) run(service, username, remote string, conv *conversation) (canonical string, err error) {
	// A module may keep state of the calling thread between two steps.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var transaction *pam.Transaction
	if p.confDir == "" {
		transaction, err = pam.Start(service, username, conv)
	} else {
		transaction, err = pam.StartConfDir(service, username, conv, p.confDir)
	}
	if err != nil {
		return "", classify("start", err)
	}
	defer func() {
		if endErr := transaction.End(); endErr != nil {
			canonical, err = "", errors.Join(err, fmt.Errorf("PAM end: %w", endErr))
		}
	}()
	if err := conv.verdict("set the remote host", transaction.SetItem(pam.Rhost, remote)); err != nil {
		return "", err
	}
	if service != recheckService {
		if err := conv.authenticate(transaction); err != nil {
			return "", &pamFailure{stagePAMAuth, err}
		}
	}
	if err := conv.verdict("account management", transaction.AcctMgmt(pam.DisallowNullAuthtok)); err != nil {
		return "", &pamFailure{stagePAMAccount, err}
	}
	canonical, err = transaction.GetItem(pam.User)
	return canonical, classify("read the account name", err)
}

// classify separates a denial from a check that PAM could not complete.
func classify(step string, err error) error {
	if err == nil {
		return nil
	}
	status, ok := errors.AsType[pam.Error](err)
	if !ok {
		return fmt.Errorf("PAM %s: %w", step, err)
	}
	switch status {
	case pam.ErrSystem, pam.ErrAuthinfoUnavail, pam.ErrService, pam.ErrBuf, pam.ErrAbort,
		pam.ErrOpen, pam.ErrSymbol, pam.ErrModuleUnknown, pam.ErrCredInsufficient:
		return fmt.Errorf("PAM %s: %w", step, err)
	}
	return fmt.Errorf("%w: %s: %w", ErrRefused, step, err)
}

var errQuestion = errors.New("the PAM service asked for more than one password")

// conversation answers one hidden prompt with the password. A module may call it
// from a thread of its own.
type conversation struct {
	password *string // Nil when there is none to give.
	answered atomic.Bool
	refused  atomic.Bool
}

// RespondPAM implements pam.ConversationHandler.
func (c *conversation) RespondPAM(style pam.Style, _ string) (string, error) {
	switch style {
	case pam.TextInfo, pam.ErrorMsg:
		return "", nil
	case pam.PromptEchoOff:
		if c.password != nil && !c.answered.Swap(true) {
			return *c.password, nil
		}
	}
	c.refused.Store(true)
	return "", errQuestion
}

// RespondPAMBinary implements pam.BinaryConversationHandler. Without it the
// library would reject a binary prompt itself, and the refusal would be lost.
func (c *conversation) RespondPAMBinary(pam.BinaryPointer) ([]byte, error) {
	c.refused.Store(true)
	return nil, errQuestion
}

// verdict classifies the status of one step. A refused question decides first:
// the module sees only a conversation error, which it may translate or ignore.
func (c *conversation) verdict(step string, err error) error {
	if c.refused.Load() {
		return fmt.Errorf("%w: %s: %w", ErrRefused, step, errQuestion)
	}
	return classify(step, err)
}
