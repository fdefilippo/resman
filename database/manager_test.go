/*
 * Copyright (C) 2026 Francesco Defilippo
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program. If not, see <https://www.gnu.org/licenses/>.
 */
// database/manager_test.go
package database

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/ioweights"
)

func (m *DatabaseManager) writeUserMetricsForTest(record *UserMetricsRecord) error {
	if record.Timestamp.IsZero() {
		record.Timestamp = time.Now().UTC()
	}
	record.Timestamp = record.Timestamp.UTC()
	record.SampleEpochID = record.Timestamp.UnixNano()
	record.IntervalEnd = record.Timestamp
	if record.ConfiguredCPUClass == "" {
		record.ConfiguredCPUClass = "best_effort"
	}
	if record.CPUPointsLifecycleState == "" {
		record.CPUPointsLifecycleState = "eligible_inactive"
	}
	return m.WriteMetricsBatch(&SystemMetricsRecord{
		SampleEpochID:                               record.SampleEpochID,
		IntervalEnd:                                 record.Timestamp,
		Timestamp:                                   record.Timestamp,
		IODeviceWeightState:                         "disabled",
		IODeviceWeightMechanism:                     "none",
		IODeviceWeightProgrammedState:               "not_attempted",
		IODeviceWeightReadBackState:                 "not_attempted",
		IODeviceWeightAuthorityCoverage:             "unavailable",
		IODeviceWeightEffectQualificationProvenance: "none",
		IODeviceWeightValuesJSON:                    "[]",
		IODeviceWeightObservedDelivery:              "not_measured",
	}, []*UserMetricsRecord{record})
}

func (m *DatabaseManager) writeSystemMetricsForTest(record *SystemMetricsRecord) error {
	if record.Timestamp.IsZero() {
		record.Timestamp = time.Now().UTC()
	}
	record.Timestamp = record.Timestamp.UTC()
	record.SampleEpochID = record.Timestamp.UnixNano()
	record.IntervalEnd = record.Timestamp
	if record.IODeviceWeightState == "" {
		record.IODeviceWeightState = "disabled"
	}
	if record.IODeviceWeightObservedDelivery == "" {
		record.IODeviceWeightObservedDelivery = "not_measured"
	}
	if record.IODeviceWeightMechanism == "" {
		record.IODeviceWeightMechanism = "none"
	}
	if record.IODeviceWeightProgrammedState == "" {
		record.IODeviceWeightProgrammedState = "not_attempted"
	}
	if record.IODeviceWeightReadBackState == "" {
		record.IODeviceWeightReadBackState = "not_attempted"
	}
	if record.IODeviceWeightAuthorityCoverage == "" {
		record.IODeviceWeightAuthorityCoverage = "unavailable"
	}
	if record.IODeviceWeightEffectQualificationProvenance == "" {
		record.IODeviceWeightEffectQualificationProvenance = "none"
	}
	if record.IODeviceWeightValuesJSON == "" {
		record.IODeviceWeightValuesJSON = "[]"
	}
	return m.WriteMetricsBatch(record, nil)
}

func TestNewDatabaseManager(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Verify the health check.
	if err := manager.HealthCheck(); err != nil {
		t.Errorf("Health check failed: %v", err)
	}
}

func TestProcessOnlyHistoryStoresAbsentCgroupFieldsAsNull(t *testing.T) {
	manager, err := NewDatabaseManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := manager.writeUserMetricsForTest(&UserMetricsRecord{UID: 1002, Username: "service", CPUUsagePercent: 40, ProcessCount: 3, MemoryUsageBytes: 32 << 20}); err != nil {
		t.Fatal(err)
	}
	var processPresent, cgroupAbsent bool
	if err := manager.db.QueryRow(`SELECT cpu_usage_percent = 40 AND process_count = 3 AND memory_usage_bytes = 33554432,
		cgroup_path IS NULL AND cpu_quota IS NULL AND applied_cpu_weight IS NULL AND cpu_weight IS NULL
		AND leaf_cpu_usage_usec_delta IS NULL AND ram_cgroup_usage_bytes IS NULL AND memory_high_limit IS NULL
		FROM user_metrics WHERE uid = 1002`).Scan(&processPresent, &cgroupAbsent); err != nil {
		t.Fatal(err)
	}
	if !processPresent || !cgroupAbsent {
		t.Fatalf("process present=%v, cgroup absent=%v", processPresent, cgroupAbsent)
	}
}

func TestDatabasePathRemainsAvailableWhileWriteBlocks(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "metrics.db")
	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	started := make(chan struct{})
	release := make(chan struct{})
	manager.beforeOperation = func() {
		close(started)
		<-release
	}
	writeDone := make(chan error, 1)
	now := time.Now().UTC()
	go func() {
		writeDone <- manager.WriteMetricsBatch(&SystemMetricsRecord{
			SampleEpochID:                               now.UnixNano(),
			IntervalEnd:                                 now,
			Timestamp:                                   now,
			IODeviceWeightState:                         "disabled",
			IODeviceWeightMechanism:                     "none",
			IODeviceWeightProgrammedState:               "not_attempted",
			IODeviceWeightReadBackState:                 "not_attempted",
			IODeviceWeightAuthorityCoverage:             "unavailable",
			IODeviceWeightValuesJSON:                    "[]",
			IODeviceWeightObservedDelivery:              "not_measured",
			IODeviceWeightEffectQualificationProvenance: "none",
		}, nil)
	}()
	<-started

	pathDone := make(chan string, 1)
	go func() { pathDone <- manager.Path() }()
	select {
	case got := <-pathDone:
		if got != dbPath {
			t.Fatalf("Path() = %q, want %q", got, dbPath)
		}
	case <-time.After(time.Second):
		close(release)
		<-writeDone
		t.Fatal("Path() blocked behind database I/O")
	}
	close(release)
	if err := <-writeDone; err != nil {
		t.Fatalf("WriteMetricsBatch() error: %v", err)
	}
}

func TestNewDatabaseManagerUsesIncrementalAutoVacuum(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	var mode int
	if err := manager.db.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
		t.Fatalf("failed to read auto_vacuum mode: %v", err)
	}
	if mode != 2 {
		t.Fatalf("auto_vacuum mode = %d, want 2 (INCREMENTAL)", mode)
	}
}

