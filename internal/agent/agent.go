// Package agent builds what kubemon prints for AI agents (-o toon, -o events,
// the home view and the skill): small TOON documents with pre-computed
// aggregates, truncated and redacted text, and next-step hints.
//
// Builders are pure: they take model snapshots and return documents, so
// they are tested with demo data and no cluster.
package agent

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/redact"
	"github.com/seneralkan/kubemon/internal/text"
	"github.com/seneralkan/kubemon/internal/toon"
)

// Ctx is where a document comes from and how to shape it.
type Ctx struct {
	Context   string // kubeconfig context name
	Cluster   string // API server host
	Namespace string
	// Carry are the flags repeated in every suggested command so it points
	// at the same cluster and namespace, e.g. "-n payments --context kind-x".
	Carry string
	Full  bool // no row or length caps
	// Fields adds optional columns to list views (home, app).
	Fields []string
	Now    time.Time
	// Redact masks secrets in untrusted text; nil means no redaction.
	Redact *redact.Redactor
	// EventsSince is how far back events reach, for the "warnings" line.
	EventsSince time.Duration
}

// Caps on untrusted text and rows (lifted by Full).
const (
	maxMessage  = 300
	maxEvents   = 5
	maxProblems = 10
	maxLogText  = 300
	maxLogLines = 20
)

// view tracks whether anything was cut, so the --full hint shows only then.
type view struct {
	Ctx
	cut bool
}

func newView(c Ctx) *view {
	if c.Now.IsZero() {
		c.Now = time.Now()
	}
	return &view{Ctx: c}
}

// text cleans untrusted text: control characters out, secrets masked, then
// cut to n characters unless Full.
func (v *view) text(s string, n int) string {
	s = v.Redact.Redact(text.Sanitize(s))
	if v.Full {
		return s
	}
	s, cut := text.Truncate(s, n)
	v.cut = v.cut || cut
	return s
}

// capRows keeps the first n rows unless Full, noting a cut.
func capRows[T any](v *view, rows []T, n int) []T {
	if v.Full || len(rows) <= n {
		return rows
	}
	v.cut = true
	return rows[:n]
}

// header adds the context, cluster and namespace lines: every agent-facing
// document names where it points.
func (v *view) header(d *toon.Doc) {
	if v.Context != "" {
		d.Field("context", v.Context)
	}
	if v.Cluster != "" {
		d.Field("cluster", v.Cluster)
	}
	d.Field("namespace", v.Namespace)
}

// Cmd is a complete kubemon command carrying the context flags: Cmd("rollout
// ro/x", "--wait") is "kubemon rollout ro/x -n ns -o toon --wait".
func (c Ctx) Cmd(sub string, extra ...string) string {
	parts := []string{"kubemon"}
	if sub != "" {
		parts = append(parts, sub)
	}
	if c.Carry != "" {
		parts = append(parts, c.Carry)
	}
	parts = append(parts, "-o toon")
	parts = append(parts, extra...)
	return strings.Join(parts, " ")
}

// Hint is "Run `<command>` <why>".
func (c Ctx) Hint(cmd, why string) string {
	s := "Run `" + cmd + "`"
	if why != "" {
		s += " " + why
	}
	return s
}

// Ref is the kubemon target of a workload: "ro/checkout", "deploy/api".
func Ref(t model.Target) string {
	if t.Kind == "" {
		return ""
	}
	return model.ShortKind(t.Kind) + "/" + t.Name
}

// Age formats a duration coarsely, like kubectl's AGE column.
func Age(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		m, s := int(d.Minutes()), int(d.Seconds())%60
		if s == 0 || m >= 10 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm%02ds", m, s)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// Duration formats a run time: "4m12s", "38s", "1h2m".
func Duration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// Releasing reports whether a release is under way: not Healthy, a spec the
// controller has not observed yet, or a Rollout whose newest revision is not
// the stable one.
func Releasing(r *model.RolloutStatus) bool {
	if r == nil {
		return false
	}
	return r.Phase != model.PhaseHealthy ||
		r.ObservedGeneration < r.Generation ||
		(r.Kind == "Rollout" && r.CurrentHash != "" && r.StableHash != "" && r.CurrentHash != r.StableHash)
}

// StepText is "2/5 pause: 30s · weight 20%" for a canary, "" otherwise.
func StepText(r *model.RolloutStatus) string {
	if r == nil || r.TotalSteps == 0 {
		return ""
	}
	s := fmt.Sprintf("%d/%d", min(r.CurrentStep+1, r.TotalSteps), r.TotalSteps)
	if r.StepDesc != "" && r.CurrentStep < r.TotalSteps {
		s += " " + r.StepDesc
	}
	return s + fmt.Sprintf(" · weight %d%%", r.Weight)
}

// imageTag drops the registry path: "reg.io/team/app:v1" → "app:v1".
func imageTag(image string) string {
	name := image[strings.LastIndex(image, "/")+1:]
	if i := strings.Index(name, "@"); i >= 0 {
		digest := strings.TrimPrefix(name[i+1:], "sha256:")
		if len(digest) > 12 {
			digest = digest[:12]
		}
		return name[:i] + "@" + digest
	}
	if !strings.Contains(name, ":") {
		return name + ":latest"
	}
	return name
}

func imageTags(images []string) string {
	tags := make([]string, len(images))
	for i, img := range images {
		tags[i] = imageTag(img)
	}
	return strings.Join(tags, " ")
}

// metricValue unwraps a single-element vector and keeps 4 significant digits.
func metricValue(v string) string {
	if f, ok := model.MetricNumber(v); ok {
		return strconv.FormatFloat(f, 'g', 4, 64)
	}
	return v
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf(one, n)
	}
	return fmt.Sprintf(many, n)
}
