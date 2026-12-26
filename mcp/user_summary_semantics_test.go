package mcp

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/fdefilippo/resman/database"
)

func TestUserSummarySamplePercentAliasHTTPAndStdio(t *testing.T) {
	db, err := database.NewDatabaseManager(privateMetricsDatabasePath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	start := time.Date(2026, 11, 9, 1, 0, 0, 0, time.UTC)
	for i, minute := range []int{0, 1, 2, 59} {
		if err := writeUserHistoryFixture(db, &database.UserMetricsRecord{
			UID: 1000, Username: "uneven", CPUUsagePercent: 10,
			Timestamp: start.Add(time.Duration(minute) * time.Minute), CPULimitActive: i%2 == 0,
		}); err != nil {
			t.Fatal(err)
		}
	}
	server := newProtocolTestServer(t)
	server.dbManager = db
	fields := map[string]any{"name": "get_user_summary", "arguments": map[string]any{
		"uid": 1000, "startTime": start.Format(time.RFC3339), "endTime": start.Add(time.Hour).Format(time.RFC3339),
	}}
	viaHTTP := callStatusOverHTTP(t, server, "tools/call", "get_user_summary", fields)
	viaStdio := callStatusOverStdio(t, server, "tools/call", fields)
	if !reflect.DeepEqual(viaHTTP, viaStdio) {
		t.Fatalf("wire differs: HTTP=%v stdio=%v", viaHTTP, viaStdio)
	}
	body, err := json.Marshal(viaHTTP)
	if err != nil {
		t.Fatal(err)
	}
	var result GetUserSummaryResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if result.Samples != 4 || result.CPULimitActiveTimePercent != 50 || result.CPULimitActiveSamplePercent != 50 {
		t.Fatalf("expected both count-based public fields to equal 50%%, got %+v", result)
	}
}

func TestHistoryUnavailableMemoryHTTPAndStdio(t *testing.T) {
	db, err := database.NewDatabaseManager(privateMetricsDatabasePath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	at := time.Date(2026, 11, 9, 1, 0, 0, 0, time.UTC)
	if err := writeUserHistoryFixture(db, &database.UserMetricsRecord{
		UID: 1000, Username: "alice", CPUUsagePercent: 10, ProcessCount: 2,
		MemoryUsageBytes: 1234, MemoryUnavailable: true, Timestamp: at,
	}); err != nil {
		t.Fatal(err)
	}
	server := newProtocolTestServer(t)
	server.dbManager = db
	for _, tool := range []string{"get_user_history", "get_user_summary"} {
		t.Run(tool, func(t *testing.T) {
			fields := map[string]any{"name": tool, "arguments": map[string]any{
				"uid": 1000, "startTime": at.Format(time.RFC3339), "endTime": at.Add(time.Hour).Format(time.RFC3339),
			}}
			result := callStatusOverHTTP(t, server, "tools/call", tool, fields)
			if other := callStatusOverStdio(t, server, "tools/call", fields); !reflect.DeepEqual(result, other) {
				t.Fatalf("wire differs: HTTP=%v stdio=%v", result, other)
			}
			keys := []string{"memory_avg", "memory_min", "memory_max"}
			cpu, processes := "cpu_avg", "process_count_avg"
			if tool == "get_user_history" {
				records, ok := result["records"].([]any)
				if !ok || len(records) != 1 {
					t.Fatalf("history=%+v", result)
				}
				result = records[0].(map[string]any)
				keys = []string{"memory_usage"}
				cpu, processes = "cpu_usage", "process_count"
			}
			for _, key := range keys {
				if value, ok := result[key]; !ok || value != nil {
					t.Fatalf("expected null %s: %+v", key, result)
				}
			}
			if result[cpu] != float64(10) || result[processes] != float64(2) {
				t.Fatalf("observations lost: %+v", result)
			}
		})
	}
}