func TestNewDatabaseManagerMigratesLegacyAutoVacuumDatabase(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "legacy.db")
	legacyDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open() error: %v", err)
	}
	if _, err := legacyDB.Exec(`
		CREATE TABLE legacy_data (
			id INTEGER PRIMARY KEY,
			value TEXT NOT NULL
		);
		INSERT INTO legacy_data(value) VALUES ('preserved');
	`); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("failed to create legacy database: %v", err)
	}
	var legacyMode int
	if err := legacyDB.QueryRow("PRAGMA auto_vacuum").Scan(&legacyMode); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("failed to read legacy auto_vacuum mode: %v", err)
	}
	if legacyMode != 0 {
		_ = legacyDB.Close()
		t.Fatalf("legacy auto_vacuum mode = %d, want 0 (NONE)", legacyMode)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("failed to close legacy database: %v", err)
	}
	if err := os.Chmod(dbPath, 0600); err != nil {
		t.Fatalf("os.Chmod(%s) error = %v", dbPath, err)
	}

	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("NewDatabaseManager() migration error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	var mode int
	if err := manager.db.QueryRow("PRAGMA auto_vacuum").Scan(&mode); err != nil {
		t.Fatalf("failed to read migrated auto_vacuum mode: %v", err)
	}
	if mode != 2 {
		t.Fatalf("migrated auto_vacuum mode = %d, want 2 (INCREMENTAL)", mode)
	}

	var value string
	if err := manager.db.QueryRow("SELECT value FROM legacy_data WHERE id = 1").Scan(&value); err != nil {
		t.Fatalf("failed to read data after auto-vacuum migration: %v", err)
	}
	if value != "preserved" {
		t.Fatalf("legacy value after migration = %q, want preserved", value)
	}
}

func TestNewDatabaseManagerRejectsAmbiguousLegacyMetricsSchema(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "legacy-metrics.db")
	legacyDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open() error: %v", err)
	}
	if _, err := legacyDB.Exec(`
		CREATE TABLE user_metrics (
			id INTEGER PRIMARY KEY,
			uid INTEGER NOT NULL,
			username TEXT NOT NULL,
			is_limited BOOLEAN DEFAULT FALSE
		);
		INSERT INTO user_metrics(uid, username, is_limited) VALUES (1000, 'ambiguous', 1);
	`); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("failed to create legacy metrics database: %v", err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("legacy database close error: %v", err)
	}
	if err := os.Chmod(dbPath, 0600); err != nil {
		t.Fatalf("os.Chmod(%s) error = %v", dbPath, err)
	}

	manager, err := NewDatabaseManager(dbPath)
	if manager != nil {
		_ = manager.Close()
		t.Fatal("NewDatabaseManager() returned a manager for an incompatible schema")
	}
	if err == nil {
		t.Fatal("NewDatabaseManager() accepted an ambiguous legacy schema")
	}
	for _, fragment := range []string{dbPath, "legacy unversioned schema", "delete or move", "schema version 12"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("NewDatabaseManager() error = %q, want fragment %q", err, fragment)
		}
	}

	legacyDB, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("reopen legacy database error: %v", err)
	}
	defer func() { _ = legacyDB.Close() }()
	var username string
	var limited bool
	if err := legacyDB.QueryRow("SELECT username, is_limited FROM user_metrics WHERE uid = 1000").Scan(&username, &limited); err != nil {
		t.Fatalf("legacy row was not preserved: %v", err)
	}
	if username != "ambiguous" || !limited {
		t.Fatalf("legacy row changed after rejection: username=%q is_limited=%t", username, limited)
	}
}

func TestNewDatabaseManagerRejectsVersionsOlderThanMigrationFloor(t *testing.T) {
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		t.Run(fmt.Sprintf("schema version %d", version), func(t *testing.T) {
			dbPath := privateTestDatabasePath(t, fmt.Sprintf("version-%d.db", version))
			legacyDB, err := sql.Open("sqlite3", dbPath)
			if err != nil {
				t.Fatalf("sql.Open() error: %v", err)
			}
			if _, err := legacyDB.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
				_ = legacyDB.Close()
				t.Fatalf("set schema version %d: %v", version, err)
			}
			if err := legacyDB.Close(); err != nil {
				t.Fatalf("legacy database close error: %v", err)
			}
			if err := os.Chmod(dbPath, 0600); err != nil {
				t.Fatalf("os.Chmod(%s) error = %v", dbPath, err)
			}

			manager, err := NewDatabaseManager(dbPath)
			if manager != nil {
				_ = manager.Close()
				t.Fatalf("NewDatabaseManager() returned a manager for schema version %d", version)
			}
			if err == nil {
				t.Fatalf("NewDatabaseManager() migrated schema version %d", version)
			}
			for _, fragment := range []string{dbPath, fmt.Sprintf("schema version %d", version), "delete or move", "schema version 12"} {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("NewDatabaseManager() error = %q, want fragment %q", err, fragment)
				}
			}
		})
	}
}

func TestNewDatabaseManagerMigratesSchema7To12(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "schema-7.db")
	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("create schema 10 fixture: %v", err)
	}
	now := time.Now().UTC()
	if err := manager.writeSystemMetricsForTest(&SystemMetricsRecord{Timestamp: now.Add(-time.Second), TotalCores: 4}); err != nil {
		_ = manager.Close()
		t.Fatalf("write pre-migration row: %v", err)
	}
	if err := manager.writeSystemMetricsForTest(&SystemMetricsRecord{Timestamp: now, TotalCores: 8}); err != nil {
		_ = manager.Close()
		t.Fatalf("write second pre-migration row: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close schema 10 fixture: %v", err)
	}

	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open schema fixture: %v", err)
	}
	for _, column := range []string{
		"io_device_weight_state", "io_device_weight_reason", "io_device_weight_selector",
		"io_device_weight_mechanism",
		"io_device_weight_classification_attempts", "io_device_weight_probe_attempts",
		"io_device_weight_programmed", "io_device_weight_programmed_state", "io_device_weight_read_back", "io_device_weight_read_back_state",
		"io_device_weight_functionally_accepted", "io_device_weight_effect_qualified",
		"io_device_weight_effect_qualification_provenance",
		"io_device_weight_authority_coverage", "io_device_weight_complete_users", "io_device_weight_partial_users", "io_device_weight_unavailable_users",
		"io_device_weight_sibling_slices", "io_device_weight_total_points", "io_device_weight_requested_at", "io_device_weight_next_retry_at",
		"io_device_weight_values_json", "io_device_weight_observed_delivery",
	} {
		if _, err := raw.Exec("ALTER TABLE system_metrics DROP COLUMN " + column); err != nil {
			_ = raw.Close()
			t.Fatalf("construct schema 7 fixture by dropping %s: %v", column, err)
		}
	}
	if _, err := raw.Exec("DROP TABLE IF EXISTS metric_rollups; DROP TABLE IF EXISTS process_activity; DROP TABLE IF EXISTS control_history; PRAGMA user_version = 7"); err != nil {
		_ = raw.Close()
		t.Fatalf("mark schema 7 fixture: %v", err)
	}
	var schemaSQL string
	if err := raw.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'system_metrics'").Scan(&schemaSQL); err != nil {
		_ = raw.Close()
		t.Fatalf("read schema 7 fixture definition: %v", err)
	}
	for _, fragment := range []string{"PRIMARY KEY AUTOINCREMENT", "DEFAULT CURRENT_TIMESTAMP", "NOT NULL"} {
		if !strings.Contains(schemaSQL, fragment) {
			_ = raw.Close()
			t.Fatalf("schema 7 fixture lost %q: %s", fragment, schemaSQL)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close schema 7 fixture: %v", err)
	}

	manager, err = NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("migrate schema 7 fixture: %v", err)
	}
	defer func() { _ = manager.Close() }()
	var version int
	if err := manager.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read migrated schema version: %v", err)
	}
	if version != 12 {
		t.Fatalf("migrated schema version = %d, want 12", version)
	}
	rows, err := manager.db.Query("SELECT io_device_weight_state, io_device_weight_observed_delivery, io_device_weight_effect_qualification_provenance, total_cores FROM system_metrics ORDER BY timestamp")
	if err != nil {
		t.Fatalf("read migrated history: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var cores []int
	for rows.Next() {
		var state, delivery, provenance string
		var totalCores int
		if err := rows.Scan(&state, &delivery, &provenance, &totalCores); err != nil {
			t.Fatal(err)
		}
		if state != "disabled" || delivery != "not_measured" || provenance != "none" {
			t.Fatalf("migrated historical semantics = state %q delivery %q provenance %q", state, delivery, provenance)
		}
		cores = append(cores, totalCores)
	}
	if fmt.Sprint(cores) != "[4 8]" {
		t.Fatalf("migrated historical rows = %v, want [4 8]", cores)
	}
	if err := manager.db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'system_metrics'").Scan(&schemaSQL); err != nil {
		t.Fatalf("read migrated schema definition: %v", err)
	}
	if !strings.Contains(schemaSQL, string(ioweights.EffectQualificationOL9RHCK20260915)) {
		t.Fatalf("migrated schema does not admit retained qualification provenance: %s", schemaSQL)
	}
}

