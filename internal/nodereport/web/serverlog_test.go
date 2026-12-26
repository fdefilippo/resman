package web

import (
	"bytes"
	stdlog "log"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestServerErrorsLimitHandshakeLines(t *testing.T) {
	var journal bytes.Buffer
	now := time.Unix(1000, 0)
	log := stdlog.New(&serverErrors{log: slog.New(slog.NewTextHandler(&journal, nil)), now: func() time.Time { return now }}, "", 0)

	for range 1000 {
		log.Print("http: TLS handshake error from 192.0.2.7:1: EOF")
	}
	log.Print("http: Accept error: something else")
	log.Print("http: Accept error: something else")
	now = now.Add(handshakeLogInterval)
	log.Print("http: TLS handshake error from 192.0.2.7:2: EOF")

	lines := strings.Split(strings.TrimSpace(journal.String()), "\n")
	want := []string{"192.0.2.7:1: EOF\" omitted_since_last=0", "Accept error", "Accept error", "192.0.2.7:2: EOF\" omitted_since_last=999"}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(want), journal.String())
	}
	for i := range want {
		if !strings.Contains(lines[i], want[i]) {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}
