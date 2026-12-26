package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"
)

const (
	reportQueryTimeout = 5 * time.Second
	// reportUsageTimeout applies to UserUsage on a file database, whose readers do not
	// block the writer. Its cost grows with the number of users and the range.
	reportUsageTimeout = 30 * time.Second
	// reportOpenTimeout bounds OpenReportReader, for which a configuration reload waits.
	// It is also the busy timeout of every connection, because SQLite does not notice a
	// cancelled context while it waits for a lock.
	reportOpenTimeout    = time.Second
	reportMaxConnections = 2
)

// ErrReportDeadline reports statements stopped by the reader's own deadline, so a shorter
// period can succeed. Cancellation and deadlines of the caller keep their context errors
// instead, here and in ErrReportBusy.
var ErrReportDeadline = errors.New("report query exceeded its deadline")

// ErrReportBusy reports a query that never began, because no connection became free in
// time. Another period would not have helped.
var ErrReportBusy = errors.New("report query waited too long for a connection")

var (
	errReportReaderClosed = errors.New("report reader is closed")
	// errReaderDeadline is the cause of every context deadline that the reader sets.
	errReaderDeadline = errors.New("report reader deadline")
)

// ReportReader answers bounded report queries without delaying persistence. It never
// creates, migrates or writes the database.
//
// A file database is read through a separate read-only connection pool, which WAL mode
// lets run beside the writer. An in-memory database exists only on the manager's
// connection, so its queries wait for the manager's operation gate instead.
type ReportReader struct {
	db                    *sql.DB
	memory                *DatabaseManager // nil for a file database
	timeout, usageTimeout time.Duration
	waitTimeout           time.Duration // File database only.
	closed                atomic.Bool
}

// rowQuerier is the reading half of sql.DB and sql.Tx.
type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// OpenReportReader opens the read-only view of the manager's database.
//
// The caller must close the reader before the manager. Closing the reader leaves the
// manager's connection untouched, but only a writable connection that closes last can
// checkpoint the WAL and remove its sidecar files.
func (m *DatabaseManager) OpenReportReader() (*ReportReader, error) {
	if m.dbPath == ":memory:" {
		return &ReportReader{db: m.db, memory: m, timeout: reportQueryTimeout, usageTimeout: reportQueryTimeout}, nil
	}
	db, err := sql.Open("sqlite3", reportDSN(m.dbPath))
	if err != nil {
		return nil, fmt.Errorf("open report database %s: %w", m.dbPath, err)
	}
	db.SetMaxOpenConns(reportMaxConnections)
	db.SetMaxIdleConns(reportMaxConnections)
	db.SetConnMaxLifetime(connectionMaxLifetime(m.dbPath))
	if err := checkReportSchema(db); err != nil {
		return nil, errors.Join(fmt.Errorf("open report database %s: %w", m.dbPath, err), db.Close())
	}
	return &ReportReader{db: db, timeout: reportQueryTimeout, usageTimeout: reportUsageTimeout, waitTimeout: reportQueryTimeout}, nil
}

func reportDSN(dbPath string) string {
	query := url.Values{}
	query.Set("mode", "ro")
	query.Set("_query_only", "true")
	query.Set("_busy_timeout", strconv.FormatInt(reportOpenTimeout.Milliseconds(), 10))
	query.Set("_loc", "UTC")
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath), RawQuery: query.Encode()}
	return dsn.String()
}

// checkReportSchema proves that the file is readable, because sql.Open connects lazily.
func checkReportSchema(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportOpenTimeout)
	defer cancel()
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version != metricsSchemaVersion {
		return fmt.Errorf("schema version is %d, want %d", version, metricsSchemaVersion)
	}
	return nil
}

// Close refuses further queries and closes the separate connections of a file database.
func (r *ReportReader) Close() error {
	r.closed.Store(true)
	if r.memory != nil {
		return nil
	}
	if err := r.db.Close(); err != nil {
		return fmt.Errorf("close report database: %w", err)
	}
	return nil
}

// snapshot runs read against one consistent state of the database, so that rows which
// compaction moves between two statements are neither lost nor counted twice.
//
// On a file database the timeout begins once a connection is held, and the wait for it
// has its own. An in-memory database has one timeout for both, because the statements
// hold back the writers that wait at the same gate.
func (r *ReportReader) snapshot(ctx context.Context, timeout time.Duration, read func(context.Context, rowQuerier) error) (result error) {
	waitTimeout := r.waitTimeout
	if r.memory != nil {
		waitTimeout = timeout
	}
	waiting, cancel := context.WithTimeoutCause(ctx, waitTimeout, errReaderDeadline)
	defer cancel()
	conn, release, err := r.acquire(waiting)
	if err != nil {
		return ownDeadline(waiting, err, ErrReportBusy)
	}
	defer func() { result = errors.Join(result, release()) }()

	querying := waiting
	if r.memory == nil {
		querying, cancel = context.WithTimeoutCause(ctx, timeout, errReaderDeadline)
		defer cancel()
	}
	return ownDeadline(querying, readSnapshot(querying, conn, read), ErrReportDeadline)
}

// ownDeadline replaces the context error of a deadline that the reader set.
func ownDeadline(ctx context.Context, err, own error) error {
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(ctx), errReaderDeadline) {
		return own
	}
	return err
}

// acquire waits for a connection. The caller must call release after using it.
func (r *ReportReader) acquire(ctx context.Context) (conn *sql.Conn, release func() error, err error) {
	leave := func() {}
	if r.memory != nil {
		if leave, err = r.memory.dbGate.EnterContext(ctx); err != nil {
			return nil, nil, fmt.Errorf("enter report query: %w", err)
		}
	}
	if r.closed.Load() {
		leave()
		return nil, nil, errReportReaderClosed
	}
	conn, err = r.db.Conn(ctx)
	if err != nil {
		leave()
		return nil, nil, fmt.Errorf("wait for a report connection: %w", err)
	}
	return conn, func() error {
		defer leave()
		return conn.Close()
	}, nil
}

func readSnapshot(ctx context.Context, conn *sql.Conn, read func(context.Context, rowQuerier) error) (result error) {
	// The transaction ignores cancellation, which each statement honours: database/sql
	// discards the connection of a cancelled transaction, and with it a memory database.
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return fmt.Errorf("begin report snapshot: %w", err)
	}
	defer func() { result = errors.Join(result, tx.Rollback()) }()
	return read(ctx, tx)
}