func makeDevelopmentSchema9Fixture(t *testing.T, dbPath string, addUnexpectedColumn bool) {
	t.Helper()
	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	rollback := func() { _ = tx.Rollback() }
	currentConstraint := "CHECK (io_device_weight_effect_qualification_provenance IN ('none', 'resman-nq6.40.5-ol9-rhck-20260915'))"
	legacyConstraint := "CHECK (io_device_weight_effect_qualification_provenance IN ('none'))"
	legacyTable := strings.Replace(systemMetricsTableStatement("system_metrics", false), currentConstraint, legacyConstraint, 1)
	if legacyTable == systemMetricsTableStatement("system_metrics", false) {
		rollback()
		t.Fatal("schema-9 fixture did not narrow the qualification provenance CHECK")
	}
	for _, statement := range []string{
		"DROP INDEX idx_system_metrics_timestamp",
		"ALTER TABLE system_metrics RENAME TO system_metrics_schema10",
		legacyTable,
		"INSERT INTO system_metrics SELECT * FROM system_metrics_schema10",
		"DROP TABLE system_metrics_schema10",
		"CREATE INDEX idx_system_metrics_timestamp ON system_metrics(timestamp)",
	} {
		if _, err := tx.Exec(statement); err != nil {
			rollback()
			t.Fatalf("construct development schema-9 fixture: %v", err)
		}
	}
	if addUnexpectedColumn {
		if _, err := tx.Exec("ALTER TABLE system_metrics ADD COLUMN unexpected_schema9_column TEXT"); err != nil {
			rollback()
			t.Fatalf("add malformed schema-9 column: %v", err)
		}
	}
	if _, err := tx.Exec("DROP TABLE IF EXISTS metric_rollups; DROP TABLE IF EXISTS process_activity; DROP TABLE control_history; PRAGMA user_version = 9"); err != nil {
		rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestNewDatabaseManagerMigratesDevelopmentSchema9To12(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "schema-9.db")
	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, cores := range []int{4, 6, 8, 10} {
		if err := manager.writeSystemMetricsForTest(&SystemMetricsRecord{Timestamp: now.Add(time.Duration(index) * time.Second), TotalCores: cores}); err != nil {
			_ = manager.Close()
			t.Fatalf("write schema-9 fixture row: %v", err)
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	makeDevelopmentSchema9Fixture(t, dbPath, false)

	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("DELETE FROM system_metrics WHERE id IN (2, 4)"); err != nil {
		_ = raw.Close()
		t.Fatalf("create non-contiguous schema-9 history: %v", err)
	}
	var oldSequence int
	if err := raw.QueryRow("SELECT seq FROM sqlite_sequence WHERE name = 'system_metrics'").Scan(&oldSequence); err != nil {
		_ = raw.Close()
		t.Fatalf("read schema-9 AUTOINCREMENT sequence: %v", err)
	}
	if oldSequence != 4 {
		_ = raw.Close()
		t.Fatalf("schema-9 AUTOINCREMENT sequence = %d, want 4", oldSequence)
	}
	if _, err := raw.Exec("UPDATE system_metrics SET io_device_weight_effect_qualification_provenance = ?", string(ioweights.EffectQualificationOL9RHCK20260915)); err == nil {
		_ = raw.Close()
		t.Fatal("development schema 9 accepted the retained provenance before migration")
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	manager, err = NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("migrate development schema 9: %v", err)
	}
	defer func() { _ = manager.Close() }()
	var version int
	if err := manager.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 12 {
		t.Fatalf("migrated schema version = %d, want 12", version)
	}
	rows, err := manager.db.Query("SELECT id, total_cores, io_device_weight_effect_qualification_provenance FROM system_metrics ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	var ids, cores []int
	for rows.Next() {
		var id, totalCores int
		var provenance string
		if err := rows.Scan(&id, &totalCores, &provenance); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		if provenance != string(ioweights.EffectQualificationNone) {
			_ = rows.Close()
			t.Fatalf("historical provenance = %q", provenance)
		}
		ids = append(ids, id)
		cores = append(cores, totalCores)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids) != "[1 3]" || fmt.Sprint(cores) != "[4 8]" {
		t.Fatalf("migrated rows ids=%v cores=%v", ids, cores)
	}
	var indexSQL string
	if err := manager.db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_system_metrics_timestamp' AND tbl_name = 'system_metrics'").Scan(&indexSQL); err != nil {
		t.Fatalf("read migrated timestamp index: %v", err)
	}
	if !strings.Contains(indexSQL, "ON system_metrics(timestamp)") {
		t.Fatalf("migrated timestamp index = %q", indexSQL)
	}
	var migratedSequence int
	if err := manager.db.QueryRow("SELECT seq FROM sqlite_sequence WHERE name = 'system_metrics'").Scan(&migratedSequence); err != nil {
		t.Fatalf("read migrated AUTOINCREMENT sequence: %v", err)
	}
	if migratedSequence != oldSequence {
		t.Fatalf("migrated AUTOINCREMENT sequence = %d, want %d", migratedSequence, oldSequence)
	}
	qualified := &SystemMetricsRecord{
		Timestamp: now.Add(4 * time.Second), TotalCores: 16,
		IODeviceWeightState: "functionally_accepted", IODeviceWeightMechanism: "bfq",
		IODeviceWeightProgrammed: true, IODeviceWeightProgrammedState: "confirmed",
		IODeviceWeightReadBack: true, IODeviceWeightReadBackState: "confirmed",
		IODeviceWeightFunctionallyAccepted: true, IODeviceWeightEffectQualified: true,
		IODeviceWeightEffectQualificationProvenance: string(ioweights.EffectQualificationOL9RHCK20260915),
		IODeviceWeightAuthorityCoverage:             "complete",
		IODeviceWeightValuesJSON:                    "[]",
		IODeviceWeightObservedDelivery:              "not_measured",
	}
	if err := manager.writeSystemMetricsForTest(qualified); err != nil {
		t.Fatalf("write retained provenance after schema-10 migration: %v", err)
	}
	var nextID int
	if err := manager.db.QueryRow("SELECT id FROM system_metrics WHERE total_cores = 16").Scan(&nextID); err != nil {
		t.Fatal(err)
	}
	if nextID != 5 {
		t.Fatalf("post-migration AUTOINCREMENT id = %d, want 5", nextID)
	}
}

func TestSchema9To10MigrationRollsBackMalformedTable(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "broken-schema-9.db")
	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.writeSystemMetricsForTest(&SystemMetricsRecord{TotalCores: 4}); err != nil {
		_ = manager.Close()
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	makeDevelopmentSchema9Fixture(t, dbPath, true)

	manager, err = NewDatabaseManager(dbPath)
	if manager != nil {
		_ = manager.Close()
		t.Fatal("malformed schema 9 unexpectedly migrated")
	}
	if err == nil || !strings.Contains(err.Error(), "schema 9 to 10") {
		t.Fatalf("migration error = %v, want schema 9 to 10 context", err)
	}
	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var version, rows, replacementTables int
	if err := raw.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow("SELECT COUNT(*) FROM system_metrics").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'system_metrics_schema10'").Scan(&replacementTables); err != nil {
		t.Fatal(err)
	}
	if version != 9 || rows != 1 || replacementTables != 0 {
		t.Fatalf("failed migration state: version=%d rows=%d replacement_tables=%d", version, rows, replacementTables)
	}
}

func TestSchema7MigrationRollsBackWhenMetricsTableIsMissing(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "broken-schema-7.db")
	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("DROP TABLE IF EXISTS metric_rollups; DROP TABLE IF EXISTS process_activity; DROP TABLE IF EXISTS control_history; PRAGMA user_version = 7"); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dbPath, 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewDatabaseManager(dbPath)
	if manager != nil {
		_ = manager.Close()
		t.Fatal("broken schema 7 unexpectedly migrated")
	}
	if err == nil || !strings.Contains(err.Error(), "schema 7 to 8") {
		t.Fatalf("migration error = %v, want typed migration context", err)
	}
	raw, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var version int
	if err := raw.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 7 {
		t.Fatalf("failed migration changed schema version to %d", version)
	}
}

func TestNewDatabaseManagerUsesWALAndBusyTimeout(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	var journalMode string
	if err := manager.db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("failed to read journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var busyTimeout int
	if err := manager.db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("failed to read busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busyTimeout)
	}
}

func TestNewDatabaseManagerCreatesRestrictiveStateDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatalf("os.Chmod(%s) error = %v", root, err)
	}
	dir := filepath.Join(root, "nested", "resman")
	manager, err := NewDatabaseManager(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("DatabaseManager.Close() error: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("os.Stat(%s) error: %v", dir, err)
	}
	if got := info.Mode().Perm(); got != 0700 {
		t.Fatalf("state directory mode = %04o, want 0700", got)
	}
}

func TestWriteAndReadUserMetrics(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Write metrics.
	now := time.Now()
	record := &UserMetricsRecord{
		UID:               1000,
		Username:          "testuser",
		CPUUsagePercent:   45.5,
		MemoryUsageBytes:  524288000,
		ProcessCount:      15,
		CgroupPath:        "/sys/fs/cgroup/user.slice/user-1000.slice",
		CPUQuota:          "50000 100000",
		EligibleForCPU:    true,
		EligibleForRAM:    false,
		EligibleForIO:     true,
		CPULimitRequested: true,
		CPULimitActive:    false,
		RAMLimitRequested: true,
		RAMLimitActive:    true,
		IOLimitRequested:  true,
		IOLimitActive:     false,
		Timestamp:         now,
	}

	err = manager.writeUserMetricsForTest(record)
	if err != nil {
		t.Errorf("Failed to write user metrics: %v", err)
	}

	// Read metrics.
	startTime := now.Add(-1 * time.Hour)
	endTime := now.Add(1 * time.Hour)
	records, err := manager.GetUserHistory(1000, startTime, endTime, 100)
	if err != nil {
		t.Errorf("Failed to read user history: %v", err)
	}

	if len(records) != 1 {
		t.Errorf("Expected 1 record, got %d", len(records))
	}

	if records[0].CPUUsagePercent != 45.5 {
		t.Errorf("Expected CPU usage 45.5, got %f", records[0].CPUUsagePercent)
	}
	if !records[0].EligibleForCPU || records[0].EligibleForRAM || !records[0].EligibleForIO {
		t.Errorf("eligibility state was not preserved: %+v", records[0])
	}
	if !records[0].CPULimitRequested || records[0].CPULimitActive ||
		!records[0].RAMLimitRequested || !records[0].RAMLimitActive ||
		!records[0].IOLimitRequested || records[0].IOLimitActive {
		t.Errorf("intent/observed state was not preserved: %+v", records[0])
	}
}

func TestWriteAndReadSystemMetrics(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Write system metrics.
	now := time.Now()
	requestedAt := now.Add(-time.Minute)
	nextRetryAt := now.Add(time.Minute)
	record := &SystemMetricsRecord{
		IODeviceWeightState:                         "functionally_accepted",
		IODeviceWeightReason:                        "",
		IODeviceWeightSelector:                      "8:0",
		IODeviceWeightMechanism:                     "bfq",
		IODeviceWeightClassificationAttempts:        5,
		IODeviceWeightProbeAttempts:                 2,
		IODeviceWeightProgrammed:                    true,
		IODeviceWeightProgrammedState:               "confirmed",
		IODeviceWeightReadBack:                      true,
		IODeviceWeightReadBackState:                 "confirmed",
		IODeviceWeightFunctionallyAccepted:          true,
		IODeviceWeightEffectQualified:               false,
		IODeviceWeightEffectQualificationProvenance: "none",
		IODeviceWeightAuthorityCoverage:             "partial",
		IODeviceWeightCompleteUsers:                 2,
		IODeviceWeightPartialUsers:                  1,
		IODeviceWeightSiblingSlices:                 3,
		IODeviceWeightTotalPoints:                   900,
		IODeviceWeightRequestedAt:                   &requestedAt,
		IODeviceWeightNextRetryAt:                   &nextRetryAt,
		IODeviceWeightValuesJSON:                    "[{\"uid\":1000,\"requested_value\":700}]",
		IODeviceWeightObservedDelivery:              "not_measured",
		TotalCPUUsagePercent:                        75.2,
		TotalCores:                                  4,
		SystemLoad:                                  2.5,
		CPULimitsActive:                             true,
		ResourceLimitsActive:                        true,
		AnyLimitsActive:                             true,
		CPUActivelyLimitedUsersCount:                2,
		ActivelyLimitedUsersCount:                   3,
		Timestamp:                                   now,
	}

	err = manager.writeSystemMetricsForTest(record)
	if err != nil {
		t.Errorf("Failed to write system metrics: %v", err)
	}

	// Read metrics.
	startTime := now.Add(-1 * time.Hour)
	endTime := now.Add(1 * time.Hour)
	records, err := manager.GetSystemHistory(startTime, endTime, 100)
	if err != nil {
		t.Errorf("Failed to read system history: %v", err)
	}

	if len(records) != 1 {
		t.Errorf("Expected 1 record, got %d", len(records))
	}

	if records[0].TotalCores != 4 {
		t.Errorf("Expected 4 cores, got %d", records[0].TotalCores)
	}
	if !records[0].CPULimitsActive || !records[0].ResourceLimitsActive || !records[0].AnyLimitsActive {
		t.Errorf("system enforcement state = %+v, want all active", records[0])
	}
	if records[0].CPUActivelyLimitedUsersCount != 2 || records[0].ActivelyLimitedUsersCount != 3 {
		t.Errorf("system enforcement counts = CPU %d, any %d; want 2, 3", records[0].CPUActivelyLimitedUsersCount, records[0].ActivelyLimitedUsersCount)
	}
	if records[0].IODeviceWeightState != "functionally_accepted" || records[0].IODeviceWeightSelector != "8:0" ||
		records[0].IODeviceWeightClassificationAttempts != 5 || records[0].IODeviceWeightProbeAttempts != 2 ||
		!records[0].IODeviceWeightProgrammed || !records[0].IODeviceWeightReadBack ||
		!records[0].IODeviceWeightFunctionallyAccepted || records[0].IODeviceWeightEffectQualified ||
		records[0].IODeviceWeightEffectQualificationProvenance != "none" ||
		records[0].IODeviceWeightMechanism != "bfq" || records[0].IODeviceWeightProgrammedState != "confirmed" ||
		records[0].IODeviceWeightAuthorityCoverage != "partial" || records[0].IODeviceWeightCompleteUsers != 2 ||
		records[0].IODeviceWeightPartialUsers != 1 || records[0].IODeviceWeightSiblingSlices != 3 ||
		records[0].IODeviceWeightTotalPoints != 900 || records[0].IODeviceWeightRequestedAt == nil ||
		records[0].IODeviceWeightNextRetryAt == nil || records[0].IODeviceWeightValuesJSON != record.IODeviceWeightValuesJSON ||
		records[0].IODeviceWeightObservedDelivery != "not_measured" {
		t.Errorf("weighted-I/O state was not preserved: %+v", records[0])
	}
}

func TestWriteMetricsBatchRollsBackWholeCycle(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	if _, err := manager.db.Exec(`
		CREATE TRIGGER reject_uid_1001
		BEFORE INSERT ON user_metrics
		WHEN NEW.uid = 1001
		BEGIN
			SELECT RAISE(ABORT, 'rejected test UID');
		END;
	`); err != nil {
		t.Fatalf("failed to create rejection trigger: %v", err)
	}

	now := time.Now()
	err = manager.WriteMetricsBatch(
		&SystemMetricsRecord{SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now, TotalCores: 4,
			IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none", IODeviceWeightProgrammedState: "not_attempted",
			IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
			IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured", IODeviceWeightEffectQualificationProvenance: "none"},
		[]*UserMetricsRecord{
			{SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now, UID: 1000, Username: "accepted", ProcessCount: 1, ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive"},
			{SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now, UID: 1001, Username: "rejected", ProcessCount: 1, ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive"},
		},
	)
	if err == nil {
		t.Fatal("WriteMetricsBatch() expected an error")
	}

	for _, table := range []string{"system_metrics", "user_metrics"} {
		var count int
		if err := manager.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatalf("failed to count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s rows after rollback = %d, want 0", table, count)
		}
	}
}

func TestCPUPointsMetricsBatchRoundTripsTypedAllocationAndAccounting(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	start := time.Date(2026, 9, 1, 5, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Second)
	epoch := end.UnixNano()
	u64 := func(value uint64) *uint64 { return &value }
	text := func(value string) *string { return &value }
	boolean := func(value bool) *bool { return &value }
	system := &SystemMetricsRecord{
		SampleEpochID: epoch, IntervalStart: &start, IntervalEnd: end, Timestamp: end,
		IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none", IODeviceWeightProgrammedState: "not_attempted",
		IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
		IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured", IODeviceWeightEffectQualificationProvenance: "none",
		TotalCPUUsagePercent: 82, TotalCores: 4, SystemLoad: 3.5,
		CPULimitsActive: true, AnyLimitsActive: true, CPUActivelyLimitedUsersCount: 2, ActivelyLimitedUsersCount: 2,
		NominalParentPoolPoints: 900, CPUCapacityAvailable: true, OnlineCPUs: u64(4),
		ProgrammedParentQuotaUsec: u64(360000), ProgrammedParentPeriodUsec: u64(100000),
		AppliedGuaranteePoints: 300, ProgrammedGuaranteeWeight: 300, ConfiguredBestEffortPoints: 100,
		ParentCPUQuota: text("360000 100000"), ProgrammedSiblingWeightSum: u64(300), ProgrammedBestEffortWeight: u64(100),
		ParentCPUUsageUsecDelta: u64(900000), ObservedSiblingWeightSum: u64(700000),
		ConfiguredRootPoints: u64(200000), ParentCPUPeriodsDelta: u64(300),
		ParentCPUThrottledPeriodsDelta: u64(190), ParentCPUThrottledUsecDelta: u64(4590000),
	}
	users := []*UserMetricsRecord{
		{
			SampleEpochID: epoch, IntervalStart: &start, IntervalEnd: end, Timestamp: end,
			UID: 1000, Username: "alice", CPUUsagePercent: 40, MemoryUsageBytes: 96 << 20, ProcessCount: 3,
			ConfiguredGuaranteePoints: u64(300), ConfiguredCPUClass: "guaranteed", CPUPointsLifecycleState: "applied",
			AppliedCPUClass: text("guaranteed"), AppliedCPUWeight: u64(300), CgroupPath: "/limited/guaranteed/user_1000",
			CPUQuota: "max 100000", CPUWeight: u64(300), LeafCPUUsageUsecDelta: u64(290000),
			EnforceableProcessCount: 2,
			RAMCgroupUsageBytes:     u64(8 << 20), RAMCoverage: text("partial"), RAMCoverageIncompleteProcessCount: 1,
			RAMSwapDisabled: boolean(true), MemoryHighLimit: text("16M"), MemoryMaxLimit: text("48M"), MemorySwapMax: text("0"),
			MemoryHighEventsDelta: u64(153), MemoryMaxEventsDelta: u64(0), MemoryOOMEventsDelta: u64(0),
			MemoryOOMKillEventsDelta: u64(0), EligibleForCPU: true, EligibleForRAM: true,
			CPULimitRequested: true, CPULimitActive: true, RAMLimitRequested: true, RAMLimitActive: true,
		},
		{
			SampleEpochID: epoch, IntervalStart: &start, IntervalEnd: end, Timestamp: end,
			UID: 1001, Username: "bob", CPUUsagePercent: 20, ProcessCount: 1,
			ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive",
			EnforceableProcessCount: 0, EligibleForCPU: true,
		},
	}
	if err := manager.WriteMetricsBatch(system, users); err != nil {
		t.Fatalf("WriteMetricsBatch() error: %v", err)
	}

	systems, err := manager.GetSystemHistory(start.Add(-time.Second), end.Add(time.Second), 1)
	if err != nil || len(systems) != 1 {
		t.Fatalf("GetSystemHistory() records=%d error=%v", len(systems), err)
	}
	gotSystem := systems[0]
	if gotSystem.SampleEpochID != epoch || gotSystem.IntervalStart == nil || !gotSystem.IntervalStart.Equal(start) || !gotSystem.IntervalEnd.Equal(end) {
		t.Fatalf("system interval identity = %+v", gotSystem)
	}
	if gotSystem.ParentCPUUsageUsecDelta == nil || *gotSystem.ParentCPUUsageUsecDelta != 900000 || gotSystem.ParentCPUThrottledPeriodsDelta == nil || *gotSystem.ParentCPUThrottledPeriodsDelta != 190 {
		t.Fatalf("system CPU accounting = %+v", gotSystem)
	}

	alice, err := manager.GetUserHistory(1000, start.Add(-time.Second), end.Add(time.Second), 1)
	if err != nil || len(alice) != 1 {
		t.Fatalf("GetUserHistory(alice) records=%d error=%v", len(alice), err)
	}
	if alice[0].ConfiguredGuaranteePoints == nil || *alice[0].ConfiguredGuaranteePoints != 300 || alice[0].AppliedCPUClass == nil || *alice[0].AppliedCPUClass != "guaranteed" {
		t.Fatalf("mapped allocation = %+v", alice[0])
	}
	if alice[0].RAMCoverage == nil || *alice[0].RAMCoverage != "partial" || alice[0].MemoryHighEventsDelta == nil || *alice[0].MemoryHighEventsDelta != 153 || alice[0].MemoryOOMEventsDelta == nil || *alice[0].MemoryOOMEventsDelta != 0 {
		t.Fatalf("RAM accounting = %+v", alice[0])
	}
	bob, err := manager.GetUserHistory(1001, start.Add(-time.Second), end.Add(time.Second), 1)
	if err != nil || len(bob) != 1 {
		t.Fatalf("GetUserHistory(bob) records=%d error=%v", len(bob), err)
	}
	if bob[0].ConfiguredGuaranteePoints != nil || bob[0].AppliedCPUClass != nil || bob[0].CPUPointsLifecycleState != "eligible_inactive" {
		t.Fatalf("best-effort rejected allocation = %+v", bob[0])
	}
}

func TestWriteMetricsBatchRejectsIncompleteOrMixedObservationIntervals(t *testing.T) {
	now := time.Now().UTC()
	start := now.Add(-30 * time.Second)
	for _, tt := range []struct {
		name   string
		mutate func(*SystemMetricsRecord, *UserMetricsRecord)
		users  bool
	}{
		{name: "zero system sample epoch", mutate: func(system *SystemMetricsRecord, _ *UserMetricsRecord) { system.SampleEpochID = 0 }},
		{name: "zero system interval end", mutate: func(system *SystemMetricsRecord, _ *UserMetricsRecord) { system.IntervalEnd = time.Time{} }},
		{name: "zero system timestamp", mutate: func(system *SystemMetricsRecord, _ *UserMetricsRecord) { system.Timestamp = time.Time{} }},
		{name: "mixed sample epoch", users: true, mutate: func(_ *SystemMetricsRecord, user *UserMetricsRecord) { user.SampleEpochID++ }},
		{name: "mixed interval end", users: true, mutate: func(_ *SystemMetricsRecord, user *UserMetricsRecord) {
			user.IntervalEnd = user.IntervalEnd.Add(time.Second)
		}},
		{name: "mixed timestamp", users: true, mutate: func(_ *SystemMetricsRecord, user *UserMetricsRecord) {
			user.Timestamp = user.Timestamp.Add(time.Second)
		}},
		{name: "mixed interval start", users: true, mutate: func(_ *SystemMetricsRecord, user *UserMetricsRecord) {
			other := start.Add(-time.Second)
			user.IntervalStart = &other
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()
			system := &SystemMetricsRecord{SampleEpochID: 10, IntervalStart: &start, IntervalEnd: now, Timestamp: now}
			system.IODeviceWeightState = "disabled"
			system.IODeviceWeightMechanism = "none"
			system.IODeviceWeightProgrammedState = "not_attempted"
			system.IODeviceWeightReadBackState = "not_attempted"
			system.IODeviceWeightAuthorityCoverage = "unavailable"
			system.IODeviceWeightValuesJSON = "[]"
			system.IODeviceWeightObservedDelivery = "not_measured"
			system.IODeviceWeightEffectQualificationProvenance = "none"
			user := &UserMetricsRecord{
				SampleEpochID: 10, IntervalStart: &start, IntervalEnd: now, Timestamp: now, UID: 1000, Username: "alice",
				ConfiguredCPUClass: "guaranteed", CPUPointsLifecycleState: "applied",
			}
			tt.mutate(system, user)
			var users []*UserMetricsRecord
			if tt.users {
				users = []*UserMetricsRecord{user}
			}
			if err := manager.WriteMetricsBatch(system, users); err == nil {
				t.Fatal("WriteMetricsBatch() error = nil")
			}
		})
	}
}

func TestWriteMetricsBatchRejectsMissingOrUnboundedIODeviceWeightState(t *testing.T) {
	now := time.Now().UTC()
	valid := func() *SystemMetricsRecord {
		return &SystemMetricsRecord{
			SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now,
			IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none",
			IODeviceWeightProgrammedState: "not_attempted", IODeviceWeightReadBackState: "not_attempted",
			IODeviceWeightAuthorityCoverage: "unavailable", IODeviceWeightValuesJSON: "[]",
			IODeviceWeightObservedDelivery:              "not_measured",
			IODeviceWeightEffectQualificationProvenance: "none",
		}
	}
	tests := []struct {
		name   string
		mutate func(*SystemMetricsRecord)
	}{
		{name: "missing lifecycle producer", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightState = "" }},
		{name: "unbounded reason", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightReason = "device-/tmp/operator-value" }},
		{name: "missing delivery producer", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightObservedDelivery = "" }},
		{name: "missing qualification producer", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightEffectQualificationProvenance = "" }},
		{name: "unbounded qualification provenance", mutate: func(record *SystemMetricsRecord) {
			record.IODeviceWeightEffectQualificationProvenance = "operator-value"
		}},
		{name: "inconsistent qualification", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightEffectQualified = true }},
		{name: "invalid value document", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightValuesJSON = "{" }},
		{name: "value document is not an array", mutate: func(record *SystemMetricsRecord) { record.IODeviceWeightValuesJSON = "{}" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()
			record := valid()
			tt.mutate(record)
			if err := manager.WriteMetricsBatch(record, nil); err == nil {
				t.Fatal("WriteMetricsBatch() accepted missing or unbounded weighted-I/O state")
			}
		})
	}
}

