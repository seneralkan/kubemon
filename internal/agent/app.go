package agent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/toon"
)

// AppFields are the optional columns of the app and home workload lists.
var AppFields = []string{"restarts", "problem", "changed", "changedAt"}

// App is every workload of an ArgoCD app, one row each, the ones that need
// attention first. Lines are log lines fetched once (nil without --logs).
func App(c Ctx, a model.AppSnapshot, lines []logs.Line) *toon.Doc {
	v := newView(c)
	d := toon.New().Field("app", a.App)
	v.header(d)
	if a.MatchedBy != "" {
		d.Field("matchedBy", a.MatchedBy)
	}
	d.Field("phase", a.Phase)
	if len(a.Workloads) == 0 {
		d.Field("workloads", "0 Deployments or Rollouts of app "+a.App+" in namespace "+v.Namespace)
	} else {
		d.Field("summary", appSummary(a))
		sums := make([]model.WorkloadSummary, len(a.Workloads))
		for i, w := range a.Workloads {
			sums[i] = w.Summary
		}
		v.workloadTable(d, sums)
	}
	if len(a.Notes) > 0 {
		notes := make([]string, len(a.Notes))
		for i, n := range a.Notes {
			notes[i] = v.text(n, maxMessage)
		}
		d.List("notes", notes)
	}
	if lines != nil {
		v.logLines(d, lines)
	}
	d.List("help", v.appHints(a))
	return d
}

// appSummary is "3/4 Healthy · 2 releasing · 1 broken".
func appSummary(a model.AppSnapshot) string {
	var healthy, releasing, broken int
	for _, w := range a.Workloads {
		s := w.Summary
		if s.Phase == model.PhaseHealthy {
			healthy++
		}
		if s.Severity == model.SeverityBad {
			broken++
		}
		if Releasing(w.Snapshot.Rollout) {
			releasing++
		}
	}
	parts := []string{fmt.Sprintf("%d/%d Healthy", healthy, len(a.Workloads))}
	if releasing > 0 {
		parts = append(parts, fmt.Sprintf("%d releasing", releasing))
	}
	if broken > 0 {
		parts = append(parts, fmt.Sprintf("%d broken", broken))
	}
	return strings.Join(parts, " · ")
}

// workloadTable lists workloads as {workload,phase,ready,state} plus any
// requested Fields.
func (v *view) workloadTable(d *toon.Doc, ws []model.WorkloadSummary) {
	fields := []string{"workload", "phase", "ready", "state"}
	var extra []string
	for _, f := range v.Fields {
		if slices.Contains(AppFields, f) && !slices.Contains(extra, f) {
			extra = append(extra, f)
		}
	}
	fields = append(fields, extra...)
	rows := make([][]any, 0, len(ws))
	for _, w := range ws {
		state := w.State
		if w.Problem != "" && (w.Severity == model.SeverityBad || state == "") {
			state = w.Problem
		}
		row := []any{model.ShortKind(w.Kind) + "/" + w.Name, w.Phase, fmt.Sprintf("%d/%d", w.Ready, w.Desired), v.text(state, 120)}
		for _, f := range extra {
			switch f {
			case "restarts":
				row = append(row, w.Restarts)
			case "problem":
				row = append(row, v.text(w.Problem, 120))
			case "changed":
				row = append(row, w.Changed)
			case "changedAt":
				at := ""
				if !w.ChangedAt.IsZero() {
					at = Age(v.Now.Sub(w.ChangedAt)) + " ago"
				}
				row = append(row, at)
			}
		}
		rows = append(rows, row)
	}
	d.Table("workloads", fields, rows)
}

func (v *view) appHints(a model.AppSnapshot) []string {
	var h []string
	for _, w := range a.Workloads {
		if w.Summary.Attention() {
			ref := model.ShortKind(w.Summary.Kind) + "/" + w.Summary.Name
			h = append(h, v.Hint(v.Cmd("rollout "+ref), "for "+ref+"'s pods, events and analysis"))
			break
		}
	}
	if len(h) == 0 && len(a.Workloads) > 0 {
		h = append(h, v.Hint(v.Cmd("rollout <workload>"), "for one workload's pods, events and analysis"))
	}
	if done, failed := a.Outcome(); !done && !failed {
		h = append(h, v.Hint(v.Cmd("app "+a.App, "--wait --timeout 15m"), "to block until every workload is Healthy"))
	}
	if v.cut {
		h = append(h, v.Hint(v.Cmd("app "+a.App, "--full"), "for untruncated text"))
	}
	return h
}
