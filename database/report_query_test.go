package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdefilippo/resman/internal/controlhistory"
	"github.com/fdefilippo/resman/internal/metricrollup"
	"github.com/fdefilippo/resman/internal/processactivity"
)

func openReportTestDatabase(tb testing.TB, path string) (*DatabaseManager, *ReportReader) {
	tb.Helper()
	manager, err := NewDatabaseManager(path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := manager.Close(); err != nil {
			tb.Error(err)
		}
	})
	reader, err := manager.OpenReportReader()
	if err != nil {
		tb.Fatal(err)
	}
	// Cleanups run in reverse order, so the reader closes before the manager.
	tb.Cleanup(func() {
		if err := reader.Close(); err != nil {
			tb.Error(err)
		}
	})
	return manager, reader
}

// insertReportUserRows writes one row per user every step in a single statement.
// CPU, memory and the CPU limit flag vary so that aggregates are not constant.
func insertReportUserRows(tb testing.TB, manager *DatabaseManager, start time.Time, step time.Duration, samples, users int) {
	tb.Helper()
	_, err := manager.db.Exec(`
	WITH RECURSIVE tick(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM tick WHERE n+1 < ?1),
	     person(p) AS (SELECT 0 UNION ALL SELECT p+1 FROM person WHERE p+1 < ?2)
	INSERT INTO user_metrics(timestamp,sample_epoch_id,interval_end,uid,username,cpu_usage_percent,memory_usage_bytes,process_count,
	  cgroup_path,cpu_quota,configured_cpu_class,cpu_points_lifecycle_state,cpu_weight,leaf_cpu_usage_usec_delta,ram_cgroup_usage_bytes,ram_coverage,
	  ram_coverage_incomplete_process_count,memory_high_limit,memory_max_limit,eligible_for_cpu,eligible_for_ram,eligible_for_io,
	  cpu_limit_requested,cpu_limit_active,ram_limit_requested,ram_limit_active,io_limit_requested,io_limit_active,cpu_authority_coverage,io_coverage)
	SELECT at,n+1,at,1000+p,'user'||p,(n+p)%200+0.5,1000000*(n%50+p),n%30,
	  '/sys/fs/cgroup/user.slice/user-'||(1000+p)||'.slice','max 100000','best_effort','eligible_inactive',100,n*1000,2000000,'complete',
	  0,'max','max',1,1,1,0,n%4=0,0,0,0,0,'complete','complete'
	FROM (SELECT n,p,strftime('%Y-%m-%d %H:%M:%S',?3+n*?4,'unixepoch')||'.123456789+00:00' AS at FROM tick CROSS JOIN person)`,
		samples, users, start.Unix(), int64(step/time.Second))
	if err != nil {
		tb.Fatal(err)
	}
}

func insertReportDecisions(tb testing.TB, manager *DatabaseManager, entries []controlhistory.Entry) {
	tb.Helper()
	for first := 0; first < len(entries); first += controlhistory.MaxQueryEntries {
		batch := entries[first:min(first+controlhistory.MaxQueryEntries, len(entries))]
		if err := manager.WriteControlHistory(context.Background(), batch); err != nil {
			tb.Fatal(err)
		}
	}
}