func TestWriteMetricsBatchPersistsRetainedEffectQualificationProvenance(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	now := time.Now().UTC()
	record := &SystemMetricsRecord{
		SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now,
		IODeviceWeightState: "functionally_accepted", IODeviceWeightMechanism: "bfq",
		IODeviceWeightProgrammed: true, IODeviceWeightProgrammedState: "confirmed",
		IODeviceWeightReadBack: true, IODeviceWeightReadBackState: "confirmed",
		IODeviceWeightFunctionallyAccepted: true, IODeviceWeightEffectQualified: true,
		IODeviceWeightEffectQualificationProvenance: string(ioweights.EffectQualificationOL9RHCK20260915),
		IODeviceWeightAuthorityCoverage:             "complete",
		IODeviceWeightValuesJSON:                    "[]",
		IODeviceWeightObservedDelivery:              "not_measured",
	}
	if err := manager.WriteMetricsBatch(record, nil); err != nil {
		t.Fatalf("WriteMetricsBatch() rejected retained qualification provenance: %v", err)
	}
	history, err := manager.GetSystemHistory(now.Add(-time.Second), now.Add(time.Second), 1)
	if err != nil || len(history) != 1 {
		t.Fatalf("GetSystemHistory() records=%d error=%v", len(history), err)
	}
	if !history[0].IODeviceWeightEffectQualified || history[0].IODeviceWeightEffectQualificationProvenance != string(ioweights.EffectQualificationOL9RHCK20260915) {
		t.Fatalf("persisted qualification = %t/%q", history[0].IODeviceWeightEffectQualified, history[0].IODeviceWeightEffectQualificationProvenance)
	}
}

