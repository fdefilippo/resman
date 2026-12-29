package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/fdefilippo/resman/database"
	"github.com/fdefilippo/resman/internal/controlhistory"
	"github.com/fdefilippo/resman/internal/processactivity"
	"github.com/fdefilippo/resman/internal/reportapi"
)

// openReportReader opens the read-only view of an active metrics database. After
// a failure the live report keeps working and the next reload tries again. The
// caller holds reportGate.
func (a *App) openReportReader() {
	if a.dbManager == nil || a.reportReader.Load() != nil {
		return
	}
	reader, err := a.dbManager.OpenReportReader()
	if err != nil {
		a.logger.Error("Report history is unavailable until a configuration reload can open it", "error", err)
		return
	}
	a.reportReader.Store(reader)
}

// closeReportReader refuses new history queries. The caller holds reportGate.
func (a *App) closeReportReader() error {
	if reader := a.reportReader.Swap(nil); reader != nil {
		return reader.Close()
	}
	return nil
}

// reportHistory returns the open reader, or the reason why there is none.
func (a *App) reportHistory() (*database.ReportReader, error) {
	if reader := a.reportReader.Load(); reader != nil {
		return reader, nil
	}
	if !a.databaseRequested {
		return nil, reportapi.ErrHistoryDisabled
	}
	return nil, fmt.Errorf("%w: the metrics database is not open for reading", reportapi.ErrHistoryUnavailable)
}

func (a *App) reportHistoryState() reportapi.HistoryState {
	_, err := a.reportHistory()
	switch {
	case err == nil:
		return reportapi.HistoryAvailable
	case errors.Is(err, reportapi.ErrHistoryDisabled):
		return reportapi.HistoryDisabled
	default:
		return reportapi.HistoryUnavailable
	}
}

// queryHistory runs one query on the open reader and names the errors with a
// remedy. The report socket answers every other error as unavailable history.
func queryHistory[T any](a *App, query func(*database.ReportReader) (T, error)) (T, error) {
	reader, err := a.reportHistory()
	if err != nil {
		var zero T
		return zero, err
	}
	result, err := query(reader)
	switch {
	case errors.Is(err, database.ErrReportDeadline):
		err = fmt.Errorf("%w: %w", reportapi.ErrHistoryTooLarge, err)
	case errors.Is(err, database.ErrReportBusy):
		err = fmt.Errorf("%w: %w", reportapi.ErrHistoryUnavailable, err)
	}
	return result, err
}

func (s *reportSource) Usage(ctx context.Context, period reportapi.Range) (reportapi.Usage, error) {
	users, err := queryHistory(s.app, func(reader *database.ReportReader) ([]database.UserUsage, error) {
		return reader.UserUsage(ctx, period.Start, period.End)
	})
	if err != nil {
		return reportapi.Usage{}, err
	}
	usage := reportapi.Usage{Range: period, TotalUsers: len(users), Truncated: len(users) > reportapi.MaxRows}
	if usage.Truncated {
		for _, user := range users {
			usage.TopCPU.Consider(user.UID, user.Username, reportapi.Aggregate(user.CPUPercent))
		}
		users = users[:reportapi.MaxRows]
	}
	usage.Users = make([]reportapi.UserUsage, 0, len(users))
	for _, user := range users {
		usage.Users = append(usage.Users, reportapi.UserUsage{
			UID:         user.UID,
			Username:    user.Username,
			CPUPercent:  reportapi.Aggregate(user.CPUPercent),
			MemoryBytes: reportapi.Aggregate(user.MemoryBytes),
			Processes:   reportapi.Aggregate(user.Processes),
			CPULimited:  reportapi.Aggregate(user.CPULimited),
			RAMLimited:  reportapi.Aggregate(user.RAMLimited),
			IOLimited:   reportapi.Aggregate(user.IOLimited),
		})
	}
	return usage, nil
}

func (s *reportSource) UserSeries(ctx context.Context, uids []int, metric reportapi.SeriesMetric, period reportapi.Range) (reportapi.UserSeries, error) {
	series, err := queryHistory(s.app, func(reader *database.ReportReader) (map[int]database.Series, error) {
		return reader.UserSeries(ctx, uids, database.SeriesMetric(metric), period.Start, period.End)
	})
	if err != nil {
		return reportapi.UserSeries{}, err
	}
	result := reportapi.UserSeries{Range: period, Users: make(map[int]reportapi.Series, len(series))}
	for uid, user := range series {
		result.Users[uid] = reportSeries(user)
	}
	return result, nil
}