func reportUsage(t *testing.T, reader *ReportReader, start, end time.Time) []UserUsage {
	t.Helper()
	usage, err := reader.UserUsage(t.Context(), start, end)
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func reportSeries(t *testing.T, reader *ReportReader, uid int, metric metricrollup.Metric, start, end time.Time) Series {
	t.Helper()
	series, err := reader.UserSeries(t.Context(), []int{uid}, SeriesMetric(metric), start, end)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 {
		t.Fatalf("series for one UID = %+v", series)
	}
	return series[uid]
}

func assertAggregate(t *testing.T, name string, got Aggregate, samples, known int64, sum, minimum, maximum float64) {
	t.Helper()
	if known == 0 {
		if got.Samples != samples || got.Known != 0 || got.Sum != nil || got.Min != nil || got.Max != nil || got.Average() != nil {
			t.Fatalf("%s = %+v, want %d unknown samples and no value", name, got, samples)
		}
		return
	}
	if got.Samples != samples || got.Known != known || got.Sum == nil || got.Min == nil || got.Max == nil {
		t.Fatalf("%s = %+v, want samples=%d known=%d", name, got, samples, known)
	}
	if *got.Sum != sum || *got.Min != minimum || *got.Max != maximum || *got.Average() != sum/float64(known) {
		t.Fatalf("%s sum=%v min=%v max=%v average=%v, want sum=%v min=%v max=%v", name, *got.Sum, *got.Min, *got.Max, *got.Average(), sum, minimum, maximum)
	}
}

func TestUserUsageCombinesRawAndRollups(t *testing.T) {
	cleanup := func(t *testing.T, manager *DatabaseManager) {
		t.Helper()
		if _, err := manager.CleanupOldDataWithRollupRetention(30, 365); err != nil {
			t.Fatal(err)
		}
	}
	countRows := func(t *testing.T, manager *DatabaseManager, table string) (count int) {
		t.Helper()
		if err := manager.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	t.Run("both sides of the cutoff", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		boundary := time.Now().UTC().AddDate(0, 0, -30).Truncate(time.Hour)
		start, end := boundary.Add(-4*time.Hour), boundary.Add(4*time.Hour)
		for i := range 47 {
			at := start.Add(time.Duration(i+1) * 10 * time.Minute)
			rollupUserFixture(t, manager, at, 1000, "worker", float64(i%7)+0.5, i%5 == 0)
			rollupUserFixture(t, manager, at.Add(time.Second), 1001, "other", float64(i), false)
		}
		if _, err := manager.db.Exec(`UPDATE user_metrics SET memory_usage_bytes=memory_usage_bytes*id, process_count=id%7,
			cpu_limit_active=id%3=0, ram_limit_active=id%5=0, io_limit_active=id%4=0 WHERE memory_usage_bytes IS NOT NULL`); err != nil {
			t.Fatal(err)
		}
		usageBefore := reportUsage(t, reader, start, end)
		seriesBefore := reportSeries(t, reader, 1000, metricrollup.CPUUsagePercent, start, end)
		assertAggregate(t, "memory before", usageBefore[1].MemoryBytes, 47, 37, 174900, 300, 9300)
		for name, limited := range map[string]Aggregate{"CPU": usageBefore[0].CPULimited, "RAM": usageBefore[0].RAMLimited, "I/O": usageBefore[0].IOLimited} {
			if *limited.Sum == 0 || *limited.Sum == float64(limited.Samples) {
				t.Fatalf("%s limit flag does not vary: sum=%v of %d", name, *limited.Sum, limited.Samples)
			}
		}

		cleanup(t, manager)
		if raw := countRows(t, manager, "user_metrics"); raw == 0 || raw == 94 {
			t.Fatalf("raw rows after cleanup = %d, want some on each side", raw)
		}
		if countRows(t, manager, "metric_rollups") == 0 {
			t.Fatal("cleanup produced no rollup")
		}
		if after := reportUsage(t, reader, start, end); !reflect.DeepEqual(after, usageBefore) {
			t.Fatalf("usage changed by compaction:\nbefore=%+v\nafter=%+v", usageBefore, after)
		}
		// Compaction coarsens the buckets from minutes to hours, so compare whole hours.
		seriesAfter := reportSeries(t, reader, 1000, metricrollup.CPUUsagePercent, start, end)
		if seriesBefore.Bucket != 2*time.Minute || seriesAfter.Bucket != time.Hour {
			t.Fatalf("bucket before=%s after=%s, want 2m and 1h", seriesBefore.Bucket, seriesAfter.Bucket)
		}
		var hours []Point
		for _, point := range seriesBefore.Points {
			hour := point.Start.Truncate(time.Hour)
			if last := len(hours) - 1; last >= 0 && hours[last].Start.Equal(hour) {
				hours[last].Value.add(point.Value)
				continue
			}
			hours = append(hours, Point{Start: hour, Value: point.Value})
		}
		if len(hours) != 8 || !reflect.DeepEqual(seriesAfter.Points, hours) {
			t.Fatalf("series changed by compaction:\nbefore=%+v\nafter=%+v", hours, seriesAfter.Points)
		}
	})

	t.Run("one hour with a rollup and raw rows", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		hour := time.Now().UTC().AddDate(0, 0, -35).Truncate(time.Hour)
		rollupUserFixture(t, manager, hour.Add(10*time.Minute), 1000, "worker", 10, false)
		rollupUserFixture(t, manager, hour.Add(20*time.Minute), 1000, "worker", 20, true)
		cleanup(t, manager)
		rollupUserFixture(t, manager, hour.Add(30*time.Minute), 1000, "worker", 40, false)
		rollupUserFixture(t, manager, hour.Add(59*time.Minute), 1000, "renamed", 6, false)

		for _, test := range []struct {
			name           string
			start, end     time.Time
			samples, known int64
			sum, min, max  float64
		}{
			{"whole hour", hour, hour.Add(time.Hour), 4, 3, 56, 6, 40},
			// The rollup is indivisible and joins whole; raw rows keep the exact range.
			{"part of the hour", hour.Add(25 * time.Minute), hour.Add(50 * time.Minute), 3, 2, 50, 10, 40},
		} {
			t.Run(test.name, func(t *testing.T) {
				usage := reportUsage(t, reader, test.start, test.end)
				if len(usage) != 1 {
					t.Fatalf("usage=%+v", usage)
				}
				assertAggregate(t, "usage", usage[0].CPUPercent, test.samples, test.known, test.sum, test.min, test.max)
				series := reportSeries(t, reader, 1000, metricrollup.CPUUsagePercent, test.start, test.end)
				if series.Bucket != time.Hour || len(series.Points) != 1 || !series.Points[0].Start.Equal(hour) {
					t.Fatalf("series=%+v", series)
				}
				assertAggregate(t, "series", series.Points[0].Value, test.samples, test.known, test.sum, test.min, test.max)
			})
		}
		if usage := reportUsage(t, reader, hour, hour.Add(time.Hour)); usage[0].Username != "renamed" ||
			!usage[0].lastSample.Equal(hour.Add(59*time.Minute)) {
			t.Fatalf("merged identity=%+v", usage[0])
		}
		for _, neighbour := range []time.Time{hour.Add(-time.Hour), hour.Add(time.Hour)} {
			if usage := reportUsage(t, reader, neighbour, neighbour.Add(time.Hour)); len(usage) != 0 {
				t.Fatalf("hour %s borrowed samples: %+v", neighbour, usage)
			}
		}
	})

	t.Run("latest name only in rollups", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		hour := time.Now().UTC().AddDate(0, 0, -35).Truncate(time.Hour)
		rollupUserFixture(t, manager, hour.Add(20*time.Minute), 1000, "middle", 1, false)
		rollupUserFixture(t, manager, hour.Add(30*time.Minute), 1000, "latest", 2, false)
		cleanup(t, manager)
		rollupUserFixture(t, manager, hour.Add(10*time.Minute), 1000, "earliest", 4, false)
		usage := reportUsage(t, reader, hour, hour.Add(time.Hour))
		if len(usage) != 1 || usage[0].Username != "latest" ||
			!usage[0].lastSample.Equal(hour.Add(30*time.Minute)) {
			t.Fatalf("usage=%+v", usage)
		}
		assertAggregate(t, "three names", usage[0].CPUPercent, 3, 3, 7, 1, 4)
	})

	t.Run("compaction between the two reads", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		hour := time.Now().UTC().AddDate(0, 0, -35).Truncate(time.Hour)
		rollupUserFixture(t, manager, hour.Add(time.Minute), 1000, "worker", 10, false)
		users := make(usageByUID)
		err := reader.snapshot(t.Context(), reader.timeout, func(ctx context.Context, q rowQuerier) error {
			if err := users.addRaw(ctx, q, hour, hour.Add(time.Hour)); err != nil {
				return err
			}
			cleanup(t, manager)
			return users.addRollups(ctx, q, hour, hour.Add(time.Hour))
		})
		if err != nil {
			t.Fatal(err)
		}
		assertAggregate(t, "one snapshot", users[1000].CPUPercent, 1, 1, 10, 10, 10)
		usage := reportUsage(t, reader, hour, hour.Add(time.Hour))
		assertAggregate(t, "next snapshot", usage[0].CPUPercent, 1, 1, 10, 10, 10)
	})
}

