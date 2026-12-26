// Command resman-report is the optional read-only web report of one ResMan host.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
	"github.com/fdefilippo/resman/internal/sdnotify"
)

func main() {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "serve":
			os.Exit(serve(context.Background(), reportapi.SocketPath, authcheck.SocketPath, os.Stderr, sdnotify.Notify))
		case "authenticate":
			os.Exit(authenticate(os.Stdin, os.Stderr))
		}
	}
	_, _ = fmt.Fprintln(os.Stderr, "usage: resman-report serve | authenticate")
	os.Exit(2)
}

// authenticate answers one check for systemd, which passes the accepted
// connection as standard input. The answer goes there too, never to standard
// output, where a PAM module may print. A refusal is a successful answer.
func authenticate(connection io.ReadWriter, journal io.Writer) int {
	log := slog.New(slog.NewTextHandler(journal, nil))
	checker := authcheck.Checker{
		PAM:    authcheck.NewPAM(),
		Policy: reportapi.NewClient(reportapi.SocketPath).AccessPolicy,
		Groups: authcheck.NewGroupResolver(),
	}
	if err := authcheck.Serve(context.Background(), connection, connection, checker, log); err != nil {
		log.Error("Report access check failed", "error", err)
		return 1
	}
	return 0
}