func (s *reportSource) HostCPU(ctx context.Context, period reportapi.Range) (reportapi.HostCPU, error) {
	series, err := queryHistory(s.app, func(reader *database.ReportReader) (database.Series, error) {
		return reader.HostCPU(ctx, period.Start, period.End)
	})
	if err != nil {
		return reportapi.HostCPU{}, err
	}
	return reportapi.HostCPU{Range: period, Series: reportSeries(series)}, nil
}

func reportSeries(series database.Series) reportapi.Series {
	points := make([]reportapi.Point, 0, len(series.Points))
	for _, point := range series.Points {
		points = append(points, reportapi.Point{Start: point.Start, Value: reportapi.Aggregate(point.Value)})
	}
	return reportapi.Series{Bucket: series.Bucket, Points: points}
}

func (s *reportSource) Decisions(ctx context.Context, period reportapi.Range, limit int) (reportapi.Decisions, error) {
	incomplete := false
	runs, err := queryHistory(s.app, func(reader *database.ReportReader) (runs []controlhistory.Run, err error) {
		runs, incomplete, err = reader.Decisions(ctx, period.Start, period.End, limit)
		return runs, err
	})
	if err != nil {
		return reportapi.Decisions{}, err
	}
	result := reportapi.Decisions{Range: period, LimitReached: incomplete, Decisions: make([]reportapi.Decision, 0, len(runs))}
	for _, entry := range runs {
		result.Decisions = append(result.Decisions, reportapi.Decision{
			Cycles:          entry.Cycles,
			FirstFinishedAt: entry.FirstTimestamp,

			SessionID:  entry.SessionID,
			CycleID:    entry.CycleID,
			StartedAt:  entry.StartedAt,
			FinishedAt: entry.Timestamp,
			DurationMs: entry.DurationMs,
			Trigger:    entry.Trigger,

			Outcome:      string(entry.Outcome),
			FailedStage:  entry.FailedStage,
			FailureKind:  entry.FailureKind,
			FailureCause: entry.FailureCause,
			Decision:     entry.Decision,
			Reason:       entry.Reason,

			EnforcementMode: entry.EnforcementMode,
			RequestedIntent: entry.RequestedIntent,
			AppliedAction:   entry.AppliedAction,
			BlockReason:     entry.BlockReason,

			HostCPUPercent: knownIf(entry.HostCPUUsageAvailable, entry.TotalCPUUsage),
			// The first cycle after a start stores zero here, because it has no earlier
			// sample to compare with. An entry does not tell this from an idle host, but
			// that cycle has no host CPU use either.
			EligibleCPUPercent: knownIf(entry.SampleAvailable && entry.HostCPUUsageAvailable, entry.CPUEligibleCPUUsage),
			ObservedUsers:      knownIf(entry.SampleAvailable, entry.ObservedUsersCount),
			CPULimitedUsers:    entry.CPUActivelyLimitedUsersCount,
			CPULimitsActive:    entry.CPULimitsActive,
		})
	}
	return result, nil
}

func (s *reportSource) Processes(ctx context.Context, query reportapi.ProcessQuery) (reportapi.Processes, error) {
	entries, err := queryHistory(s.app, func(reader *database.ReportReader) ([]processactivity.Entry, error) {
		return reader.Processes(ctx, processactivity.Query{MinRuntimeSeconds: query.MinRuntime.Seconds(), Limit: query.Limit})
	})
	if err != nil {
		return reportapi.Processes{}, err
	}
	result := reportapi.Processes{LimitReached: len(entries) >= query.Limit, Processes: make([]reportapi.Process, 0, len(entries))}
	for _, entry := range entries {
		result.Processes = append(result.Processes, reportapi.Process{
			BootID:            entry.BootID,
			PID:               entry.PID,
			StartTicks:        entry.StartTicks,
			UID:               entry.UID,
			Executable:        knownIf(entry.ExecutableAvailable, entry.Executable),
			ExecutableChanges: entry.ExecutableChanges,
			FirstObservedAt:   entry.FirstObservedAt,
			ActivitySince:     entry.ActivitySince,
			LastSeenAt:        entry.LastSeenAt,
			RuntimeSeconds:    knownIf(entry.RuntimeAvailable, entry.RuntimeSeconds),
			Samples:           entry.Samples,
			GapCount:          entry.GapCount,

			AverageCPUPercent:    knownIf(entry.CPUAverageAvailable, entry.AverageCPUPercent),
			CPUCoveredSeconds:    entry.CPUCoveredWallSeconds,
			MemorySource:         string(entry.MemorySource),
			MemoryBytes:          knownIf(entry.MemoryAvailable, entry.MemoryBytes),
			AverageMemoryBytes:   knownIf(entry.MemoryAverageAvailable, entry.AverageMemoryBytes),
			MemoryCoveredSeconds: entry.MemoryCoveredSeconds,
		})
	}
	return result, nil
}