func TestUserUsageSemantics(t *testing.T) {
	manager, reader := openReportTestDatabase(t, ":memory:")
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	if usage := reportUsage(t, reader, start, end); usage == nil || len(usage) != 0 {
		t.Fatalf("empty database usage=%#v, want an empty slice", usage)
	}

	rollupUserFixture(t, manager, start.Add(time.Minute), 1000, "old", 10, false)
	rollupUserFixture(t, manager, start.Add(2*time.Minute), 1000, "new", 30, false)
	rollupUserFixture(t, manager, start.Add(3*time.Minute), 1000, "new", 999, true)
	rollupUserFixture(t, manager, start.Add(time.Minute), 1001, "unknown", 999, true)
	rollupUserFixture(t, manager, start.Add(time.Minute), 1002, "idle", 0, false)
	rollupUserFixture(t, manager, start.Add(time.Minute), 1004, "tied", 50, false)
	rollupUserFixture(t, manager, start.Add(time.Minute), 1003, "tied-too", 50, false)
	for uid, columns := range map[int]string{1003: "ram_limit_active=1", 1004: "cpu_limit_active=1, io_limit_active=1"} {
		if _, err := manager.db.Exec("UPDATE user_metrics SET "+columns+" WHERE uid=?", uid); err != nil {
			t.Fatal(err)
		}
	}

	usage := reportUsage(t, reader, start, end)
	var order []int
	byUID := make(map[int]UserUsage)
	for _, user := range usage {
		order = append(order, user.UID)
		byUID[user.UID] = user
	}
	// Largest CPU sum first, UID on ties, and an unknown sum after a measured zero.
	if want := []int{1003, 1004, 1000, 1002, 1001}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order=%v, want %v", order, want)
	}
	renamed := byUID[1000]
	if renamed.Username != "new" || !renamed.lastSample.Equal(start.Add(3*time.Minute)) {
		t.Fatalf("renamed user=%+v", renamed)
	}
	for _, test := range []struct {
		name           string
		got            Aggregate
		samples, known int64
		sum, min, max  float64
	}{
		{"null CPU", renamed.CPUPercent, 3, 2, 40, 10, 30},
		{"null memory", renamed.MemoryBytes, 3, 2, 200, 100, 100},
		{"null processes", renamed.Processes, 3, 2, 4, 2, 2},
		{"all null", byUID[1001].CPUPercent, 1, 0, 0, 0, 0},
		{"known limit of an unknown sample", byUID[1001].CPULimited, 1, 1, 0, 0, 0},
		{"measured zero", byUID[1002].CPUPercent, 1, 1, 0, 0, 0},
		{"CPU limited", byUID[1004].CPULimited, 1, 1, 1, 1, 1},
		{"RAM not limited", byUID[1004].RAMLimited, 1, 1, 0, 0, 0},
		{"I/O limited", byUID[1004].IOLimited, 1, 1, 1, 1, 1},
		{"RAM limited", byUID[1003].RAMLimited, 1, 1, 1, 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertAggregate(t, test.name, test.got, test.samples, test.known, test.sum, test.min, test.max)
		})
	}
}

// Stored timestamps compare as text and their fraction has a variable length: the
// writer drops trailing zeros, the startup normalisation always keeps three digits.
func TestReportRangeIncludesStartAndExcludesEnd(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for _, bound := range []time.Time{base, base.Add(500 * time.Millisecond), base.Add(120 * time.Millisecond), base.Add(time.Nanosecond), base.Add(59*time.Minute + 59*time.Second + 999999999)} {
		for _, form := range []struct{ name, layout string }{
			{"written", "2006-01-02 15:04:05.999999999-07:00"},
			{"normalised", "2006-01-02 15:04:05.000-07:00"},
			{"padded", "2006-01-02 15:04:05.000000000-07:00"},
		} {
			stored := bound.Format(form.layout)
			if parsed, err := time.Parse(form.layout, stored); err != nil || !parsed.Equal(bound) {
				continue // This form cannot express the instant.
			}
			t.Run(form.name+" "+stored, func(t *testing.T) {
				manager, reader := openReportTestDatabase(t, ":memory:")
				rollupUserFixture(t, manager, bound, 1000, "worker", 1, false)
				if _, err := manager.db.Exec("UPDATE user_metrics SET timestamp=?", stored); err != nil {
					t.Fatal(err)
				}
				insertReportDecisions(t, manager, []controlhistory.Entry{{Details: controlhistory.Details{SessionID: "s", CycleID: 1, HostCPUUsageAvailable: true}, Timestamp: bound}})
				for _, test := range []struct {
					name       string
					start, end time.Time
					want       int
				}{
					{"at start", bound, bound.Add(time.Hour), 1},
					{"at end", bound.Add(-time.Hour), bound, 0},
					{"just after start", bound.Add(-time.Nanosecond), bound.Add(time.Hour), 1},
					{"just before start", bound.Add(time.Nanosecond), bound.Add(time.Hour), 0},
					{"just before end", bound.Add(-time.Hour), bound.Add(time.Nanosecond), 1},
					{"other time zone", bound.In(time.FixedZone("east", 7200)), bound.Add(time.Hour), 1},
				} {
					if usage := reportUsage(t, reader, test.start, test.end); len(usage) != test.want {
						t.Errorf("%s: usage=%+v, want %d rows", test.name, usage, test.want)
					}
					if series := reportSeries(t, reader, 1000, metricrollup.CPUUsagePercent, test.start, test.end); len(series.Points) != test.want {
						t.Errorf("%s: series=%+v, want %d points", test.name, series, test.want)
					}
					host, err := reader.HostCPU(t.Context(), test.start, test.end)
					if err != nil || len(host.Points) != test.want {
						t.Errorf("%s: host=%+v err=%v, want %d points", test.name, host, err, test.want)
					}
					decisions, _, err := reader.Decisions(t.Context(), test.start, test.end, 10)
					if err != nil || len(decisions) != test.want {
						t.Errorf("%s: decisions=%+v err=%v, want %d", test.name, decisions, err, test.want)
					}
				}
			})
		}
	}
}

