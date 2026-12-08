package agent

import (
	"time"

	"github.com/seneralkan/kubemon/internal/toon"
)

// Outcomes of a --wait run, with their exit codes.
const (
	OutcomeHealthy = "healthy" // exit 0
	OutcomeFailed  = "failed"  // exit 1
	OutcomeTimeout = "timeout" // exit 2
	OutcomeStopped = "stopped" // exit 2
	OutcomeCapped  = "capped"  // exit 2: -o events hit its duration cap
	OutcomeError   = "error"   // exit 3
)

// Final is the single document a --wait run prints: its outcome and exit
// code, how long it took, what changed on the way, then the last state
// (body, without its hints) and the hints.
func Final(outcome string, exit int, took time.Duration, body *toon.Doc, tl *Timeline, failed [][]any, help []string) *toon.Doc {
	d := toon.New().
		Field("outcome", outcome).
		Field("exit", exit).
		Field("duration", Duration(took))
	if len(failed) > 0 {
		d.Table("failed", []string{"workload", "phase", "reason"}, failed)
	}
	if tl != nil {
		if rows := tl.Rows(); len(rows) > 0 {
			d.Table("timeline", []string{"at", "change"}, rows)
		} else {
			d.Field("timeline", "no changes while waiting")
		}
	}
	d.Append(body.Without("help"))
	if len(help) > 0 {
		d.List("help", help)
	}
	return d
}
