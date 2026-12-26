package reportsocket

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	directoryMode = os.FileMode(0755)
	// Every local user may connect; SO_PEERCRED decides who is answered.
	socketMode       = os.FileMode(0666)
	staleDialTimeout = time.Second
)

// listenPrivateSocket opens the socket in a directory that only this process
// owner can change. It returns the identity of the socket file, so that closing
// removes this socket and nothing else.
func listenPrivateSocket(path string) (*net.UnixListener, os.FileInfo, error) {
	if err := ensureSocketDirectory(filepath.Dir(path)); err != nil {
		return nil, nil, err
	}
	if err := removeStaleSocket(path); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, fmt.Errorf("listen on report socket %s: %w", path, err)
	}
	listener.SetUnlinkOnClose(false)
	info, err := os.Lstat(path)
	if err == nil {
		err = os.Chmod(path, socketMode)
	}
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("set report socket %s to mode %04o: %w", path, socketMode, err),
			listener.Close(), os.Remove(path))
	}
	return listener, info, nil
}

func ensureSocketDirectory(directory string) error {
	if err := validateAncestors(directory); err != nil {
		return err
	}
	err := os.Mkdir(directory, directoryMode)
	if err == nil {
		// Mkdir applies the umask, which could hide the socket from its readers.
		err = os.Chmod(directory, directoryMode)
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create report socket directory %s: %w", directory, err)
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return fmt.Errorf("inspect report socket directory %s: %w", directory, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("report socket directory %s is not a directory; remove it so that resman can create it", directory)
	}
	owner, err := ownerUID(info)
	if err != nil {
		return err
	}
	if owner != os.Geteuid() || info.Mode().Perm() != directoryMode {
		return fmt.Errorf("report socket directory %s has owner UID %d and mode %04o; it must be owned by UID %d with mode %04o",
			directory, owner, info.Mode().Perm(), os.Geteuid(), directoryMode)
	}
	return nil
}

// validateAncestors refuses a path that another user could redirect. It applies
// the rules used for the metrics database and the systemd lease journal.
func validateAncestors(directory string) error {
	if !filepath.IsAbs(directory) {
		return fmt.Errorf("report socket directory %s is not an absolute path", directory)
	}
	trusted := func(uid int) bool { return uid == os.Geteuid() || uid == 0 }
	childTrusted := true
	for current := filepath.Clean(directory); current != filepath.Dir(current); current = filepath.Dir(current) {
		parent := filepath.Dir(current)
		info, err := os.Lstat(parent)
		if err != nil {
			return fmt.Errorf("inspect report socket ancestor %s: %w", parent, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("report socket ancestor %s is not a directory", parent)
		}
		owner, err := ownerUID(info)
		if err != nil {
			return err
		}
		sharedWrite := info.Mode().Perm()&0022 != 0
		stickyProtects := info.Mode()&os.ModeSticky != 0 && childTrusted
		if !trusted(owner) || (sharedWrite && !stickyProtects) {
			return fmt.Errorf("report socket ancestor %s can be changed by an untrusted user", parent)
		}
		childTrusted = trusted(owner)
	}
	return nil
}

// removeStaleSocket removes a socket that no process listens on, as left by a
// daemon that was killed. It leaves everything else in place.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect report socket %s: %w", path, err)
	}
	if info.Mode().Type() != os.ModeSocket {
		return fmt.Errorf("%s is not a socket; remove it so that resman can listen there", path)
	}
	conn, err := net.DialTimeout("unix", path, staleDialTimeout)
	if err == nil {
		return errors.Join(fmt.Errorf("another process listens on report socket %s", path), conn.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("probe report socket %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale report socket: %w", err)
	}
	return nil
}

// removeOwnSocket removes the socket file created by listenPrivateSocket.
func removeOwnSocket(path string, created os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect report socket %s: %w", path, err)
	}
	if !os.SameFile(created, current) {
		return fmt.Errorf("report socket %s was replaced; it is left in place", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove report socket: %w", err)
	}
	return nil
}

func ownerUID(info os.FileInfo) (int, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("inspect the owner of %s: unsupported metadata type %T", info.Name(), info.Sys())
	}
	return int(stat.Uid), nil
}
