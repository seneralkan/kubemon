package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/seneralkan/kubemon/internal/model"
)

// maxOverviewRows bounds the workload rows of the app overview; more scroll.
const maxOverviewRows = 8

// setApp takes a new app snapshot: the selection follows the top row unless
// the user pinned one that still exists.
func (m *tuiModel) setApp(a model.AppSnapshot) {
	if m.app == nil {
		m.overview = true // arrows select a workload from the start
		m.trackers = map[string]*eventTracker{}
	}
	m.app = &a
	for _, w := range a.Workloads {
		t := m.trackers[w.Summary.Key]
		if t == nil {
			t = &eventTracker{}
			m.trackers[w.Summary.Key] = t
		}
		t.observe(w.Snapshot.Events)
	}
	m.owner = podOwners(m.owner, a)
	m.reselect()
}

// reselect applies follow or pinned mode to the current app snapshot.
func (m *tuiModel) reselect() {
	key := m.selected
	if m.app.Workload(key) == nil {
		m.pinned = false // the pinned workload is gone
	}
	if !m.pinned {
		key = ""
		if len(m.app.Workloads) > 0 {
			key = m.app.Workloads[0].Summary.Key
		}
	}
	m.selectKey(key)
}

// selectKey shows workload key below the overview.
func (m *tuiModel) selectKey(key string) {
	if key != m.selected {
		m.selected = key
		m.scroll, m.hscroll = [3]int{}, [3]int{}
		if m.onSelect != nil {
			m.onSelect(key)
		}
	}
	m.snap = nil
	if w := m.app.Workload(key); w != nil {
		m.snap = &w.Snapshot
	}
}

// selectBy moves the selection dir rows and pins it.
func (m *tuiModel) selectBy(dir int) {
	if m.app == nil || len(m.app.Workloads) == 0 {
		return
	}
	i := m.selectedIndex()
	i = min(max(i+dir, 0), len(m.app.Workloads)-1)
	m.pinned = true
	m.selectKey(m.app.Workloads[i].Summary.Key)
}

func (m *tuiModel) selectedIndex() int {
	for i, w := range m.app.Workloads {
		if w.Summary.Key == m.selected {
			return i
		}
	}
	return 0
}

// nextFocus cycles focus through the panels, and the overview when watching an app.
func (m *tuiModel) nextFocus() {
	if m.snap == nil {
		return
	}
	n := len(m.panels())
	switch {
	case m.app == nil:
		m.focus = (m.focus + 1) % n
	case m.overview:
		m.overview, m.focus = false, 0
	case m.focus == n-1:
		m.overview = true
	default:
		m.focus++
	}
}

// top is everything above the panels: the app overview, then the header of
// the selected target.
func (m *tuiModel) top() []string {
	var out []string
	if m.app != nil {
		out = m.overviewBox()
	}
	if m.snap != nil {
		out = append(out, m.header()...)
	}
	return out
}

// overviewBox has one row per workload of the app, the selected one marked.
func (m *tuiModel) overviewBox() []string {
	a := m.app
	inner := m.innerWidth()
	title := strings.Join(nonEmpty(styleBold.Render("kubemon"), "app "+a.App+" in "+a.Namespace), " ")
	if a.MatchedBy != "" {
		title += " " + styleDim.Render("· "+a.MatchedBy)
	}
	right := phaseBadge(a.Phase)

	n := len(a.Workloads)
	sel := m.selectedIndex()
	start := 0
	if n > maxOverviewRows {
		start = min(max(sel-maxOverviewRows/2, 0), n-maxOverviewRows)
		title += styleDim.Render(fmt.Sprintf(" · %d–%d of %d", start+1, start+maxOverviewRows, n))
	}
	end := min(start+maxOverviewRows, n)

	cells := make([][]string, 0, end-start)
	for _, w := range a.Workloads[start:end] {
		s := w.Summary
		restarts := ""
		if s.Restarts > 0 {
			restarts = fmt.Sprintf("↻%d", s.Restarts)
		}
		cells = append(cells, []string{workloadRef(s), s.Phase, s.State, fmt.Sprintf("%d/%d", s.Ready, s.Desired), restarts})
	}
	align(cells)
	var lines []string
	for i, w := range a.Workloads[start:end] {
		s, c := w.Summary, cells[i]
		mark := "  "
		if s.Key == m.selected {
			mark = styleBold.Foreground(colorFocus).Render("▸ ")
		}
		dot := " "
		if s.Changed {
			dot = styleCyan.Render("●")
		}
		name := styleDim.Render(c[0])
		if s.Attention() {
			name = styleBold.Render(c[0])
		}
		phase := lipgloss.NewStyle().Foreground(phaseColor(s.Phase)).Render(c[1])
		ready := styleGreen
		if s.Ready < s.Desired {
			ready = styleYellow
		}
		row := mark + dot + " " + name + "  " + phase + "  " + c[2] + "  " + ready.Render(c[3]) + "  " + styleYellow.Render(c[4])
		if s.Problem != "" {
			st := styleYellow
			if s.Severity >= model.SeverityBad {
				st = styleRed
			}
			row += "  " + st.Render(sanitize(s.Problem))
		}
		lines = append(lines, row)
	}
	if n == 0 {
		lines = append(lines, styleYellow.Render("no workloads"))
	}
	for _, note := range a.Notes {
		lines = append(lines, styleDim.Render("note: "+sanitize(note)))
	}
	accent := phaseColor(a.Phase)
	if m.overview {
		accent = colorFocus
	}
	return box(title, right, lines, inner, accent)
}

// summary is what the TUI prints when it exits.
func (m *tuiModel) summary() []string {
	if m.app == nil {
		return []string{summary(m.snap, m.events.warnings)}
	}
	var out []string
	for _, w := range m.app.Workloads {
		warnings := 0
		if t := m.trackers[w.Summary.Key]; t != nil {
			warnings = t.warnings
		}
		s := w.Snapshot
		out = append(out, summary(&s, warnings))
	}
	return append(out, appSummaryText(*m.app))
}
