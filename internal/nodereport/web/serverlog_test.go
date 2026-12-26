package web

import (
	"bytes"
	stdlog "log"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestServerErrorsLimitLinesOfClients(t *testing.T) {
	var journal bytes.Buffer
	now := time.Unix(1000, 0)
	log := stdlog.New(&serverErrors{log: slog.New(slog.NewTextHandler(&journal, nil)), now: func() time.Time { return now }}, "", 0)

	for range 1000 {
		log.Print("http: TLS handshake error from 192.0.2.7:1: EOF")
	}
	// The same limit holds for what a client can cause after its handshake.
	for _, line := range []string{
		"http2: server connection error from 192.0.2.7:1: connection error: PROTOCOL_ERROR",
		"http2: server: error reading preface from client 192.0.2.7:1: bogus greeting \"x\"",
		"http2: received GOAWAY [FrameHeader GOAWAY len=8], starting graceful shutdown",
		"timeout waiting for SETTINGS frames from 192.0.2.7:1",
	} {
		log.Print(line)
	}
	log.Print("http: Accept error: something else")
	log.Print("http: Accept error: something else")
	log.Print("http2: panic serving 192.0.2.7:1: something else")
	now = now.Add(clientLogInterval)
	log.Print("http: TLS handshake error from 192.0.2.7:2: EOF")

	lines := strings.Split(strings.TrimSpace(journal.String()), "\n")
	want := []string{"192.0.2.7:1: EOF\" omitted_since_last=0", "Accept error", "Accept error", "panic serving", "192.0.2.7:2: EOF\" omitted_since_last=1003"}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(want), journal.String())
	}
	for i := range want {
		if !strings.Contains(lines[i], want[i]) {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}
