package agent

import (
	"fmt"
	"sort"
	"strings"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/toon"
)

// Rollout is the release state of one target: a Deployment, an Argo
// Rollout, or a bare label selector. Lines are log lines fetched once for
// it (nil without --logs).
func Rollout(c Ctx, s model.Snapshot, lines []logs.Line) *toon.Doc {
	v := newView(c)
	d := toon.New()
	ref := Ref(s.Target)
	if ref == "" {
		d.Field("selector", s.Target.Selector)
	} else {
		d.Field("workload", ref)
	}
	v.header(d)
	v.status(d, s)
	v.revisions(d, s)
	v.analysis(d, s.Rollout)
	v.pods(d, s)
	v.events(d, s)
	if lines != nil {
		v.logLines(d, lines)
	}
	d.List("help", v.rolloutHints(s, lines != nil))
	return d
}

func (v *view) status(d *toon.Doc, s model.Snapshot) {
	r := s.Rollout
	if r == nil {
		return
	}
	d.Field("phase", r.Phase)
	if r.Strategy != "" {
		d.Field("strategy", r.Strategy)
	}
	if st := StepText(r); st != "" {
		d.Field("step", st)
	}
	if r.Strategy == "BlueGreen" {
		if r.PreviewHash != "" && r.PreviewHash != r.ActiveHash {
			d.Field("preview", r.PreviewHash)
		}
		if r.ActiveHash != "" {
			d.Field("active", r.ActiveHash)
		}
	}
	if r.AwaitingPromotion {
		d.Field("waiting", "for promote (kubectl argo rollouts promote)")
	} else if !r.PauseUntil.IsZero() {
		d.Field("waiting", "pause ends in "+Age(r.PauseUntil.Sub(v.Now)))
	}
	d.Field("releasing", Releasing(r))
	d.Field("ready", fmt.Sprintf("%d/%d · updated %d", r.Ready, r.Desired, r.Updated))
	if r.Message != "" {
		d.Field("message", v.text(r.Message, maxMessage))
	}
}

func (v *view) revisions(d *toon.Doc, s model.Snapshot) {
	var rows [][]any
	for _, r := range s.Revisions {
		if r.Desired == 0 && r.Current == 0 && (r.Role == model.RoleOld || r.Role == "") && !v.Full {
			continue // scaled-down history
		}
		rev := any(r.Number)
		if r.Number == 0 {
			rev = r.Hash
		}
		rows = append(rows, []any{rev, r.Role, imageTags(r.Images), fmt.Sprintf("%d/%d", r.Ready, r.Desired)})
	}
	if len(rows) > 0 {
		d.Table("revisions", []string{"rev", "role", "image", "ready"}, rows)
	}
}

func (v *view) analysis(d *toon.Doc, r *model.RolloutStatus) {
	if r == nil || len(r.Analysis) == 0 {
		return
	}
	var rows [][]any
	for _, a := range r.Analysis {
		var ms []string
		for _, m := range a.Metrics {
			s := m.Name + " " + m.Phase
			if m.Value != "" {
				s += " " + v.text(metricValue(m.Value), 32)
			}
			if m.Failed+m.Error+m.Inconclusive > 0 {
				s += fmt.Sprintf(" (failed %d, error %d)", m.Failed, m.Error+m.Inconclusive)
			}
			ms = append(ms, s)
		}
		detail := strings.Join(ms, "; ")
		if a.Message != "" && (a.Phase == "Failed" || a.Phase == "Error") {
			detail = v.text(a.Message, maxMessage)
		}
		rows = append(rows, []any{a.Name, a.Kind, a.Phase, detail})
	}
	d.Table("analysis", []string{"run", "kind", "phase", "detail"}, rows)
	if r.AnalysisLimited {
		d.Field("analysisNote", "phases only: no permission to read AnalysisRuns")
	}
}

// pods adds the aggregate line and the pods that are not healthy (all pods
// with Full).
func (v *view) pods(d *toon.Doc, s model.Snapshot) {
	var live, healthy, bad int
	var restarts int32
	var problems [][]any
	for _, p := range s.Pods {
		restarts += p.Restarts
		if p.Deleting || p.Phase == "Succeeded" {
			continue
		}
		live++
		switch {
		case p.Healthy():
			healthy++
			continue
		case model.BadStatus(p.Status):
			bad++
		}
		problems = append(problems, []any{p.Name, p.Status, v.podProblem(p)})
	}
	if len(s.Pods) == 0 {
		where := s.Target.Namespace
		if s.Target.Selector != "" {
			d.Field("pods", fmt.Sprintf("0 pods match %s in namespace %s", s.Target.Selector, where))
		} else {
			d.Field("pods", "0 pods in namespace "+where)
		}
		return
	}
	agg := fmt.Sprintf("%d · %d healthy", live, healthy)
	if bad > 0 {
		agg += fmt.Sprintf(" · %d bad", bad)
	}
	if n := live - healthy - bad; n > 0 {
		agg += fmt.Sprintf(" · %d not ready", n)
	}
	if term := len(s.Pods) - live; term > 0 {
		agg += fmt.Sprintf(" · %d terminating", term)
	}
	agg += " · " + plural(int(restarts), "%d restart", "%d restarts")
	d.Field("pods", agg)
	if len(problems) > 0 {
		d.Table("problems", []string{"pod", "status", "detail"}, capRows(v, problems, maxProblems))
	}
	if v.Full {
		var rows [][]any
		for _, p := range s.Pods {
			rows = append(rows, []any{p.Name, p.Hash, p.Status, fmt.Sprintf("%d/%d", p.Ready, p.Total), p.Restarts, Age(v.Now.Sub(p.Created))})
		}
		d.Table("allPods", []string{"pod", "hash", "status", "ready", "restarts", "age"}, rows)
	}
}