func TestCPUPointsLifecycleStatesRemainDistinct(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	now := time.Now().UTC()
	states := []string{"ineligible", "eligible_inactive", "applied", "failed", "released"}
	users := make([]*UserMetricsRecord, 0, len(states))
	for index, state := range states {
		users = append(users, &UserMetricsRecord{
			SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now,
			UID: 2000 + index, Username: state, ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: state,
		})
	}
	if err := manager.WriteMetricsBatch(&SystemMetricsRecord{
		SampleEpochID: now.UnixNano(), IntervalEnd: now, Timestamp: now,
		IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none", IODeviceWeightProgrammedState: "not_attempted",
		IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
		IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured",
		IODeviceWeightEffectQualificationProvenance: "none",
	}, users); err != nil {
		t.Fatalf("WriteMetricsBatch() error = %v", err)
	}
	for index, state := range states {
		records, err := manager.GetUserHistory(2000+index, now.Add(-time.Second), now.Add(time.Second), 1)
		if err != nil || len(records) != 1 || records[0].CPUPointsLifecycleState != state {
			t.Fatalf("state %q round trip = %+v, error=%v", state, records, err)
		}
	}
}

func TestDatabaseTimeRangesCompareUTCInstants(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	local := time.FixedZone("UTC+2", 2*60*60)
	outside := time.Date(2026, 7, 24, 9, 0, 0, 0, local) // 07:00 UTC
	inside := time.Date(2026, 7, 24, 11, 0, 0, 0, local) // 09:00 UTC
	for _, record := range []*UserMetricsRecord{
		{Timestamp: outside, UID: 1000, Username: "test", CPUUsagePercent: 7, ProcessCount: 1},
		{Timestamp: inside, UID: 1000, Username: "test", CPUUsagePercent: 9, ProcessCount: 1},
	} {
		if err := manager.writeUserMetricsForTest(record); err != nil {
			t.Fatalf("WriteUserMetrics() error: %v", err)
		}
	}

	start := time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 24, 10, 0, 0, 0, time.UTC)
	records, err := manager.GetUserHistory(1000, start, end, 10)
	if err != nil {
		t.Fatalf("GetUserHistory() error: %v", err)
	}
	if len(records) != 1 || records[0].CPUUsagePercent != 9 {
		t.Fatalf("UTC user history = %+v, want only the 09:00 UTC record", records)
	}
	if records[0].Timestamp.Location() != time.UTC {
		t.Fatalf("record location = %s, want UTC", records[0].Timestamp.Location())
	}
}