func TestSeriesBuckets(t *testing.T) {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	const cpu = metricrollup.CPUUsagePercent

	t.Run("24 hours of 30-second rows", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		insertReportUserRows(t, manager, start.Add(-time.Minute), 30*time.Second, 2882, 2)
		for _, offset := range []time.Duration{0, 17*time.Second + 5*time.Millisecond} {
			from := start.Add(offset)
			series := reportSeries(t, reader, 1001, cpu, from, from.Add(24*time.Hour))
			if series.Bucket != 5*time.Minute || len(series.Points) == 0 || len(series.Points) > 300 {
				t.Fatalf("bucket=%s points=%d", series.Bucket, len(series.Points))
			}
			var samples int64
			for i, point := range series.Points {
				samples += point.Value.Samples
				if want := start.Add(time.Duration(i) * series.Bucket); !point.Start.Equal(want) {
					t.Fatalf("point %d starts at %s, want %s", i, point.Start, want)
				}
			}
			usage := reportUsage(t, reader, from, from.Add(24*time.Hour))
			if len(usage) != 2 || samples != usage[0].CPUPercent.Samples {
				t.Fatalf("series samples=%d, usage=%+v", samples, usage)
			}
		}
	})

	t.Run("empty bucket is absent", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		rollupUserFixture(t, manager, start, 1000, "worker", 10, false)
		rollupUserFixture(t, manager, start.Add(2*time.Minute), 1000, "worker", 99, true)
		rollupUserFixture(t, manager, start.Add(4*time.Minute-time.Nanosecond), 1000, "worker", 0, false)
		series, err := reader.UserSeries(t.Context(), []int{1000, 1001}, SeriesMetric(cpu), start, start.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		points := series[1000].Points
		if series[1000].Bucket != time.Minute || len(points) != 3 {
			t.Fatalf("series=%+v", series[1000])
		}
		for i, minute := range []int{0, 2, 3} {
			if want := start.Add(time.Duration(minute) * time.Minute); !points[i].Start.Equal(want) {
				t.Fatalf("point %d starts at %s, want %s", i, points[i].Start, want)
			}
		}
		assertAggregate(t, "known", points[0].Value, 1, 1, 10, 10, 10)
		assertAggregate(t, "unknown", points[1].Value, 1, 0, 0, 0, 0)
		assertAggregate(t, "measured zero", points[2].Value, 1, 1, 0, 0, 0)
		if absent, ok := series[1001]; !ok || absent.Bucket != time.Minute || absent.Points == nil || len(absent.Points) != 0 {
			t.Fatalf("unrecorded user=%+v present=%v", absent, ok)
		}
	})

	t.Run("range beginning before the first raw row", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		end := start.Add(24 * time.Hour)
		if empty := reportSeries(t, reader, 1000, cpu, start, end); empty.Bucket != 5*time.Minute || len(empty.Points) != 0 {
			t.Fatalf("series without raw rows=%+v", empty)
		}
		insertReportUserRows(t, manager, end.Add(-time.Hour), 30*time.Second, 120, 1)
		series := reportSeries(t, reader, 1000, cpu, start, end)
		if series.Bucket != 5*time.Minute || len(series.Points) != 12 || !series.Points[0].Start.Equal(end.Add(-time.Hour)) {
			t.Fatalf("new host series=%+v, want 12 points of five minutes", series)
		}
	})

	t.Run("ranges reaching rollups", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		old := time.Now().UTC().AddDate(0, 0, -40).Truncate(time.Hour)
		rollupUserFixture(t, manager, old.Add(30*time.Minute), 1000, "worker", 7, false)
		if _, err := manager.CleanupOldDataWithRollupRetention(30, 365); err != nil {
			t.Fatal(err)
		}
		rollupUserFixture(t, manager, old.Add(24*time.Hour), 1000, "worker", 9, false)
		for _, test := range []struct {
			name       string
			start, end time.Time
			bucket     time.Duration
			points     int
		}{
			{"inside one rollup hour", old.Add(40 * time.Minute), old.Add(50 * time.Minute), time.Hour, 1},
			{"one day", old, old.Add(24 * time.Hour), time.Hour, 1},
			{"range before raw rows without a rollup", old.Add(2 * time.Hour), old.Add(3 * time.Hour), time.Minute, 0},
			{"raw rows only", old.Add(24 * time.Hour), old.Add(25 * time.Hour), time.Minute, 1},
			{"thirty days", old, old.Add(30 * 24 * time.Hour), 3 * time.Hour, 2},
			{"longest range", old.Add(-300 * 24 * time.Hour), old.Add(66 * 24 * time.Hour), 30 * time.Hour, 1},
		} {
			t.Run(test.name, func(t *testing.T) {
				series := reportSeries(t, reader, 1000, cpu, test.start, test.end)
				if series.Bucket != test.bucket || len(series.Points) != test.points {
					t.Fatalf("series=%+v, want bucket %s and %d points", series, test.bucket, test.points)
				}
			})
		}
		// A late raw row can precede an existing rollup. Both must count, in one hour.
		rollupUserFixture(t, manager, old, 1000, "worker", 5, false)
		series := reportSeries(t, reader, 1000, cpu, old, old.Add(time.Hour))
		if series.Bucket != time.Hour || len(series.Points) != 1 {
			t.Fatalf("late raw row series=%+v", series)
		}
		assertAggregate(t, "late raw row", series.Points[0].Value, 2, 2, 12, 5, 7)
	})

	t.Run("invalid requests", func(t *testing.T) {
		_, reader := openReportTestDatabase(t, ":memory:")
		for _, test := range []struct {
			name       string
			start, end time.Time
			valid      bool
		}{
			{"longest accepted", start, start.Add(366*24*time.Hour + time.Hour), true},
			{"too long", start, start.Add(366*24*time.Hour + time.Hour + time.Nanosecond), false},
			{"inverted", start, start.Add(-time.Second), false},
			{"empty", start, start, false},
			{"no start", time.Time{}, start, false},
			{"no end", start, time.Time{}, false},
		} {
			for query, run := range map[string]func() error{
				"usage":     func() error { _, err := reader.UserUsage(t.Context(), test.start, test.end); return err },
				"host":      func() error { _, err := reader.HostCPU(t.Context(), test.start, test.end); return err },
				"decisions": func() error { _, _, err := reader.Decisions(t.Context(), test.start, test.end, 1); return err },
				"series": func() error {
					_, err := reader.UserSeries(t.Context(), []int{1}, SeriesMetric(cpu), test.start, test.end)
					return err
				},
			} {
				if err := run(); (err == nil) != test.valid {
					t.Errorf("%s %s error=%v, want valid=%v", query, test.name, err, test.valid)
				}
			}
		}
		for _, metric := range []metricrollup.Metric{"", "uid", metricrollup.MemoryHighEventsDelta, metricrollup.AnyLimitsActive} {
			if _, err := reader.UserSeries(t.Context(), []int{1}, SeriesMetric(metric), start, start.Add(time.Hour)); err == nil {
				t.Errorf("metric %q accepted", metric)
			}
		}
		if series, err := reader.UserSeries(t.Context(), nil, SeriesMetric(cpu), start, start.Add(time.Hour)); err != nil || series == nil || len(series) != 0 {
			t.Errorf("no UIDs = %v, %v, want an empty map", series, err)
		}
	})

	t.Run("every usage metric", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		insertReportUserRows(t, manager, start, 30*time.Second, 2, 1)
		usage := reportUsage(t, reader, start, start.Add(time.Hour))[0]
		for metric, want := range map[metricrollup.Metric]Aggregate{
			metricrollup.CPUUsagePercent: usage.CPUPercent, metricrollup.MemoryUsageBytes: usage.MemoryBytes, metricrollup.ProcessCount: usage.Processes,
			metricrollup.CPULimitActive: usage.CPULimited, metricrollup.RAMLimitActive: usage.RAMLimited, metricrollup.IOLimitActive: usage.IOLimited,
		} {
			series := reportSeries(t, reader, 1000, metric, start, start.Add(time.Hour))
			// Both rows fall in the first minute.
			if len(series.Points) != 1 || !reflect.DeepEqual(series.Points[0].Value, want) {
				t.Errorf("%s series=%+v, usage=%+v", metric, series, want)
			}
		}
	})
}

