package reportapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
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
	// ErrHistoryUnavailable means that the metrics database could not answer, or
	// not in time because of other requests.
	ErrHistoryUnavailable = errors.New("the resman metrics history is unavailable")
	// ErrHistoryTooLarge means that the request itself asks for too much. A
	// shorter period can succeed.
	ErrHistoryTooLarge = errors.New("the requested resman metrics history is too large")
)

// Client reads the daemon's report socket. It is safe for concurrent use.
type Client struct {
	http *http.Client
}

// NewClient returns a client for the socket. It connects on first use.
func NewClient(socketPath string) *Client {
	return &Client{http: &http.Client{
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
	return get[AccessPolicy](ctx, c, clientTimeout, PathAccessPolicy)
}

// Listener returns the HTTPS settings of the report service.
func (c *Client) Listener(ctx context.Context) (Listener, error) {
	return get[Listener](ctx, c, clientTimeout, PathListener)
}

// Status returns the current state of the host.
func (c *Client) Status(ctx context.Context) (Status, error) {
	return get[Status](ctx, c, clientTimeout, PathStatus)
}

// CurrentUsers returns the latest observation of every user, ordered by UID.
func (c *Client) CurrentUsers(ctx context.Context) ([]CurrentUser, error) {
	return get[[]CurrentUser](ctx, c, clientTimeout, PathCurrentUsers)
}

// Usage returns the use of every user recorded in a range.
func (c *Client) Usage(ctx context.Context, start, end time.Time) (Usage, error) {
	return getHistory[Usage](ctx, c, PathUsage, rangeParameters(start, end))
}

// UserSeries returns one metric over time for at most MaxSeriesUsers users.
func (c *Client) UserSeries(ctx context.Context, uids []int, metric SeriesMetric, start, end time.Time) (UserSeries, error) {
	parameters := rangeParameters(start, end)
	parameters.Set("metric", string(metric))
	for _, uid := range uids {
		parameters.Add("uid", strconv.Itoa(uid))
	}
	return getHistory[UserSeries](ctx, c, PathSeries, parameters)
}

// HostCPU returns the host CPU use over time.
func (c *Client) HostCPU(ctx context.Context, start, end time.Time) (HostCPU, error) {
	return getHistory[HostCPU](ctx, c, PathHostCPU, rangeParameters(start, end))
}

// Decisions returns the latest control cycles of a range, at most limit.
func (c *Client) Decisions(ctx context.Context, start, end time.Time, limit int) (Decisions, error) {
	parameters := rangeParameters(start, end)
	parameters.Set("limit", strconv.Itoa(limit))
	return getHistory[Decisions](ctx, c, PathDecisions, parameters)
}

// Processes returns the sampled processes that match a query.
func (c *Client) Processes(ctx context.Context, query ProcessQuery) (Processes, error) {
	parameters := url.Values{"limit": {strconv.Itoa(query.Limit)}}
	if query.UID != nil {
		parameters.Set("uid", strconv.Itoa(*query.UID))
	}
	if query.MinRuntime != 0 {
		parameters.Set("min_runtime", query.MinRuntime.String())
	}
	return getHistory[Processes](ctx, c, PathProcesses, parameters)
}

func rangeParameters(start, end time.Time) url.Values {
	return url.Values{
		"start": {start.UTC().Format(time.RFC3339Nano)},
		"end":   {end.UTC().Format(time.RFC3339Nano)},
	}
}

func getHistory[T any](ctx context.Context, c *Client, path string, parameters url.Values) (T, error) {
	return get[T](ctx, c, HistoryTimeout, path+"?"+parameters.Encode())
}

func get[T any](ctx context.Context, c *Client, timeout time.Duration, path string) (T, error) {
	var result, zero T
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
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
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusConflict:
		return zero, ErrHistoryDisabled
	case http.StatusServiceUnavailable:
		return zero, ErrHistoryUnavailable
	case http.StatusGatewayTimeout:
		return zero, ErrHistoryTooLarge
	default:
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
