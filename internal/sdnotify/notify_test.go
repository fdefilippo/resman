package sdnotify

import (
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNotify(t *testing.T) {
	const state = "READY=1\nSTATUS=test"
	directory := t.TempDir()
	socket := filepath.Join(directory, "notify.sock")
	listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	for _, tt := range []struct {
		name, socket, wantError string
		received                bool
	}{
		{name: "outside systemd"},
		{name: "relative socket", socket: "notify.sock", wantError: "absolute or abstract"},
		{name: "absent socket", socket: filepath.Join(directory, "absent"), wantError: "connect to systemd"},
		{name: "delivered", socket: socket, received: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("NOTIFY_SOCKET", tt.socket)
			err := Notify(state)
			if (err != nil) != (tt.wantError != "") || (err != nil && !strings.Contains(err.Error(), tt.wantError)) {
				t.Fatalf("error = %v, want %q", err, tt.wantError)
			}
			if !tt.received {
				return
			}
			if err := listener.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			buffer := make([]byte, 256)
			count, _, err := listener.ReadFromUnix(buffer)
			if err != nil || string(buffer[:count]) != state {
				t.Fatalf("received %q, %v", buffer[:count], err)
			}
		})
	}
}
