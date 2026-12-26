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
	reportUsageTimeout   = 30 * time.Second
	reportMaxConnections = 2
)

// ErrReportDeadline reports a query stopped by the reader's own deadline. Cancellation
// and deadlines of the caller keep their context errors instead.
var ErrReportDeadline = errors.New("report query exceeded its deadline")

var errReportReaderClosed = errors.New("report reader is closed")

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
	return &ReportReader{db: db, timeout: reportQueryTimeout, usageTimeout: reportUsageTimeout}, nil
}

func reportDSN(dbPath string) string {
	query := url.Values{}
	query.Set("mode", "ro")
	query.Set("_query_only", "true")
	query.Set("_busy_timeout", strconv.FormatInt(reportQueryTimeout.Milliseconds(), 10))
	query.Set("_loc", "UTC")
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath), RawQuery: query.Encode()}
	return dsn.String()
}

// checkReportSchema proves that the file is readable, because sql.Open connects lazily.
func checkReportSchema(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportQueryTimeout)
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
// compaction moves between two statements are neither lost nor counted twice. The
// timeout covers the wait for a connection as well as the statements.
func (r *ReportReader) snapshot(ctx context.Context, timeout time.Duration, read func(context.Context, rowQuerier) error) error {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, ErrReportDeadline)
	defer cancel()
	err := r.readSnapshot(ctx, read)
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(ctx), ErrReportDeadline) {
		return fmt.Errorf("%w of %s", ErrReportDeadline, timeout)
	}
	return err
}

func (r *ReportReader) readSnapshot(ctx context.Context, read func(context.Context, rowQuerier) error) (result error) {
	if r.memory != nil {
		leave, err := r.memory.dbGate.EnterContext(ctx)
		if err != nil {
			return fmt.Errorf("enter report query: %w", err)
		}
		defer leave()
	}
	if r.closed.Load() {
		return errReportReaderClosed
	}
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("wait for a report connection: %w", err)
	}
	defer func() { result = errors.Join(result, conn.Close()) }()
	// The transaction ignores cancellation, which each statement honours: database/sql
	// discards the connection of a cancelled transaction, and with it a memory database.
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return fmt.Errorf("begin report snapshot: %w", err)
	}
	defer func() { result = errors.Join(result, tx.Rollback()) }()
	return read(ctx, tx)
}
