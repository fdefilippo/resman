package reportapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	clientTimeout = 10 * time.Second
	// The daemon drops idle connections after 10 seconds; leaving first avoids
	// sending a request on a connection that is being closed.
	clientIdleTimeout = 5 * time.Second
)

var (
	// ErrUnreachable means that the daemon gave no complete answer: it is
	// stopped, its report socket is disabled, or it refused this process.
	ErrUnreachable = errors.New("the resman daemon is not reachable")
	// ErrProtocolMismatch means that the daemon speaks another protocol version.
	ErrProtocolMismatch = errors.New("the resman daemon speaks a different report protocol")
	// ErrHistoryDisabled means that the daemon keeps no metrics database.
	ErrHistoryDisabled = errors.New("the resman metrics history is disabled")
	// ErrHistoryUnavailable means that the metrics database could not answer.
	ErrHistoryUnavailable = errors.New("the resman metrics history is unavailable")
)

// Client reads the daemon's report socket. It is safe for concurrent use.
type Client struct {
	http *http.Client
}

// NewClient returns a client for the socket. It connects on first use.
func NewClient(socketPath string) *Client {
	return &Client{http: &http.Client{
		Timeout: clientTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socketPath)
			},
			DisableCompression: true,
			IdleConnTimeout:    clientIdleTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// AccessPolicy returns the allowed groups. The daemon answers UID 0 only.
func (c *Client) AccessPolicy(ctx context.Context) (AccessPolicy, error) {
	return get[AccessPolicy](ctx, c, PathAccessPolicy)
}

// Listener returns the HTTPS settings of the report service.
func (c *Client) Listener(ctx context.Context) (Listener, error) {
	return get[Listener](ctx, c, PathListener)
}

// Status returns the current state of the host.
func (c *Client) Status(ctx context.Context) (Status, error) {
	return get[Status](ctx, c, PathStatus)
}

// CurrentUsers returns the latest observation of every user, ordered by UID.
func (c *Client) CurrentUsers(ctx context.Context) ([]CurrentUser, error) {
	return get[[]CurrentUser](ctx, c, PathCurrentUsers)
}

func get[T any](ctx context.Context, c *Client, path string) (T, error) {
	var result, zero T
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://resman"+path, nil)
	if err != nil {
		return zero, fmt.Errorf("build report request %s: %w", path, err)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return zero, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = response.Body.Close() }()

	if version := response.Header.Get(ProtocolHeader); version != strconv.Itoa(ProtocolVersion) {
		return zero, fmt.Errorf("%w: daemon %q, this program %d", ErrProtocolMismatch, version, ProtocolVersion)
	}
	if response.StatusCode != http.StatusOK {
		return zero, fmt.Errorf("report request %s: the daemon answered %s", path, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil {
		return zero, fmt.Errorf("%w: read %s: %w", ErrUnreachable, path, err)
	}
	if len(body) > MaxResponseBytes {
		return zero, fmt.Errorf("report response %s exceeds %d bytes", path, MaxResponseBytes)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return zero, fmt.Errorf("decode report response %s: %w", path, err)
	}
	return result, nil
}
