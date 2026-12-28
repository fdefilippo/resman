package logging

import "time"

// SummaryInterval bounds the reporting cadence for sustained conditions.
const SummaryInterval = 5 * time.Minute

// FailureWindow tracks one serialized operation. It affects diagnostic output
// only. The caller still accounts for every failure and retries independently.
type FailureWindow struct {
	lastMessage string
	lastReport  time.Time
	failures    uint64
	suppressed  uint64
}

// Failure reports the first occurrence, a changed failure, or a periodic
// reminder. Suppressed counts cover the interval since the last report.
func (w *FailureWindow) Failure(now time.Time, message string) (report bool, suppressed uint64) {
	w.failures++
	if w.failures > 1 && message == w.lastMessage && now.Sub(w.lastReport) < SummaryInterval {
		w.suppressed++
		return false, 0
	}
	suppressed = w.suppressed
	w.lastMessage, w.lastReport, w.suppressed = message, now, 0
	return true, suppressed
}

// Recovered ends a failure episode after a verified success.
func (w *FailureWindow) Recovered() (failures, suppressed uint64) {
	failures, suppressed = w.failures, w.suppressed
	*w = FailureWindow{}
	return failures, suppressed
}
