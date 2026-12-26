// Command resman-report is the optional read-only web report of one ResMan host.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/reportapi"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "authenticate" {
		_, _ = fmt.Fprintln(os.Stderr, "usage: resman-report authenticate")
		os.Exit(2)
	}
	os.Exit(authenticate(os.Stdin, os.Stdout, os.Stderr))
}

// authenticate answers one check for systemd, which passes the accepted
// connection as standard input and output. A refusal is a successful answer.
func authenticate(in io.Reader, out, journal io.Writer) int {
	// Go ends a process that writes to a closed standard output; the failure
	// must be logged instead.
	signal.Ignore(syscall.SIGPIPE)
	log := slog.New(slog.NewTextHandler(journal, nil))
	checker := authcheck.Checker{
		PAM:    authcheck.NewPAM(),
		Policy: reportapi.NewClient(reportapi.SocketPath).AccessPolicy,
		Groups: authcheck.NewGroupResolver(),
	}
	if err := authcheck.Serve(context.Background(), in, out, checker, log); err != nil {
		log.Error("Report access check failed", "error", err)
		return 1
	}
	return 0
}
