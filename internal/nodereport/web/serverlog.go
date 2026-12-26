package web

import (
	"bytes"
	"log/slog"
	"sync"
	"time"
)

// handshakeLogInterval is the time between two journal lines about failed handshakes.
const handshakeLogInterval = time.Minute

// serverErrors writes the messages of net/http to the journal. Anyone who can reach the
// port can cause a failed handshake with each connection, so it reports only one of them
// in each interval, with the number of the others.
type serverErrors struct {
	log *slog.Logger
	now func() time.Time

	mu      sync.Mutex
	next    time.Time
	omitted int
}

func (e *serverErrors) Write(line []byte) (int, error) {
	message := string(bytes.TrimSpace(line))
	if !bytes.HasPrefix(line, []byte("http: TLS handshake error")) {
		e.log.Warn(message)
	} else if omitted, due := e.handshakeLineDue(); due {
		e.log.Warn(message, "omitted_since_last", omitted)
	}
	return len(line), nil
}

// handshakeLineDue counts a failed handshake. If its line is due, it returns how many
// had none since the last line.
func (e *serverErrors) handshakeLineDue() (omitted int, due bool) {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if now.Before(e.next) {
		e.omitted++
		return 0, false
	}
	omitted = e.omitted
	e.next, e.omitted = now.Add(handshakeLogInterval), 0
	return omitted, true
}
