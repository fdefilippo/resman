package authcheck

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"regexp"
	"sync/atomic"
	"time"
)

// SocketPath is where systemd accepts connections for the authentication service.
const SocketPath = "/run/resman-report-auth.sock"

const (
	// maxLineBytes bounds a request and a response, the newline included.
	maxLineBytes = 4096
	// checkTimeout bounds one check. It is below RuntimeMaxSec of the service
	// unit (30 s), so the client gets an answer before systemd kills the process.
	checkTimeout = 25 * time.Second
	// clientTimeout leaves the service time to start and to answer.
	clientTimeout = 30 * time.Second
)

var (
	errOversized  = fmt.Errorf("the message exceeds %d bytes", maxLineBytes)
	errIncomplete = errors.New("the message is incomplete")
	errMalformed  = errors.New("the message is malformed")
)

// Serve answers the one check of a connection and logs its result. It returns an
// error only when the answer could not be written.
//
// A hanging PAM module or name service cannot be cancelled. When the time is up,
// Serve answers without it, and the caller must end the process.
func Serve(ctx context.Context, in io.Reader, out io.Writer, checker Checker, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	var known atomic.Bool
	request, response, reason := answer(ctx, in, checker, &known)
	user := request.Username
	if request.Operation != OperationRecheck && !known.Load() {
		user = LoggedName(user)
	}
	level := slog.LevelInfo
	switch response.Outcome {
	case OutcomeRefused:
		level = slog.LevelWarn
	case OutcomeUnavailable:
		level = slog.LevelError
	}
	log.Log(ctx, level, "Report access checked", "outcome", response.Outcome, "reason", reason,
		"operation", request.Operation, "user", user, "account", response.Username, "remote", request.RemoteAddress)

	line, err := encodeLine(response)
	if err != nil {
		return err
	}
	if _, err := out.Write(line); err != nil {
		return fmt.Errorf("answer the access check: %w", err)
	}
	return nil
}

func answer(ctx context.Context, in io.Reader, checker Checker, known *atomic.Bool) (Request, Response, string) {
	type received struct {
		request Request
		err     error
	}
	input, err := await(ctx, func() received {
		request, err := readRequest(in)
		return received{request, err}
	})
	if err == nil {
		err = input.err
	}
	switch {
	case errors.Is(err, errOversized), errors.Is(err, errIncomplete), errors.Is(err, errMalformed):
		return Request{}, Response{Outcome: OutcomeRefused}, err.Error()
	case err != nil:
		return Request{}, Response{Outcome: OutcomeUnavailable}, fmt.Sprintf("read the request: %v", err)
	}

	type result struct {
		response Response
		reason   string
	}
	checked, err := await(ctx, func() result {
		response, reason := checker.Check(ctx, input.request, known)
		return result{response, reason}
	})
	if err != nil {
		return input.request, Response{Outcome: OutcomeUnavailable}, fmt.Sprintf("the check did not finish: %v", err)
	}
	return input.request, checked.response, checked.reason
}

// await runs a call that may never return and stops waiting when ctx ends.
func await[T any](ctx context.Context, call func() T) (T, error) {
	done := make(chan T, 1)
	go func() { done <- call() }()
	select {
	case value := <-done:
		return value, nil
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func readRequest(in io.Reader) (Request, error) {
	line, err := readLine(in)
	if err != nil {
		return Request{}, err
	}
	var request Request
	if err := json.Unmarshal(line, &request); err != nil {
		// The decoder quotes its input, which holds the password.
		return Request{}, errMalformed
	}
	return request, nil
}

// readLine returns one line, valid until its reader is used again.
func readLine(in io.Reader) ([]byte, error) {
	line, err := bufio.NewReaderSize(in, maxLineBytes).ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, errOversized
	case errors.Is(err, io.EOF):
		return nil, errIncomplete
	}
	return line, err
}

func encodeLine(message any) ([]byte, error) {
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false) // Escapes would shorten the longest password.
	if err := encoder.Encode(message); err != nil {
		return nil, fmt.Errorf("encode an access check message: %w", err)
	}
	return line.Bytes(), nil
}

const unloggedName = "(not logged)"

// accountName is the common syntax of local accounts, with dots and a domain for
// directory ones. It leaves out capital letters and most symbols on purpose.
var accountName = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}\$?(@[a-z0-9.-]{1,64})?$`)

// LoggedName returns a typed name for a log. The name can be a password typed in
// the wrong field, so anything that does not look like an account is left out.
func LoggedName(typed string) string {
	if !accountName.MatchString(typed) {
		return unloggedName
	}
	return typed
}

// Checkable reports whether the service would check a request at all. It refuses
// others without asking PAM, for example with an empty or an oversized field.
func (r Request) Checkable() bool {
	line, err := encodeLine(r)
	return err == nil && len(line) <= maxLineBytes && invalidRequest(r) == ""
}

// Client asks the authentication service. It is safe for concurrent use.
type Client struct {
	socketPath string
}

// NewClient returns a client for the socket, normally SocketPath.
func NewClient(socketPath string) *Client {
	return &Client{socketPath: socketPath}
}

// Check runs one check. With an error the outcome is always unavailable.
func (c *Client) Check(ctx context.Context, request Request) (Response, error) {
	unavailable := Response{Outcome: OutcomeUnavailable}
	line, err := encodeLine(request)
	if err != nil {
		return unavailable, err
	}
	if len(line) > maxLineBytes {
		// The service would refuse it, but closing on unread input can lose the answer.
		return Response{Outcome: OutcomeRefused}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	response, err := c.exchange(ctx, line)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return unavailable, fmt.Errorf("ask the authentication service: %w", err)
	}
	return response, nil
}

func (c *Client) exchange(ctx context.Context, line []byte) (Response, error) {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if _, err := conn.Write(line); err != nil {
		return Response{}, err
	}
	answer, err := readLine(conn)
	if err != nil {
		return Response{}, err
	}
	var response Response
	if err := json.Unmarshal(answer, &response); err != nil {
		return Response{}, errMalformed
	}
	switch response.Outcome {
	case OutcomeAccepted:
		if response.Username == "" || response.Generation == "" {
			return Response{}, errMalformed
		}
	case OutcomeRefused, OutcomeUnavailable:
	default:
		return Response{}, errMalformed
	}
	return response, nil
}
