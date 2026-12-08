package agent

import (
	"fmt"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
)

// Change types, shared by the --wait timeline and the -o events stream.
const (
	ChangePhase    = "phase"
	ChangeStep     = "step"
	ChangeRevision = "revision"
	ChangePod      = "pod"
	ChangeAnalysis = "analysis"
)

// Change is one meaningful difference between two snapshots.
type Change struct {
	At       time.Time
	Type     string
	Workload string // "ro/checkout", "app/shop", or a selector
	Pod      string // for pod changes
	Text     string // one line for the timeline
	// Data are the type's fields for the event stream, in order.
	Data []KV
}

// KV is an ordered key/value pair.
type KV struct {
	K string
	V any
}

type workloadState struct {
	phase    string
	step     int
	weight   int32
	awaiting bool
	hash     string
	pods     map[string]string // pod → status
	runs     map[string]string // AnalysisRun → phase
}

// Differ turns a series of snapshots into changes. The first snapshot of a
// workload yields its phase (from "") and any pod that is already broken.
type Differ struct {
	seen map[string]*workloadState
	app  string // last app phase
}

// NewDiffer returns an empty differ.
func NewDiffer() *Differ { return &Differ{seen: map[string]*workloadState{}} }

// Snapshot diffs one target.
func (d *Differ) Snapshot(s model.Snapshot, at time.Time) []Change {
	name := Ref(s.Target)
	if name == "" {
		name = "selector " + s.Target.Selector
	}
	return d.diff(name, s, at)
}

// App diffs every workload of an app, plus the app's own phase.
func (d *Differ) App(a model.AppSnapshot, at time.Time) []Change {
	var out []Change
	if a.Phase != d.app {
		out = append(out, Change{At: at, Type: ChangePhase, Workload: "app/" + a.App,
			Text: phaseText("app "+a.App, d.app, a.Phase, ""),
			Data: []KV{{"from", d.app}, {"to", a.Phase}}})
		d.app = a.Phase
	}
	for _, w := range a.Workloads {
		out = append(out, d.diff(model.ShortKind(w.Summary.Kind)+"/"+w.Summary.Name, w.Snapshot, at)...)
	}
	return out
}

func phaseText(who, from, to, msg string) string {
	s := who + " " + to
	if from != "" {
		s = who + " " + from + " → " + to
	}
	if msg != "" {
		s += ": " + msg
	}
	return s
}

func (d *Differ) diff(name string, s model.Snapshot, at time.Time) []Change {
	st := d.seen[name]
	first := st == nil
	if first {
		st = &workloadState{pods: map[string]string{}, runs: map[string]string{}}
		d.seen[name] = st
	}
	var out []Change
	add := func(c Change) {
		c.At, c.Workload = at, name
		out = append(out, c)
	}

	if r := s.Rollout; r != nil {
		if r.Phase != st.phase {
			msg := ""
			if r.Failed() {
				msg = r.Message
			}
			add(Change{Type: ChangePhase, Text: phaseText(name, st.phase, r.Phase, msg),
				Data: []KV{{"from", st.phase}, {"to", r.Phase}, {"message", msg}}})
			st.phase = r.Phase
		}
		if !first && r.CurrentHash != "" && r.CurrentHash != st.hash {
			img := ""
			for _, rev := range s.Revisions {
				if rev.Hash == r.CurrentHash {
					img = imageTags(rev.Images)
				}
			}
			add(Change{Type: ChangeRevision, Text: fmt.Sprintf("%s new revision %s %s", name, r.CurrentHash, img),
				Data: []KV{{"hash", r.CurrentHash}, {"image", img}}})
		}
		st.hash = r.CurrentHash
		if r.TotalSteps > 0 && (r.CurrentStep != st.step || r.Weight != st.weight) && !first {
			add(Change{Type: ChangeStep, Text: name + " step " + StepText(r),
				Data: []KV{{"step", min(r.CurrentStep+1, r.TotalSteps)}, {"of", r.TotalSteps}, {"weight", r.Weight}}})
		}
		st.step, st.weight = r.CurrentStep, r.Weight
		if r.AwaitingPromotion != st.awaiting {
			if r.AwaitingPromotion {
				add(Change{Type: ChangeStep, Text: name + " waiting for promote",
					Data: []KV{{"awaitingPromotion", true}}})
			}
			st.awaiting = r.AwaitingPromotion
		}
		for _, a := range r.Analysis {
			if st.runs[a.Name] == a.Phase {
				continue
			}
			st.runs[a.Name] = a.Phase
			worst, value := worstMetric(a)
			text := fmt.Sprintf("%s analysis %s %s", name, a.Name, a.Phase)
			if worst != "" {
				text += " · " + worst + " " + value
			}
			add(Change{Type: ChangeAnalysis, Text: text,
				Data: []KV{{"name", a.Name}, {"kind", a.Kind}, {"phase", a.Phase}, {"metric", worst}, {"value", value}}})
		}
	}

	live := map[string]bool{}
	for _, p := range s.Pods {
		live[p.Name] = true
		prev := st.pods[p.Name]
		st.pods[p.Name] = p.Status
		if p.Status == prev || !model.BadStatus(p.Status) {
			continue
		}
		reason := ""
		for _, c := range p.Containers {
			if c.Last != nil {
				reason = fmt.Sprintf("%s, exit %d", c.Last.Reason, c.Last.ExitCode)
			}
		}
		text := fmt.Sprintf("pod %s %s", p.Name, p.Status)
		if reason != "" {
			text += " (" + reason + ")"
		}
		add(Change{Type: ChangePod, Pod: p.Name, Text: text,
			Data: []KV{{"pod", p.Name}, {"status", p.Status}, {"reason", reason}, {"restarts", p.Restarts}}})
	}
	for p := range st.pods {
		if !live[p] {
			delete(st.pods, p)
		}
	}
	return out
}

// worstMetric names the metric that decided the run: the first failed or
// errored one, else the first.
func worstMetric(a model.Analysis) (name, value string) {
	for _, m := range a.Metrics {
		if m.Phase == "Failed" || m.Phase == "Error" || m.Failed > 0 {
			return m.Name, metricValue(m.Value)
		}
	}
	if len(a.Metrics) > 0 {
		return a.Metrics[0].Name, metricValue(a.Metrics[0].Value)
	}
	return "", ""
}

// Timeline keeps the changes of a --wait run for its final document.
type Timeline struct {
	Start   time.Time
	Max     int // entries kept (0 = 20)
	entries []Change
	dropped int
}

// Add records changes, dropping the oldest beyond Max.
func (t *Timeline) Add(cs ...Change) {
	max := t.Max
	if max == 0 {
		max = 20
	}
	for _, c := range cs {
		t.entries = append(t.entries, c)
		if len(t.entries) > max {
			t.entries = t.entries[1:]
			t.dropped++
		}
	}
}

// Rows are {at,change} rows, at relative to Start.
func (t *Timeline) Rows() [][]any {
	var rows [][]any
	if t.dropped > 0 {
		rows = append(rows, []any{"", fmt.Sprintf("… %d earlier changes", t.dropped)})
	}
	for _, c := range t.entries {
		rows = append(rows, []any{Duration(c.At.Sub(t.Start)), c.Text})
	}
	return rows
}
