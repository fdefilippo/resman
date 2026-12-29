// Package processidentity resolves the executable identity used by process policy.
package processidentity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// Identity contains the trusted executable path and the display-only kernel name.
type Identity struct {
	Executable string
	Comm       string
}

// ExecutableUnavailableError reports that /proc/PID/exe could not be resolved.
// Comm remains available for diagnostics but must never become a policy identity.
type ExecutableUnavailableError struct {
	PID int
	Err error
}

func (e *ExecutableUnavailableError) Error() string {
	return fmt.Sprintf("trusted executable identity unavailable for PID %d: %v", e.PID, e.Err)
}

func (e *ExecutableUnavailableError) Unwrap() error {
	return e.Err
}

// Read resolves one process identity from procfs. Failure to read comm is not
// fatal when exe is trustworthy because comm is used only for diagnostics.
func Read(procRoot string, pid int) (Identity, error) {
	processPath := filepath.Join(procRoot, strconv.Itoa(pid))
	var identity Identity
	if data, err := os.ReadFile(filepath.Join(processPath, "comm")); err == nil {
		identity.Comm = string(data)
	}
	executable, err := ReadExecutable(procRoot, pid)
	identity.Executable = executable
	return identity, err
}

// ReadExecutable reads only the policy identity. Accounting never needs the
// display name and must keep an unresolved executable explicitly unavailable.
func ReadExecutable(procRoot string, pid int) (string, error) {
	executable, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "exe"))
	if err != nil {
		return "", &ExecutableUnavailableError{PID: pid, Err: err}
	}
	return executable, nil
}

// Vanished recognizes procfs errors consistent with exit (resman-92x).
// For individual resources such as exe or io, these errors alone do not
// establish that the process is gone. Check the process lifetime separately.
func Vanished(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}
