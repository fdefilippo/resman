package web

import (
	"bytes"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// clientLogInterval is the time between two journal lines that a client can cause.
const clientLogInterval = time.Minute

// clientErrors are the beginnings of the messages of net/http about a failed TLS
// handshake and about data that is not valid HTTP/2.
var clientErrors = [][]byte{
	[]byte("http: TLS handshake error from "),
	[]byte("http2: server: error reading preface from client "),
	[]byte("http2: server connection error from "),
	[]byte("http2: received GOAWAY "),
	[]byte("timeout waiting for SETTINGS frames from "),
}

// serverErrors writes the messages of net/http to the journal. Anyone who can reach the
// port can cause one of clientErrors with each connection, so it reports only one of them
// in each interval, with the number of the others. It reports every other message.
type serverErrors struct {
	log *slog.Logger
	now func() time.Time

	mu      sync.Mutex
	next    time.Time
	omitted int
}

func (e *serverErrors) Write(line []byte) (int, error) {
	message := string(bytes.TrimSpace(line))
	if !slices.ContainsFunc(clientErrors, func(start []byte) bool { return bytes.HasPrefix(line, start) }) {
		e.log.Warn(message)
	} else if omitted, due := e.clientLineDue(); due {
		e.log.Warn(message, "omitted_since_last", omitted)
	}
	return len(line), nil
}

// clientLineDue counts an error that a client caused. If its line is due, it returns how
// many had none since the last line.
func (e *serverErrors) clientLineDue() (omitted int, due bool) {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if now.Before(e.next) {
		e.omitted++
		return 0, false
	}
	omitted = e.omitted
	e.next, e.omitted = now.Add(clientLogInterval), 0
	return omitted, true
}