func TestResolveUserUIDFromHistoricalMetrics(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	now := time.Now().UTC()
	for _, record := range []*UserMetricsRecord{
		{Timestamp: now.Add(-2 * time.Hour), UID: 1000, Username: "offline-user", ProcessCount: 1},
		{Timestamp: now.Add(-time.Hour), UID: 1000, Username: "offline-user", ProcessCount: 1},
	} {
		if err := manager.writeUserMetricsForTest(record); err != nil {
			t.Fatalf("WriteUserMetrics() error: %v", err)
		}
	}

	uid, found, err := manager.ResolveUserUID("offline-user", now.Add(-3*time.Hour), now)
	if err != nil {
		t.Fatalf("ResolveUserUID() error = %v", err)
	}
	if !found || uid != 1000 {
		t.Fatalf("ResolveUserUID() = %d, %t; want 1000, true", uid, found)
	}

	_, found, err = manager.ResolveUserUID("missing", now.Add(-3*time.Hour), now)
	if err != nil {
		t.Fatalf("ResolveUserUID() missing user error = %v", err)
	}
	if found {
		t.Fatal("ResolveUserUID() found an unknown username")
	}
}

func TestResolveUserUIDRejectsAmbiguousHistoricalUsername(t *testing.T) {
	manager, err := NewDatabaseManager(privateTestDatabasePath(t, "metrics.db"))
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	now := time.Now().UTC()
	for _, uid := range []int{1000, 2000} {
		if err := manager.writeUserMetricsForTest(&UserMetricsRecord{
			Timestamp:    now,
			UID:          uid,
			Username:     "reused-name",
			ProcessCount: 1,
		}); err != nil {
			t.Fatalf("WriteUserMetrics() error: %v", err)
		}
	}

	if _, _, err := manager.ResolveUserUID("reused-name", now.Add(-time.Hour), now.Add(time.Hour)); err == nil {
		t.Fatal("ResolveUserUID() accepted a username associated with multiple UIDs")
	}
}

