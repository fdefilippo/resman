package metrics

import (
	"testing"
	"time"

	"github.com/fdefilippo/resman/database"
)

func TestDBWriterHealthTracksActualAttemptAndRecovery(t *testing.T) {
	db, err := database.NewDatabaseManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	writer := NewDBWriter(db, 0)
	if !writer.Healthy() {
		t.Fatal("new writer unhealthy")
	}
	if err := writer.WriteMetricsBatch(PersistenceBatch{Users: map[int]UserPersistenceMetrics{1000: {}}}); err == nil {
		t.Fatal("invalid batch accepted")
	}
	if writer.Healthy() {
		t.Fatal("failed write reported healthy")
	}
	now := time.Now().UTC()
	batch := PersistenceBatch{System: SystemPersistenceMetrics{SampleEpochID: now.UnixNano(), IntervalEnd: now, IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none", IODeviceWeightProgrammedState: "not_attempted", IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable", IODeviceWeightEffectQualificationProvenance: "none", IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured"}}
	if err := writer.WriteMetricsBatch(batch); err != nil {
		t.Fatal(err)
	}
	if !writer.Healthy() {
		t.Fatal("successful retry did not clear failure")
	}
	writer.SetEnabled(false)
	if writer.Healthy() {
		t.Fatal("disabled writer reported healthy")
	}
}

func TestDBWriterPartialMemory(t *testing.T) {
	db, err := database.NewDatabaseManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	reader, err := db.OpenReportReader()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	writer := NewDBWriter(db, 0)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		name    string
		memory  uint64
		missing int
		known   int64
		sum     float64
	}{
		{"missing", 0, 1, 0, 0},
		{"partial", 1024, 1, 0, 0},
		{"measured zero", 0, 0, 1, 0},
		{"measured usage", 4096, 0, 1, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := start.Add(time.Duration(i) * time.Minute)
			batch := processActivityRawBatch(at)
			batch.Users = map[int]UserPersistenceMetrics{1000: {
				ConfiguredClass: "best_effort", LifecycleState: CPUPointsLifecycleEligibleInactive,
				Metrics: &UserMetrics{UID: 1000, Username: "alice", CPUUsage: 30, ProcessCount: 2, MemoryUsage: tc.memory, MemoryUnavailableProcesses: tc.missing},
			}}
			if err := writer.WriteMetricsBatch(batch); err != nil {
				t.Fatal(err)
			}
			usage, err := reader.UserUsage(t.Context(), at, at.Add(time.Second))
			if err != nil || len(usage) != 1 {
				t.Fatalf("usage=%+v err=%v", usage, err)
			}
			m := usage[0].MemoryBytes
			if m.Known != tc.known || (m.Sum == nil) != (tc.known == 0) || m.Sum != nil && *m.Sum != tc.sum || usage[0].CPUPercent.Known != 1 || usage[0].Processes.Known != 1 {
				t.Fatalf("inconsistent observation: %+v", usage[0])
			}
		})
	}
}
