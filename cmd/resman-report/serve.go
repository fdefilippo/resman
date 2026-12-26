package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/fdefilippo/resman/internal/nodereport/authcheck"
	"github.com/fdefilippo/resman/internal/nodereport/session"
	"github.com/fdefilippo/resman/internal/nodereport/web"
	"github.com/fdefilippo/resman/internal/reportapi"
	"github.com/fdefilippo/resman/internal/tlsconfig"
)

// Exit statuses of serve, from sysexits.h. The service unit starts the program
// again after any failure except exitConfiguration.
const (
	exitFailure       = 1
	exitTemporary     = 75 // The daemon did not answer.
	exitConfiguration = 78 // The TLS certificate or key cannot be used.
)

const (
	readyState = "READY=1\nSTATUS=ResMan report is ready"
	// stopTimeout bounds the wait for requests in progress.
	stopTimeout = 10 * time.Second
	// maxConnections is enough for the few people who look at one host. A browser needs one
	// connection, because it uses HTTP/2. Further ones wait until others end.
	maxConnections = 16
)

// serve runs the HTTPS service until SIGTERM or SIGINT. The daemon supplies the
// listener settings. The certificate is read once: a new one needs a restart.
func serve(ctx context.Context, reportSocket, authSocket string, journal io.Writer, notify func(state string) error) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log := slog.New(slog.NewTextHandler(journal, nil))

	daemon := reportapi.NewClient(reportSocket)
	settings, err := daemon.Listener(ctx)
	if ctx.Err() != nil {
		log.Info("Report service stopped before it started")
		return 0
	}
	if err != nil {
		log.Error("Listener settings are not available. Check that resman runs and that REPORT_ALLOWED_GROUPS is set", "error", err)
		return exitTemporary
	}
	tlsConfig, err := tlsconfig.BuildServer(tlsconfig.ServerOptions{CertFile: settings.CertFile, KeyFile: settings.KeyFile, MinVersion: "1.2"})
	if err != nil {
		log.Error("The TLS certificate cannot be used", "error", err)
		return exitConfiguration
	}
	handler, err := web.NewHandler(web.Options{
		API:      daemon,
		Auth:     authcheck.NewClient(authSocket),
		Sessions: session.NewStore(time.Now),
		Throttle: session.NewThrottle(time.Now),
		Log:      log,
	})
	if err != nil {
		log.Error("The report service cannot be built", "error", err)
		return exitFailure
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port)))
	if err != nil {
		log.Error("The listener cannot be opened", "error", err)
		return exitFailure
	}
	listener = limitConnections(listener, maxConnections)
	server := web.NewServer(handler, tlsConfig, log)
	failed := make(chan error, 1)
	go func() { failed <- server.ServeTLS(listener, "", "") }()
	log.Info("Report service listening", "address", listener.Addr().String())
	if err := notify(readyState); err != nil {
		log.Error("Readiness was not reported", "error", err)
		_ = server.Close() // The process ends now.
		return exitFailure
	}

	select {
	case err := <-failed:
		log.Error("The report service failed", "error", err)
		return exitFailure
	case <-ctx.Done():
	}
	deadline, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := server.Shutdown(deadline); err != nil {
		log.Warn("Requests in progress were interrupted", "error", err)
		_ = server.Close()
	}
	log.Info("Report service stopped")
	return 0
}
