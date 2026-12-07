package ui

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
)

// plainApp prints the timeline of every workload of an app, each line
// prefixed with its workload ("[ro/web]"), plus app-wide lines.
type plainApp struct {
	w     io.Writer
	now   func() time.Time
	last  *model.AppSnapshot
	per   map[string]*plain // per workload key
	owner map[string]string // pod name → workload key
}

func newPlainApp(w io.Writer, now func() time.Time) *plainApp {
	return &plainApp{w: w, now: now, per: map[string]*plain{}}
}

func (p *plainApp) printf(t time.Time, format string, args ...any) {
	if t.IsZero() {
		t = p.now()
	}
	fmt.Fprintf(p.w, "%s %s\n", t.Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (p *plainApp) snapshot(a model.AppSnapshot) {
	if p.last == nil {
		p.printf(a.Time, "%s", appHeaderText(a))
		for _, n := range a.Notes {
			p.printf(a.Time, "note: %s", n)
		}
	} else {
		if p.last.Phase != a.Phase {
			p.printf(a.Time, "app phase %s → %s", p.last.Phase, a.Phase)
		}
		old := map[string]bool{}
		for _, n := range p.last.Notes {
			old[n] = true
		}
		for _, n := range a.Notes {
			if !old[n] {
				p.printf(a.Time, "note: %s", n)
			}
		}
	}

	current := map[string]bool{}
	for _, w := range a.Workloads {
		key := w.Summary.Key
		current[key] = true
		wp := p.per[key]
		if wp == nil {
			if p.last != nil {
				p.printf(a.Time, "workload added: %s", key)
			}
			wp = newPlain(p.w, p.now)
			wp.prefix = "[" + workloadRef(w.Summary) + "] "
			p.per[key] = wp
		}
		wp.snapshot(w.Snapshot)
	}
	if p.last != nil {
		for _, w := range p.last.Workloads {
			if key := w.Summary.Key; !current[key] {
				p.printf(a.Time, "workload removed: %s", key)
				delete(p.per, key)
			}
		}
	}
	p.owner = podOwners(p.owner, a)
	p.last = &a
}

func (p *plainApp) log(l logs.Line) {
	lp := plain{w: p.w, now: p.now}
	if key := p.owner[l.Pod]; key != "" {
		kind, name, _ := strings.Cut(key, "/")
		lp.prefix = "[" + model.ShortKind(kind) + "/" + name + "] "
	}
	lp.log(l)
}

func (p *plainApp) final() {
	if p.last == nil {
		p.printf(p.now(), "final: no data received")
		return
	}
	for _, w := range p.last.Workloads {
		warnings := 0
		if wp := p.per[w.Summary.Key]; wp != nil {
			warnings = wp.events.warnings
		}
		s := w.Snapshot
		p.printf(p.now(), "%s", summary(&s, warnings))
	}
	p.printf(p.now(), "%s", appSummaryText(*p.last))
}

// workloadRef is "ro/web" or "deploy/api".
func workloadRef(s model.WorkloadSummary) string { return model.ShortKind(s.Kind) + "/" + s.Name }

// appHeaderText is "app shop in prod · Progressing · 4 workloads · matched by label ...".
func appHeaderText(a model.AppSnapshot) string {
	return strings.Join(nonEmpty(
		fmt.Sprintf("app %s in %s", a.App, a.Namespace),
		a.Phase,
		plural(len(a.Workloads), "workload"),
		prefixed("matched by ", a.MatchedBy),
	), " · ")
}

// appSummaryText is "final app shop: Degraded · 3/4 Healthy · worst deploy/consumer CrashLoopBackOff (1 pod)".
func appSummaryText(a model.AppSnapshot) string {
	healthy := 0
	var worst *model.WorkloadSummary // the most severe, first in display order
	for i, w := range a.Workloads {
		if w.Summary.Phase == model.PhaseHealthy {
			healthy++
		}
		if s := &a.Workloads[i].Summary; s.Severity > model.SeverityOK && (worst == nil || s.Severity > worst.Severity) {
			worst = s
		}
	}
	worstText := ""
	if worst != nil {
		worstText = "worst " + workloadRef(*worst) + " " + strings.Join(nonEmpty(worst.Phase, worst.Problem), ", ")
	}
	return strings.Join(nonEmpty(
		fmt.Sprintf("final app %s: %s", a.App, a.Phase),
		fmt.Sprintf("%d/%d Healthy", healthy, len(a.Workloads)),
		worstText,
	), " · ")
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}
