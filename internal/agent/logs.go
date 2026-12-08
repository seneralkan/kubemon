package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/text"
	"github.com/seneralkan/kubemon/internal/toon"
)

// LogQuery describes a `kubemon logs` call for its document.
type LogQuery struct {
	Workload string // "ro/checkout", or "" for a selector
	Selector string
	Pods     int    // pods read
	PodsNote string // "of revision 7 (new)"
	Window   string // "since 10m", "after cursor"
	Grep     string
	Cursor   string // next cursor
	Limit    int    // top groups (0 = 10)
	Errors   []string
}

const maxGroupText = 200

// Logs is the summary-first log view: per-pod level counts, repeated lines
// grouped, the latest lines, and a cursor for the next call. Text is
// sanitized and redacted before it is grouped.
func Logs(c Ctx, q LogQuery, lines []logs.Line) *toon.Doc {
	v := newView(c)
	d := toon.New()
	if q.Workload != "" {
		d.Field("workload", q.Workload)
	} else {
		d.Field("selector", q.Selector)
	}
	v.header(d)
	pods := plural(q.Pods, "%d pod", "%d pods")
	if q.PodsNote != "" {
		pods += " " + q.PodsNote
	}
	d.Field("pods", pods)
	d.Field("window", q.Window)
	if q.Grep != "" {
		d.Field("grep", q.Grep)
	}

	// Clean every line once; the redaction count covers all of them.
	clean := make([]logs.Line, len(lines))
	for i, l := range lines {
		l.Text = v.Redact.Redact(text.Sanitize(l.Text))
		clean[i] = l
	}
	d.Field("redaction", redactionText(v.Redact))
	for _, e := range q.Errors {
		d.Field("warning", v.text(e, maxMessage))
	}

	if len(clean) == 0 {
		what := "0 lines"
		if q.Grep != "" {
			what = "0 matching lines"
		}
		if strings.HasPrefix(q.Window, "after") {
			d.Field("lines", what+" after the cursor")
		} else {
			d.Field("lines", fmt.Sprintf("%s from %s %s", what, pods, q.Window))
		}
	} else {
		d.Field("lines", len(clean))
		v.levels(d, clean)
		v.top(d, clean, cmp.Or(q.Limit, 10))
		v.latest(d, clean)
	}
	if q.Cursor != "" {
		d.Field("cursor", q.Cursor)
	}
	d.List("help", v.logHints(q))
	return d
}

func (v *view) levels(d *toon.Doc, lines []logs.Line) {
	type counts struct{ errs, warns, all int }
	per := map[string]*counts{}
	var order []string
	for _, l := range lines {
		c := per[l.Pod]
		if c == nil {
			c = &counts{}
			per[l.Pod] = c
			order = append(order, l.Pod)
		}
		c.all++
		switch logs.Level(l.Text) {
		case logs.LevelError:
			c.errs++
		case logs.LevelWarn:
			c.warns++
		}
	}
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(per[b].errs, per[a].errs) })
	rows := make([][]any, 0, len(order))
	for _, p := range order {
		c := per[p]
		rows = append(rows, []any{p, c.errs, c.warns, c.all})
	}
	d.Table("levels", []string{"pod", "errors", "warnings", "lines"}, rows)
}

// top groups lines by their normalized text, most frequent first. Lines
// with an error or warning level come first among equals.
func (v *view) top(d *toon.Doc, lines []logs.Line, limit int) {
	type group struct {
		msg         string
		count       int
		first, last int
		level       string
	}
	idx := map[string]*group{}
	var groups []*group
	for i, l := range lines {
		k := logs.Normalize(l.Text)
		g := idx[k]
		if g == nil {
			g = &group{msg: k, first: i, level: logs.Level(l.Text)}
			idx[k] = g
			groups = append(groups, g)
		}
		g.count++
		g.last = i
	}
	rank := func(level string) int {
		switch level {
		case logs.LevelError:
			return 2
		case logs.LevelWarn:
			return 1
		}
		return 0
	}
	slices.SortStableFunc(groups, func(a, b *group) int {
		if c := cmp.Compare(b.count, a.count); c != 0 {
			return c
		}
		return cmp.Compare(rank(b.level), rank(a.level))
	})
	if !v.Full && len(groups) > limit {
		groups = groups[:limit]
		v.cut = true
	}
	rows := make([][]any, 0, len(groups))
	for _, g := range groups {
		first, last := lines[g.first].Time, lines[g.last].Time
		rows = append(rows, []any{v.text(g.msg, maxGroupText), g.count, Age(v.Now.Sub(first)) + " ago", Age(v.Now.Sub(last)) + " ago"})
	}
	d.Table("top", []string{"msg", "count", "first", "last"}, rows)
}

func (v *view) latest(d *toon.Doc, lines []logs.Line) {
	lines = lastN(v, lines, maxLogLines)
	rows := make([][]any, 0, len(lines))
	for _, l := range lines {
		pod := l.Pod
		if l.Previous {
			pod += " (previous)"
		}
		rows = append(rows, []any{l.Time.UTC().Format("15:04:05.000"), pod, v.text(l.Text, maxLogText)})
	}
	d.Table("latest", []string{"time", "pod", "text"}, rows)
}

func (v *view) logHints(q LogQuery) []string {
	sub := "logs " + q.Workload
	if q.Workload == "" {
		sub = "logs -l " + q.Selector
	}
	var h []string
	if q.Cursor != "" {
		h = append(h, v.Hint(v.Cmd(sub, "--after <cursor>"), "for lines after this call"))
	}
	if v.cut {
		h = append(h, v.Hint(v.Cmd(sub, "--grep '<regexp>' --full"), "to see every matching line"))
	} else if q.Grep == "" {
		h = append(h, v.Hint(v.Cmd(sub, "--grep '<regexp>'"), "to keep only matching lines"))
	}
	if q.Workload != "" {
		h = append(h, v.Hint(v.Cmd("rollout "+q.Workload), "for the release state, pods and events"))
	}
	return h
}