// podProblem says why a pod is not healthy: the last crash, or what a
// waiting container reports.
func (v *view) podProblem(p model.Pod) string {
	var last *model.Termination
	for _, c := range p.Containers {
		if c.Last != nil && (last == nil || c.Last.FinishedAt.After(last.FinishedAt)) {
			last = c.Last
		}
	}
	for _, c := range p.Containers {
		if c.Ready || (c.Init && (c.Started || c.Current != nil && c.Current.ExitCode == 0)) {
			continue
		}
		switch {
		case last != nil && p.Restarts > 0:
			return fmt.Sprintf("%s: %s, exit %d, %s", c.Name, last.Reason, last.ExitCode, plural(int(p.Restarts), "%d restart", "%d restarts"))
		case c.Reason != "" || c.Message != "":
			s := c.Name + ": " + c.Reason
			if c.Message != "" {
				s += ": " + c.Message
			}
			return v.text(s, maxMessage)
		case c.State == "Running":
			return c.Name + ": running, not ready"
		}
	}
	if p.Deleting {
		return "terminating"
	}
	return ""
}

// events adds a count line and the newest warnings (all events with Full).
func (v *view) events(d *toon.Doc, s model.Snapshot) {
	var warnings []model.Event
	for _, e := range s.Events {
		if e.Type == "Warning" || v.Full {
			warnings = append(warnings, e)
		}
	}
	nWarn := 0
	for _, e := range s.Events {
		if e.Type == "Warning" {
			nWarn++
		}
	}
	since := ""
	if v.EventsSince > 0 {
		since = " (since " + Age(v.EventsSince) + " before start)"
	}
	if len(s.Events) == 0 {
		d.Field("events", "0 events"+since)
		return
	}
	d.Field("events", fmt.Sprintf("%d · %s%s", len(s.Events), plural(nWarn, "%d warning", "%d warnings"), since))
	sort.SliceStable(warnings, func(i, j int) bool { return warnings[i].Time.After(warnings[j].Time) })
	var rows [][]any
	for _, e := range warnings {
		msg := v.text(e.Message, maxMessage)
		if e.Count > 1 {
			msg += fmt.Sprintf(" (x%d)", e.Count)
		}
		rows = append(rows, []any{Age(v.Now.Sub(e.Time)), e.Object, e.Reason, msg})
	}
	if len(rows) == 0 {
		return
	}
	key := "warnings"
	if v.Full {
		key = "allEvents"
	}
	d.Table(key, []string{"age", "object", "reason", "message"}, capRows(v, rows, maxEvents))
}

// logLines adds the fetched log lines, newest last.
func (v *view) logLines(d *toon.Doc, lines []logs.Line) {
	if len(lines) == 0 {
		d.Field("logs", "0 lines")
		return
	}
	lines = lastN(v, lines, maxLogLines)
	rows := make([][]any, 0, len(lines))
	for _, l := range lines {
		t := ""
		if !l.Time.IsZero() {
			t = l.Time.UTC().Format("15:04:05.000")
		}
		pod := l.Pod
		if l.Previous {
			pod += " (previous)"
		}
		rows = append(rows, []any{t, pod, v.text(l.Text, maxLogText)})
	}
	d.Table("logs", []string{"time", "pod", "text"}, rows)
	if v.Redact != nil {
		d.Field("redaction", redactionText(v.Redact))
	}
}

// lastN keeps the last n lines unless Full.
func lastN(v *view, lines []logs.Line, n int) []logs.Line {
	if v.Full || len(lines) <= n {
		return lines
	}
	v.cut = true
	return lines[len(lines)-n:]
}

func (v *view) rolloutHints(s model.Snapshot, withLogs bool) []string {
	target := Ref(s.Target)
	sub := "rollout " + target
	if target == "" {
		sub = "pods -l " + s.Target.Selector
	}
	var h []string
	bad := false
	for _, p := range s.Pods {
		if model.BadStatus(p.Status) {
			bad = true
		}
	}
	if bad && !withLogs && target != "" {
		h = append(h, v.Hint(v.Cmd("logs "+target, "--since 10m"), "for the new pods' errors and their last crash"))
	}
	if r := s.Rollout; r == nil || !r.Done() && !r.Failed() {
		h = append(h, v.Hint(v.Cmd(sub, "--wait --timeout 15m"), "to block until the release finishes"))
		h = append(h, v.Hint(strings.Replace(v.Cmd(sub, "--wait"), "-o toon", "-o events", 1), "in the background to be woken only on changes"))
	}
	if v.cut {
		h = append(h, v.Hint(v.Cmd(sub, "--full"), "for every pod, event and untruncated message"))
	}
	if len(h) == 0 {
		h = append(h, v.Hint(v.Cmd(""), "to see every workload in this namespace"))
	}
	return h
}
