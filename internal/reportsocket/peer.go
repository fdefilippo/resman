package reportsocket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/user"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

// socketPeerUID returns the user that the kernel recorded when the peer connected.
func socketPeerUID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("access the report connection: %w", err)
	}
	var credentials *unix.Ucred
	var optionErr error
	if err := raw.Control(func(fd uintptr) {
		credentials, optionErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, fmt.Errorf("access the report connection: %w", err)
	}
	if optionErr != nil {
		return 0, fmt.Errorf("read the report peer credentials: %w", optionErr)
	}
	return int(credentials.Uid), nil
}

func systemUID(name string) (int, error) {
	account, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return 0, fmt.Errorf("user %s has the invalid UID %q", name, account.Uid)
	}
	return uid, nil
}

// authorize admits UID 0 and the service user. The name is resolved for every
// connection because the report package may be installed after the daemon starts.
func (s *Server) authorize(uid int) bool {
	if uid == 0 {
		return true
	}
	serviceUID, err := s.lookupUID(s.options.ServiceUser)
	if err != nil {
		// Any local user can connect, so an outage is logged once.
		if !s.serviceUserFailed.Swap(true) {
			s.options.Logger.Warn("Report service user cannot be resolved; the report socket admits only UID 0",
				"user", s.options.ServiceUser, "error", err)
		}
		return false
	}
	s.serviceUserFailed.Store(false)
	return uid == serviceUID
}

// peerListener identifies every peer and bounds the open connections. A
// connection above the bound waits in the kernel queue.
type peerListener struct {
	*net.UnixListener
	server *Server
	slots  chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newPeerListener(listener *net.UnixListener, server *Server) *peerListener {
	return &peerListener{
		UnixListener: listener,
		server:       server,
		slots:        make(chan struct{}, maxConnections),
		closed:       make(chan struct{}),
	}
}

func (l *peerListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.closed:
		return nil, net.ErrClosed
	}
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			<-l.slots
			return nil, err
		}
		uid, err := l.server.peerUID(conn)
		if err == nil {
			return &peerConn{Conn: conn, uid: uid, authorize: l.server.authorize, release: func() { <-l.slots }}, nil
		}
		l.server.options.Logger.Warn("Report connection refused", "error", errors.Join(err, conn.Close()))
	}
}

func (l *peerListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.UnixListener.Close()
}

// peerConn is authorized by its first read. That happens in the goroutine of the
// connection, so a slow name service does not delay other peers. net/http closes
// a connection that ends before a request without answering it.
type peerConn struct {
	net.Conn
	uid       int
	authorize func(int) bool
	check     sync.Once
	allowed   bool
	release   func()
	released  sync.Once
}

func (c *peerConn) Read(buffer []byte) (int, error) {
	c.check.Do(func() { c.allowed = c.authorize(c.uid) })
	if !c.allowed {
		return 0, io.EOF
	}
	return c.Conn.Read(buffer)
}

func (c *peerConn) Close() error {
	defer c.released.Do(c.release)
	return c.Conn.Close()
}

type peerUIDKey struct{}

func withPeerUID(ctx context.Context, conn net.Conn) context.Context {
	if peer, ok := conn.(*peerConn); ok {
		return context.WithValue(ctx, peerUIDKey{}, peer.uid)
	}
	return ctx
}

func peerIsRoot(ctx context.Context) bool {
	uid, ok := ctx.Value(peerUIDKey{}).(int)
	return ok && uid == 0
}