func TestHostCPUUsesAvailability(t *testing.T) {
	manager, reader := openReportTestDatabase(t, ":memory:")
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	entry := func(cycle int64, at time.Duration, available bool, cpu float64) controlhistory.Entry {
		return controlhistory.Entry{Details: controlhistory.Details{SessionID: "session", CycleID: cycle, HostCPUUsageAvailable: available}, Timestamp: start.Add(at), TotalCPUUsage: cpu}
	}
	insertReportDecisions(t, manager, []controlhistory.Entry{
		entry(1, 10*time.Second, true, 20), entry(2, 20*time.Second, false, 0), entry(3, 59*time.Second+999999999, true, 60),
		entry(4, 5*time.Minute, false, 0),
		entry(5, 7*time.Minute, true, 0),
	})
	// An entry written before the availability field existed is unknown too.
	if _, err := manager.db.Exec("UPDATE control_history SET payload=json_remove(payload,'$.host_cpu_usage_available') WHERE cycle_id=4"); err != nil {
		t.Fatal(err)
	}
	series, err := reader.HostCPU(t.Context(), start, start.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if series.Bucket != time.Minute || len(series.Points) != 3 {
		t.Fatalf("series=%+v", series)
	}
	assertAggregate(t, "mixed", series.Points[0].Value, 3, 2, 80, 20, 60)
	assertAggregate(t, "unavailable", series.Points[1].Value, 1, 0, 0, 0, 0)
	assertAggregate(t, "measured idle", series.Points[2].Value, 1, 1, 0, 0, 0)
	if !series.Points[1].Start.Equal(start.Add(5 * time.Minute)) {
		t.Fatalf("second point starts at %s", series.Points[1].Start)
	}
}

// A host that stays in one state has one row for all the time, whatever the figures.
func TestDecisionsJoinRepeatedCycles(t *testing.T) {
	manager, reader := openReportTestDatabase(t, ":memory:")
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	normal := func(int) string { return "All resources within normal range" }
	var entries []controlhistory.Entry
	add := func(session, decision string, count int, reason func(int) string) {
		for range count {
			i := len(entries)
			entries = append(entries, controlhistory.Entry{
				Details:   controlhistory.Details{SessionID: session, CycleID: int64(i + 1), Outcome: controlhistory.Succeeded},
				Timestamp: start.Add(time.Duration(i) * time.Minute), Decision: decision, Reason: reason(i), TotalCPUUsage: float64(i),
			})
		}
	}
	add("a", "maintain", 3, normal)
	add("a", "maintain", 2, func(i int) string { return fmt.Sprintf("CPU threshold exceeded, waiting %ds", i) })
	add("a", "activate", 1, func(i int) string { return fmt.Sprintf("CPU %d%% of host", i) })
	add("a", "maintain", 4, normal)
	add("b", "maintain", 2, normal)
	insertReportDecisions(t, manager, entries)

	type run struct {
		first, last int64 // Cycle identifiers, which are minutes after the start plus one.
		cycles      int
	}
	all := []run{{1, 3, 3}, {4, 5, 2}, {6, 6, 1}, {7, 10, 4}, {11, 12, 2}}
	for _, test := range []struct {
		name             string
		from, to         int // Minutes.
		limit, maxCycles int
		want             []run
		incomplete       bool
	}{
		{"all", 0, 60, 100, 100, all, false},
		{"as many as the limits", 0, 60, 5, 12, all, false},
		{"fewer decisions", 0, 60, 2, 100, all[3:], true},
		{"fewer cycles", 0, 60, 100, 4, []run{{9, 10, 2}, {11, 12, 2}}, true},
		{"part of a period", 1, 9, 100, 100, []run{{2, 3, 2}, {4, 5, 2}, {6, 6, 1}, {7, 9, 3}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
			runs, incomplete, err := reader.decisions(t.Context(), at(test.from), at(test.to), test.limit, test.maxCycles)
			if err != nil || incomplete != test.incomplete {
				t.Fatalf("incomplete=%v err=%v", incomplete, err)
			}
			var got []run
			for _, r := range runs {
				got = append(got, run{int64(r.FirstTimestamp.Sub(start)/time.Minute) + 1, r.CycleID, r.Cycles})
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("runs=%v, want %v", got, test.want)
			}
		})
	}
}

func TestReportReaderDecisionsAndProcesses(t *testing.T) {
	manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	var decisions []controlhistory.Entry
	var processes []processactivity.Entry
	for i := range 5 {
		at := start.Add(time.Duration(i) * time.Minute)
		decisions = append(decisions, controlhistory.Entry{Details: controlhistory.Details{SessionID: "session", CycleID: int64(i + 1), BlockReason: string(rune('a' + i))}, Timestamp: at})
		processes = append(processes, processactivity.Entry{Identity: processactivity.Identity{BootID: "boot", PID: i + 1, StartTicks: "1"}, UID: 1000 + i%2, LastSeenAt: at, RuntimeSeconds: float64(i * 100), Active: true})
	}
	insertReportDecisions(t, manager, decisions)
	if err := manager.UpsertProcessActivity(t.Context(), processes); err != nil {
		t.Fatal(err)
	}

	got, incomplete, err := reader.Decisions(t.Context(), start, start.Add(4*time.Minute), 2)
	if err != nil || !incomplete || len(got) != 2 || got[0].CycleID != 3 || got[1].CycleID != 4 {
		t.Fatalf("latest decisions of the range=%+v err=%v, want cycles 3 and 4 in order", got, err)
	}
	if got, incomplete, err := reader.Decisions(t.Context(), start.Add(time.Hour), start.Add(2*time.Hour), 2); err != nil || incomplete || got == nil || len(got) != 0 {
		t.Fatalf("no decisions=%#v err=%v", got, err)
	}

	uid := 1000
	for _, test := range []struct {
		name  string
		query processactivity.Query
		pids  []int
	}{
		{"all", processactivity.Query{}, []int{5, 4, 3, 2, 1}},
		{"limit", processactivity.Query{Limit: 2}, []int{5, 4}},
		{"user and runtime", processactivity.Query{UID: &uid, MinRuntimeSeconds: 100}, []int{5, 3}},
	} {
		t.Run(test.name, func(t *testing.T) {
			entries, err := reader.Processes(t.Context(), test.query)
			if err != nil {
				t.Fatal(err)
			}
			var pids []int
			for _, entry := range entries {
				pids = append(pids, entry.PID)
				if entry.Active {
					t.Errorf("stored process %d reported as active", entry.PID)
				}
			}
			if !reflect.DeepEqual(pids, test.pids) {
				t.Fatalf("pids=%v, want %v", pids, test.pids)
			}
		})
	}
	for name, query := range map[string]processactivity.Query{"invalid threshold": {MinRuntimeSeconds: math.NaN()}, "active only": {ActiveOnly: true}} {
		if _, err := reader.Processes(t.Context(), query); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestReportReaderIsReadOnly(t *testing.T) {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	t.Run("writes fail", func(t *testing.T) {
		_, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		const insert = "INSERT INTO control_history(session_id,cycle_id,finished_at,payload) VALUES('s',1,'t','{}')"
		reader.db.SetMaxOpenConns(1) // Keep the pragma below on the connection under test.
		if _, err := reader.db.Exec(insert); err == nil {
			t.Fatal("insert accepted")
		}
		// The open mode protects the file even without the connection pragma.
		if _, err := reader.db.Exec("PRAGMA query_only=0"); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.db.Exec(insert); err == nil {
			t.Fatal("insert accepted by the read-only open mode")
		}
	})

	t.Run("missing file", func(t *testing.T) {
		path := privateTestDatabasePath(t, "absent.db")
		reader, err := (&DatabaseManager{dbPath: path}).OpenReportReader()
		if err == nil {
			_ = reader.Close()
			t.Fatal("missing database accepted")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing database was created: %v", err)
		}
	})

	t.Run("other schema version", func(t *testing.T) {
		manager, _ := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		if _, err := manager.db.Exec("PRAGMA user_version=11"); err != nil {
			t.Fatal(err)
		}
		if reader, err := manager.OpenReportReader(); err == nil {
			_ = reader.Close()
			t.Fatal("incompatible schema accepted")
		}
	})

	t.Run("third query waits for a slot", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		rollupUserFixture(t, manager, start, 1000, "worker", 1, false)
		first, err := reader.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		second, err := reader.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = second.Close() }()

		waiting := func(ctx context.Context, waits int64) chan error {
			result := make(chan error, 1)
			go func() {
				_, err := reader.UserUsage(ctx, start, end)
				result <- err
			}()
			deadline := time.Now().Add(4 * time.Second)
			for reader.db.Stats().WaitCount < waits {
				if time.Now().After(deadline) {
					t.Fatal("third query did not wait for a slot")
				}
				runtime.Gosched()
			}
			return result
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancelled := waiting(ctx, 1)
		cancel()
		if err := <-cancelled; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait error=%v", err)
		}
		admitted := waiting(t.Context(), 2)
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-admitted; err != nil {
			t.Fatalf("query after a slot was released: %v", err)
		}
	})

	t.Run("independent of the manager gate", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
		rollupUserFixture(t, manager, start, 1000, "worker", 1, false)
		leave := manager.dbGate.Enter()
		defer leave()
		tx, err := manager.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec("DELETE FROM user_metrics"); err != nil {
			t.Fatal(err)
		}
		if usage := reportUsage(t, reader, start, end); len(usage) != 1 {
			t.Fatalf("usage during a write=%+v, want the committed row", usage)
		}
	})

	t.Run("memory uses the gated connection", func(t *testing.T) {
		manager, reader := openReportTestDatabase(t, ":memory:")
		rollupUserFixture(t, manager, start, 1000, "worker", 1, false)
		leave := manager.dbGate.Enter()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		_, gatedErr := reader.UserUsage(ctx, start, end)
		leave() // Before any failure, because closing the manager needs the gate.
		if !errors.Is(gatedErr, context.DeadlineExceeded) {
			t.Fatalf("query behind the gate error=%v", gatedErr)
		}
		// Losing the only connection would lose the whole in-memory database.
		ctx, cancelRead := context.WithCancel(t.Context())
		err := reader.snapshot(ctx, reader.timeout, func(ctx context.Context, q rowQuerier) error {
			cancelRead()
			// database/sql would end a transaction bound to ctx in the background.
			for deadline := time.Now().Add(50 * time.Millisecond); time.Now().Before(deadline); runtime.Gosched() {
				if err := eachRow(context.Background(), q, "SELECT 1", nil, func(*sql.Rows) error { return nil }); err != nil {
					return fmt.Errorf("snapshot ended by cancellation: %w", err)
				}
			}
			return make(usageByUID).addRaw(ctx, q, start, end)
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled read error=%v", err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.UserUsage(t.Context(), start, end); !errors.Is(err, errReportReaderClosed) {
			t.Fatalf("closed memory reader error=%v", err)
		}
		reader, err = manager.OpenReportReader()
		if err != nil {
			t.Fatal(err)
		}
		rollupUserFixture(t, manager, start.Add(time.Minute), 1000, "worker", 1, false)
		if usage := reportUsage(t, reader, start, end); len(usage) != 1 || usage[0].CPUPercent.Samples != 2 {
			t.Fatalf("usage after a cancelled read=%+v", usage)
		}
	})

	t.Run("closing keeps the manager connection", func(t *testing.T) {
		path := privateTestDatabasePath(t, "metrics.db")
		manager, reader := openReportTestDatabase(t, path)
		rollupUserFixture(t, manager, start, 1000, "worker", 1, false)
		reportUsage(t, reader, start, end)
		wal, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.UserUsage(t.Context(), start, end); !errors.Is(err, errReportReaderClosed) {
			t.Fatalf("closed file reader error=%v", err)
		}
		rollupUserFixture(t, manager, start.Add(time.Minute), 1000, "worker", 1, false)
		// A separate process proves that the locks of the live connection survived too.
		if got := externalSQLiteCount(t, path); got != 2 {
			t.Fatalf("external client sees %d system rows, want 2", got)
		}
		after, err := os.Stat(path + "-wal")
		if err != nil || !os.SameFile(wal, after) {
			t.Fatalf("live WAL replaced: %v", err)
		}
	})
}

func TestOpenReportReaderDeadline(t *testing.T) {
	path := privateTestDatabasePath(t, "metrics.db")
	manager, err := NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	locked, err := sql.Open("sqlite3", path+"?_locking_mode=EXCLUSIVE")
	if err != nil {
		t.Fatal(err)
	}
	locked.SetMaxOpenConns(1)
	defer func() { _ = locked.Close() }()
	if _, err := locked.Exec("BEGIN IMMEDIATE; DELETE FROM user_metrics; COMMIT"); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	reader, err := (&DatabaseManager{dbPath: path}).OpenReportReader()
	elapsed := time.Since(began)
	if err == nil {
		_ = reader.Close()
		t.Fatal("the locked database was opened")
	}
	if t.Logf("opening failed after %s: %v", elapsed, err); elapsed > 2500*time.Millisecond {
		t.Errorf("opening took %s; a configuration reload waits for it", elapsed)
	}
}

func TestReportReaderDeadlines(t *testing.T) {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	const endless = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT COUNT(*) FROM n"
	for _, storage := range []struct {
		name         string
		path         string
		usageTimeout time.Duration
		waitTimeout  time.Duration
	}{
		{"file", privateTestDatabasePath(t, "metrics.db"), 30 * time.Second, 5 * time.Second},
		{"memory", ":memory:", 5 * time.Second, 0},
	} {
		t.Run(storage.name, func(t *testing.T) {
			manager, reader := openReportTestDatabase(t, storage.path)
			if reader.timeout != 5*time.Second || reader.usageTimeout != storage.usageTimeout || reader.waitTimeout != storage.waitTimeout {
				t.Fatalf("timeout=%s usage=%s wait=%s", reader.timeout, reader.usageTimeout, reader.waitTimeout)
			}

			statement := func(ctx context.Context, timeout time.Duration, query string) error {
				return reader.snapshot(ctx, timeout, func(ctx context.Context, q rowQuerier) error {
					return eachRow(ctx, q, query, nil, func(*sql.Rows) error { return nil })
				})
			}
			// Each caller context starts with its statement, so it ends during it.
			callerDeadline := func() error {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
				return statement(ctx, 5*time.Second, endless)
			}
			callerCancellation := func() error {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				time.AfterFunc(20*time.Millisecond, cancel)
				return statement(ctx, 5*time.Second, endless)
			}
			for _, test := range []struct {
				name    string
				err     error
				matches error // nil: none of the four
			}{
				{"own deadline", statement(t.Context(), 20*time.Millisecond, endless), ErrReportDeadline},
				{"caller deadline", callerDeadline(), context.DeadlineExceeded},
				{"caller cancellation", callerCancellation(), context.Canceled},
				{"other failure", statement(t.Context(), 5*time.Second, "SELECT * FROM absent"), nil},
			} {
				if test.err == nil {
					t.Fatalf("%s: no error", test.name)
				}
				for _, target := range []error{ErrReportDeadline, ErrReportBusy, context.DeadlineExceeded, context.Canceled} {
					if got, want := errors.Is(test.err, target), target == test.matches; got != want {
						t.Errorf("%s: error %q matches %q = %v, want %v", test.name, test.err, target, got, want)
					}
				}
			}

			queries := []struct {
				name  string
				usage bool
				run   func() error
			}{
				{"usage", true, func() error { _, err := reader.UserUsage(t.Context(), start, end); return err }},
				{"series", false, func() error {
					_, err := reader.UserSeries(t.Context(), []int{1}, SeriesMetric(metricrollup.CPUUsagePercent), start, end)
					return err
				}},
				{"host", false, func() error { _, err := reader.HostCPU(t.Context(), start, end); return err }},
				{"decisions", false, func() error { _, _, err := reader.Decisions(t.Context(), start, end, 1); return err }},
				{"processes", false, func() error {
					_, err := reader.Processes(t.Context(), processactivity.Query{})
					return err
				}},
			}
			assertQueries := func(name string, want func(usage bool) error) {
				t.Helper()
				for _, query := range queries {
					if err := query.run(); !errors.Is(err, want(query.usage)) {
						t.Errorf("%s, %s: error %v, want %v", name, query.name, err, want(query.usage))
					}
				}
			}
			// Each query applies its own deadline. An expired one stops the first statement
			// of a file database, whose wait has a separate deadline, and otherwise the wait.
			expired := ErrReportDeadline
			if reader.memory != nil {
				expired = ErrReportBusy
			}
			for _, usageExpired := range []bool{true, false} {
				reader.timeout, reader.usageTimeout = time.Nanosecond, 30*time.Second
				if usageExpired {
					reader.timeout, reader.usageTimeout = 30*time.Second, time.Nanosecond
				}
				assertQueries(fmt.Sprintf("usage expired=%v", usageExpired), func(usage bool) error {
					if usage == usageExpired {
						return expired
					}
					return nil
				})
			}

			// Behind other work no query begins, whatever its period.
			reader.timeout, reader.usageTimeout, reader.waitTimeout = 3*time.Second, 3*time.Second, 20*time.Millisecond
			var release func()
			if reader.memory != nil {
				reader.timeout, reader.usageTimeout = 20*time.Millisecond, 20*time.Millisecond
				release = manager.dbGate.Enter()
			} else {
				release = holdReportConnections(t, reader)
			}
			assertQueries("no free connection", func(bool) error { return ErrReportBusy })
			release()
			reader.timeout, reader.usageTimeout = time.Minute, time.Minute
			assertQueries("connection free again", func(bool) error { return nil })
		})
	}

	for _, storage := range []struct {
		name, path string
		shared     bool // The wait uses up the time of the statements.
	}{
		{"file waits apart", privateTestDatabasePath(t, "metrics.db"), false},
		{"memory has one timeout", ":memory:", true},
	} {
		t.Run(storage.name, func(t *testing.T) {
			manager, reader := openReportTestDatabase(t, storage.path)
			var release func()
			if storage.shared {
				release = manager.dbGate.Enter()
			} else {
				reader.waitTimeout = time.Minute
				release = holdReportConnections(t, reader)
			}
			time.AfterFunc(500*time.Millisecond, release)
			var left time.Duration
			err := reader.snapshot(t.Context(), 10*time.Second, func(ctx context.Context, _ rowQuerier) error {
				deadline, _ := ctx.Deadline()
				left = time.Until(deadline)
				return nil
			})
			if shared := left < 10*time.Second-400*time.Millisecond; err != nil || shared != storage.shared {
				t.Fatalf("statements have %s of 10s after a wait of 500ms, %v; shared must be %v", left, err, storage.shared)
			}
		})
	}
}

// holdReportConnections occupies every connection of a file reader until release.
func holdReportConnections(t *testing.T, reader *ReportReader) (release func()) {
	t.Helper()
	var held []*sql.Conn
	for range reportMaxConnections {
		conn, err := reader.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	return func() {
		for _, conn := range held {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	}
}

// TestReportLoadDoesNotBlockPersistence writes while the reader runs as many long
// queries as it admits. The rows span 28 hours of ten users, sampled every second.
func TestReportLoadDoesNotBlockPersistence(t *testing.T) {
	if testing.Short() {
		t.Skip("generates one million rows")
	}
	const users, samples, writes = 10, 100_000, 50
	const bound = time.Second
	manager, reader := openReportTestDatabase(t, privateTestDatabasePath(t, "metrics.db"))
	end := time.Now().UTC().Truncate(time.Second)
	start := end.Add(-samples * time.Second)
	insertReportUserRows(t, manager, start, time.Second, samples, users)
	uids := make([]int, users)
	for i := range uids {
		uids[i] = 1000 + i
	}

	queries := []func(context.Context) error{
		func(ctx context.Context) error {
			usage, err := reader.UserUsage(ctx, start, end)
			if err == nil && len(usage) != users {
				err = fmt.Errorf("%d users, want %d", len(usage), users)
			}
			return err
		},
		func(ctx context.Context) error {
			_, err := reader.UserSeries(ctx, uids, SeriesMetric(metricrollup.CPUUsagePercent), start, end)
			return err
		},
	}
	if len(queries) != reportMaxConnections {
		t.Fatalf("%d concurrent queries do not use all %d connections", len(queries), reportMaxConnections)
	}
	// Only the writes are timed here, so a slow machine must not end the queries.
	reader.timeout, reader.usageTimeout, reader.waitTimeout = 5*time.Minute, 5*time.Minute, 5*time.Minute
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	completed := make([]atomic.Int64, len(queries))
	failures := make(chan error, len(queries))
	for i, query := range queries {
		go func() {
			for {
				if err := query(ctx); ctx.Err() != nil {
					failures <- nil
					return
				} else if err != nil {
					failures <- err
					return
				}
				completed[i].Add(1)
			}
		}()
	}

	// The pace spreads the writes over whole queries, on a slow machine with more writes.
	pace := time.NewTicker(100 * time.Millisecond)
	defer pace.Stop()
	var slowest, total time.Duration
	count := 0
	for ; count < writes || completed[0].Load() == 0 || completed[1].Load() == 0; count++ {
		<-pace.C
		for reader.db.Stats().InUse < reportMaxConnections {
			if t.Context().Err() != nil || len(failures) > 0 {
				t.Fatalf("report load ended early: %v", <-failures)
			}
			runtime.Gosched()
		}
		at := end.Add(time.Duration(count+1) * time.Second)
		records := make([]*UserMetricsRecord, 0, users)
		for _, uid := range uids {
			records = append(records, &UserMetricsRecord{SampleEpochID: at.UnixNano(), IntervalEnd: at, Timestamp: at, UID: uid, Username: "user",
				ConfiguredCPUClass: "best_effort", CPUPointsLifecycleState: "eligible_inactive"})
		}
		system := &SystemMetricsRecord{SampleEpochID: at.UnixNano(), IntervalEnd: at, Timestamp: at, IODeviceWeightState: "disabled", IODeviceWeightMechanism: "none",
			IODeviceWeightProgrammedState: "not_attempted", IODeviceWeightReadBackState: "not_attempted", IODeviceWeightAuthorityCoverage: "unavailable",
			IODeviceWeightEffectQualificationProvenance: "none", IODeviceWeightValuesJSON: "[]", IODeviceWeightObservedDelivery: "not_measured"}
		began := time.Now()
		err := manager.WriteMetricsBatch(system, records)
		elapsed := time.Since(began)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed > bound {
			t.Errorf("write %d took %s, want at most %s", count, elapsed, bound)
		}
		slowest, total = max(slowest, elapsed), total+elapsed
	}
	stop()
	for range queries {
		if err := <-failures; err != nil {
			t.Error(err)
		}
	}
	usageRuns, seriesRuns := completed[0].Load(), completed[1].Load()
	if usageRuns == 0 || seriesRuns == 0 {
		t.Errorf("completed queries: %d usage, %d series; want both", usageRuns, seriesRuns)
	}
	t.Logf("%d writes during report queries: slowest %s, average %s; completed queries: %d usage, %d series",
		count, slowest, total/time.Duration(count), usageRuns, seriesRuns)
}

// BenchmarkReportUserUsage measures thirty days of 30-second samples on hosts with many
// users. Fifty users take about 4.3 million rows and 2 GB in TMPDIR.
func BenchmarkReportUserUsage(b *testing.B) {
	end := time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -30)
	for _, users := range []int{10, 25, 50} {
		b.Run(fmt.Sprint(users), func(b *testing.B) {
			root := b.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				b.Fatal(err)
			}
			manager, reader := openReportTestDatabase(b, root+"/metrics.db")
			insertReportUserRows(b, manager, start, 30*time.Second, 86400, users)
			for b.Loop() {
				if usage, err := reader.UserUsage(b.Context(), start, end); err != nil || len(usage) != users {
					b.Fatalf("users=%d err=%v", len(usage), err)
				}
			}
		})
	}
}

// BenchmarkReportReader measures ten users at the default 30-second interval: thirty
// days of raw rows, a year of which eleven months are compacted, and one day of that year.
func BenchmarkReportReader(b *testing.B) {
	const users = 10
	end := time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -30)
	root := b.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		b.Fatal(err)
	}
	manager, reader := openReportTestDatabase(b, root+"/metrics.db")
	insertReportUserRows(b, manager, start, 30*time.Second, 86400, users)
	decisions := make([]controlhistory.Entry, 86400)
	for i := range decisions {
		decisions[i] = controlhistory.Entry{
			Details:   controlhistory.Details{SessionID: "session", CycleID: int64(i + 1), HostCPUUsageAvailable: i%10 != 0},
			Timestamp: start.Add(time.Duration(i) * 30 * time.Second), TotalCPUUsage: float64(i % 100),
		}
	}
	insertReportDecisions(b, manager, decisions)
	uids := make([]int, users)
	for i := range uids {
		uids[i] = 1000 + i
	}
	run := func(name string, start time.Time) {
		b.Run(name+"/UserUsage", func(b *testing.B) {
			for b.Loop() {
				if usage, err := reader.UserUsage(b.Context(), start, end); err != nil || len(usage) != users {
					b.Fatalf("users=%d err=%v", len(usage), err)
				}
			}
		})
		for _, selected := range [][]int{uids[:1], uids} {
			b.Run(fmt.Sprintf("%s/UserSeries/%d", name, len(selected)), func(b *testing.B) {
				for b.Loop() {
					series, err := reader.UserSeries(b.Context(), selected, SeriesMetric(metricrollup.CPUUsagePercent), start, end)
					if err != nil || len(series[1000].Points) == 0 {
						b.Fatalf("series=%d err=%v", len(series), err)
					}
				}
			})
		}
		b.Run(name+"/HostCPU", func(b *testing.B) {
			for b.Loop() {
				if series, err := reader.HostCPU(b.Context(), start, end); err != nil || len(series.Points) == 0 {
					b.Fatalf("points=%d err=%v", len(series.Points), err)
				}
			}
		})
	}
	b.Run("30days/Decisions", func(b *testing.B) {
		for b.Loop() {
			if runs, incomplete, err := reader.Decisions(b.Context(), start, end, controlhistory.MaxQueryEntries); err != nil || incomplete || len(runs) != 1 {
				b.Fatalf("runs=%d incomplete=%v err=%v", len(runs), incomplete, err)
			}
		}
	})
	run("30days", start)
	if _, err := manager.db.Exec(`
	WITH RECURSIVE hour(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM hour WHERE n < 8040),
	     person(p) AS (SELECT 0 UNION ALL SELECT p+1 FROM person WHERE p+1 < ?),
	     metric(m) AS (VALUES('cpu_usage_percent'),('memory_usage_bytes'),('process_count'),('ram_cgroup_usage_bytes'),('unit_cpu_usage_usec_delta'),
	       ('memory_high_events_delta'),('memory_oom_kill_events_delta'),('cpu_limit_active'),('ram_limit_active'),('io_limit_active'))
	INSERT INTO metric_rollups
	SELECT strftime('%Y-%m-%dT%H:00:00Z',at,'unixepoch'),'user',1000+p,'user'||p,'','',0,m,120,120,120.0*(n%50),0,n%100,
	  strftime('%Y-%m-%d %H:00:10+00:00',at,'unixepoch'),strftime('%Y-%m-%d %H:59:40+00:00',at,'unixepoch')
	FROM (SELECT n,p,m,?-n*3600 AS at FROM hour CROSS JOIN person CROSS JOIN metric)`, users, start.Unix()); err != nil {
		b.Fatal(err)
	}
	run("365days", end.AddDate(0, 0, -365))
	run("1day", end.AddDate(0, 0, -1))
}
