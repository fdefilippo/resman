package controlhistory

import (
	"strings"
	"time"
)

// Run is a series of consecutive cycles of one session that reached the same state. Its
// Entry is the latest of them.
type Run struct {
	Entry
	FirstTimestamp time.Time // Of the oldest cycle that was read.
	Cycles         int
}

// SameState reports whether two cycles decided the same for the same reason and ended the
// same way. Measured values do not count, not even those that a reason quotes. Cycles of
// two sessions are never the same state, because nothing is known about the time between.
func (e Entry) SameState(other Entry) bool {
	return e.SessionID == other.SessionID && e.Decision == other.Decision && e.Outcome == other.Outcome &&
		e.FailedStage == other.FailedStage && e.FailureKind == other.FailureKind && e.FailureCause == other.FailureCause &&
		e.EnforcementMode == other.EnforcementMode && e.RequestedIntent == other.RequestedIntent &&
		e.AppliedAction == other.AppliedAction && e.BlockReason == other.BlockReason &&
		(e.Reason == other.Reason || withoutFigures(e.Reason) == withoutFigures(other.Reason))
}

// withoutFigures replaces every number in a reason, with the unit attached to it, by "#",
// so that "waiting 1m30s" equals "waiting 45s".
func withoutFigures(reason string) string {
	var result strings.Builder
	inWord, inFigure := false, false
	for _, r := range reason {
		digit := r >= '0' && r <= '9'
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_'
		switch {
		case inFigure && (digit || letter || r == '.' || r == '%'):
			continue
		case digit && !inWord:
			inFigure = true
			result.WriteByte('#')
			continue
		}
		inFigure = false
		inWord = letter || digit
		result.WriteRune(r)
	}
	return result.String()
}
