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

type pamStep struct {
	name string
	run  func(*pam.Transaction) error
}

var accountStep = pamStep{"account management", func(t *pam.Transaction) error {
	return t.AcctMgmt(pam.DisallowNullAuthtok)
}}

func remoteHostStep(remote string) pamStep {
	return pamStep{"set the remote host", func(t *pam.Transaction) error { return t.SetItem(pam.Rhost, remote) }}
}

func (p systemPAM) Login(username, password, remote string) (string, error) {
	conv := &conversation{password: &password}
	authenticate := func(t *pam.Transaction) error {
		if err := t.Authenticate(pam.DisallowNullAuthtok); err != nil {
			return err
		}
		// A module such as pam_rootok succeeds without a question, because this
		// process is root. That says nothing about the browser's user.
		if !conv.answered.Load() {
			return fmt.Errorf("%w: it did not ask for the password", ErrRefused)
		}
		return nil
	}
	return p.run(loginService, username, conv, remoteHostStep(remote), pamStep{"authentication", authenticate}, accountStep)
}

func (p systemPAM) Recheck(username, remote string) (string, error) {
	return p.run(recheckService, username, &conversation{}, remoteHostStep(remote), accountStep)
}

func (p systemPAM) run(service, username string, conv *conversation, steps ...pamStep) (canonical string, err error) {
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
	for _, step := range steps {
		if err := conv.verdict(step.name, step.run(transaction)); err != nil {
			return "", err
		}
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