func TestNewDatabaseManagerNormalizesLegacyTimestampOffsets(t *testing.T) {
	dbPath := privateTestDatabasePath(t, "metrics.db")
	manager, err := NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("NewDatabaseManager() error: %v", err)
	}
	if err := manager.writeUserMetricsForTest(&UserMetricsRecord{
		Timestamp:    time.Now(),
		UID:          1000,
		Username:     "legacy",
		ProcessCount: 1,
	}); err != nil {
		t.Fatalf("WriteUserMetrics() error: %v", err)
	}
	if _, err := manager.db.Exec(
		"UPDATE user_metrics SET timestamp = ? WHERE uid = ?",
		"2026-07-24 09:00:00.000000000+02:00",
		1000,
	); err != nil {
		t.Fatalf("failed to install legacy timestamp fixture: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	manager, err = NewDatabaseManager(dbPath)
	if err != nil {
		t.Fatalf("reopen NewDatabaseManager() error: %v", err)
	}
	defer func() { _ = manager.Close() }()

	var stored string
	if err := manager.db.QueryRow(
		"SELECT CAST(timestamp AS TEXT) FROM user_metrics WHERE uid = ?",
		1000,
	).Scan(&stored); err != nil {
		t.Fatalf("failed to read normalized timestamp: %v", err)
	}
	if stored != "2026-07-24 07:00:00.000+00:00" {
		t.Fatalf("normalized timestamp = %q, want UTC equivalent", stored)
	}
}

func TestGetUserSummary(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Write multiple metrics samples.
	now := time.Now()
	for i := 0; i < 10; i++ {
		record := &UserMetricsRecord{
			UID:              1000,
			Username:         "testuser",
			CPUUsagePercent:  float64(i * 10),
			MemoryUsageBytes: int64(500000000 + i*10000000),
			ProcessCount:     10 + i,
			CPULimitActive:   i%2 == 0,
			Timestamp:        now.Add(time.Duration(i) * time.Minute),
		}
		if err := manager.writeUserMetricsForTest(record); err != nil {
			t.Fatalf("Failed to write user metrics: %v", err)
		}
	}

	// Read the aggregate summary.
	startTime := now.Add(-1 * time.Hour)
	endTime := now.Add(1 * time.Hour)
	summary, err := manager.GetUserSummary(1000, startTime, endTime)
	if err != nil {
		t.Errorf("Failed to get user summary: %v", err)
	}

	if summary == nil {
		t.Fatal("Expected summary, got nil")
	}

	if summary.Samples != 10 {
		t.Errorf("Expected 10 samples, got %d", summary.Samples)
	}

	// CPU average should be 45 (mean of 0,10,20,30,40,50,60,70,80,90).
	if summary.CPUAvg != 45.0 {
		t.Errorf("Expected CPU avg 45.0, got %f", summary.CPUAvg)
	}

	// Memory average should be 545000000 (mean of 500M, 510M, ... 590M).
	if summary.MemoryAvg == nil || *summary.MemoryAvg != 545000000.0 {
		t.Errorf("Expected Memory avg 545000000.0, got %v", summary.MemoryAvg)
	}
	if summary.CPULimitActiveTimePercent != 50 {
		t.Errorf("CPU limit active time = %f, want 50", summary.CPULimitActiveTimePercent)
	}
}

func TestCleanupOldData(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Write old and current metrics.
	now := time.Now()

	// Old metric (35 days ago).
	oldRecord := &UserMetricsRecord{
		UID:              1000,
		Username:         "olduser",
		CPUUsagePercent:  50.0,
		MemoryUsageBytes: 500000000,
		ProcessCount:     10,
		Timestamp:        now.AddDate(0, 0, -35),
	}
	if err := manager.writeUserMetricsForTest(oldRecord); err != nil {
		t.Fatalf("Failed to write old user metrics: %v", err)
	}

	// Current metric (today).
	newRecord := &UserMetricsRecord{
		UID:              1001,
		Username:         "newuser",
		CPUUsagePercent:  60.0,
		MemoryUsageBytes: 600000000,
		ProcessCount:     12,
		Timestamp:        now,
	}
	if err := manager.writeUserMetricsForTest(newRecord); err != nil {
		t.Fatalf("Failed to write new user metrics: %v", err)
	}
	if err := manager.writeSystemMetricsForTest(&SystemMetricsRecord{
		TotalCPUUsagePercent: 80,
		TotalCores:           4,
		Timestamp:            now.AddDate(0, 0, -35),
	}); err != nil {
		t.Fatalf("Failed to write old system metrics: %v", err)
	}

	// Apply 30-day retention.
	deleted, err := manager.CleanupOldData(30)
	if err != nil {
		t.Errorf("Cleanup failed: %v", err)
	}

	if deleted != 3 {
		t.Errorf("Expected to delete 3 records, got %d", deleted)
	}

	// Verify that only the current metric remains.
	startTime := now.AddDate(0, 0, -1)
	endTime := now.AddDate(0, 0, 1)
	records, _ := manager.GetUserHistory(1001, startTime, endTime, 100)
	if len(records) != 1 {
		t.Errorf("Expected 1 record remaining, got %d", len(records))
	}
}

func TestGetDatabaseInfo(t *testing.T) {
	tmpFile := privateTestDatabasePath(t, "metrics.db")

	manager, err := NewDatabaseManager(tmpFile)
	if err != nil {
		t.Fatalf("Failed to create database manager: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Write sample metrics.
	now := time.Now()
	for i := 0; i < 5; i++ {
		record := &UserMetricsRecord{
			UID:              1000 + i,
			Username:         "user",
			CPUUsagePercent:  float64(i * 10),
			MemoryUsageBytes: 500000000,
			ProcessCount:     10,
			Timestamp:        now,
		}
		if err := manager.writeUserMetricsForTest(record); err != nil {
			t.Fatalf("Failed to write user metrics: %v", err)
		}
	}

	// Read database information.
	info, err := manager.GetDatabaseInfo(30)
	if err != nil {
		t.Errorf("Failed to get database info: %v", err)
	}

	if info.UserMetricsCount != 5 {
		t.Errorf("Expected 5 user metrics, got %d", info.UserMetricsCount)
	}

	if info.UsersTracked != 5 {
		t.Errorf("Expected 5 users tracked, got %d", info.UsersTracked)
	}
}

func TestInMemoryDatabase(t *testing.T) {
	manager, err := NewDatabaseManager(":memory:")
	if err != nil {
		t.Fatalf("Failed to create in-memory database: %v", err)
	}
	defer func() { _ = manager.Close() }()

	// Verify the database remains healthy.
	err = manager.writeUserMetricsForTest(&UserMetricsRecord{
		UID:              1000,
		Username:         "test",
		CPUUsagePercent:  50.0,
		MemoryUsageBytes: 500000000,
		ProcessCount:     10,
		Timestamp:        time.Now(),
	})

	if err != nil {
		t.Errorf("Failed to write to in-memory database: %v", err)
	}
}

func TestConnectionMaxLifetime(t *testing.T) {
	tests := []struct {
		name   string
		dbPath string
		want   time.Duration
	}{
		{name: "in-memory database", dbPath: ":memory:", want: 0},
		{name: "file database", dbPath: privateTestDatabasePath(t, "metrics.db"), want: time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectionMaxLifetime(tt.dbPath); got != tt.want {
				t.Fatalf("connectionMaxLifetime(%q) = %s, want %s", tt.dbPath, got, tt.want)
			}
		})
	}
}

func privateTestDatabasePath(t *testing.T, name string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatalf("os.Chmod(%s) error = %v", root, err)
	}
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatalf("os.Mkdir(%s) error = %v", dir, err)
	}
	return filepath.Join(dir, name)
}
