package ui

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
)

// logCap is how many log lines the TUI keeps.
const logCap = 500

// logLinger is how long the feeder waits to batch log lines into one message:
// bubbletea renders the view after every message.
const logLinger = 50 * time.Millisecond

// Panels, in tab order.
const (
	panelPods = iota
	panelEvents
	panelLogs
)

// Messages fed into the TUI.
type (
	snapMsg     model.Snapshot
	appMsg      model.AppSnapshot
	logMsg      logs.Line
	logBatchMsg []logs.Line
	tickMsg     time.Time
	doneMsg     struct{} // input ended: quit
)

var (
	styleBold   = lipgloss.NewStyle().Bold(true)
	styleDim    = lipgloss.NewStyle().Faint(true)
	styleGreen  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleYellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	styleRed    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	podPalette  = []lipgloss.Color{"6", "5", "4", "2", "3", "14", "13", "12"}
)

func sevStyle(s severity) lipgloss.Style {
	switch s {
	case sevOK:
		return styleGreen
	case sevWarn:
		return styleYellow
	default:
		return styleRed
	}
}

func runTUI(ctx context.Context, o Options, in Input) error {
	m := newTUI(o.ShowLogs, time.Now())
	m.onSelect = o.OnSelect
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithOutput(o.Out))

	// The feeder stops when ctx ends (after flushing the pending snapshot) or
	// when the program exits; p.Send is a no-op once the program is gone.
	feedCtx, stop := context.WithCancel(ctx)
	fed := make(chan struct{})
	go func() {
		defer close(fed)
		batch := func(b []logs.Line) { p.Send(logBatchMsg(b)) }
		if in.Apps != nil {
			pump(feedCtx, in.Apps, in.Logs, func(a model.AppSnapshot) { p.Send(appMsg(a)) }, batch, logLinger)
		} else {
			pump(feedCtx, in.Snapshots, in.Logs, func(s model.Snapshot) { p.Send(snapMsg(s)) }, batch, logLinger)
		}
		p.Send(doneMsg{})
	}()
	final, err := p.Run()
	stop()
	<-fed

	if m, ok := final.(*tuiModel); ok {
		for _, line := range m.summary() {
			fmt.Fprintln(o.Out, line)
		}
	}
	if errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

type tuiModel struct {
	showLogs bool
	start    time.Time
	now      time.Time
	snap     *model.Snapshot
	events   eventTracker
	logs     []logEntry // ring buffer of the last logCap lines
	width    int
	height   int
	focus    int
	scroll   [3]int // lines away from the panel's anchor: top for pods, newest (bottom) for events and logs
	hscroll  [3]int // columns the panel is shifted left
	warnOnly bool
	wrap     bool // wrap long event and log lines instead of cutting them at the edge

	// Watching an app: snap is the selected workload's snapshot.
	app      *model.AppSnapshot
	selected string                   // workload key
	pinned   bool                     // the user picked it; else follow the top row
	overview bool                     // the overview has focus: ↑/↓ select
	trackers map[string]*eventTracker // per workload, for warning counts
	owner    map[string]string        // pod name → workload key
	onSelect func(key string)
}

// logEntry is a log line with its rendering, styled once on arrival, and its
// rows when wrapped to wrapW columns, cached until the width changes.
type logEntry struct {
	logs.Line
	workload string // key of the pod's workload when watching an app
	view     string
	wrapped  []string
	wrapW    int
}

func newTUI(showLogs bool, start time.Time) *tuiModel {
	return &tuiModel{showLogs: showLogs, start: start, now: start}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *tuiModel) Init() tea.Cmd { return tick() }

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case snapMsg:
		s := model.Snapshot(msg)
		m.snap = &s
		m.events.observe(s.Events)
	case appMsg:
		m.setApp(model.AppSnapshot(msg))
	case logMsg:
		m.addLogs(logs.Line(msg))
	case logBatchMsg:
		m.addLogs(msg...)
	case tickMsg:
		m.now = time.Time(msg)
		return m, tick()
	case doneMsg:
		return m, tea.Quit
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		return m, m.key(msg.String())
	}
	return m, nil
}

func (m *tuiModel) addLogs(ls ...logs.Line) {
	for _, l := range ls[max(len(ls)-logCap, 0):] {
		m.logs = append(m.logs, logEntry{Line: l, workload: m.owner[l.Pod], view: logRows(l, 0)[0]})
	}
	if len(m.logs) > logCap {
		m.logs = m.logs[len(m.logs)-logCap:]
	}
}

func (m *tuiModel) key(k string) tea.Cmd {
	switch k {
	case "q", "ctrl+c":
		return tea.Quit
	case "tab":
		m.nextFocus()
	case "[":
		m.selectBy(-1)
	case "]":
		m.selectBy(1)
	case "f":
		if m.app != nil {
			m.pinned = !m.pinned
			m.reselect()
		}
	case "e":
		m.warnOnly = !m.warnOnly
		m.scroll[panelEvents] = 0
	case "w":
		m.wrap = !m.wrap
		m.scroll[panelEvents], m.scroll[panelLogs] = 0, 0 // rows change: back to the tail
	case "left", "h":
		m.panBy(-1)
	case "right", "l":
		m.panBy(1)
	case "up", "k":
		if m.overview {
			m.selectBy(-1)
		} else {
			m.scrollBy(-1, false)
		}
	case "down", "j":
		if m.overview {
			m.selectBy(1)
		} else {
			m.scrollBy(1, false)
		}
	case "pgup":
		m.scrollBy(-1, true)
	case "pgdown":
		m.scrollBy(1, true)
	}
	return nil
}

// scrollBy moves the focused panel by dir lines, or by dir pages.
func (m *tuiModel) scrollBy(dir int, page bool) {
	if m.snap == nil {
		return
	}
	ps := m.panels()
	h := m.heights(len(m.top()), ps)[m.focus]
	p := ps[m.focus]
	if page {
		dir *= max(1, h-1)
	}
	if p.fromBottom {
		dir = -dir
	}
	m.scroll[m.focus] = min(max(m.scroll[m.focus]+dir, 0), max(p.n-h, 0))
}

// panBy shifts the focused panel dir steps sideways, no further than its
// widest visible line needs. Wrapped panels have nothing to the right.
func (m *tuiModel) panBy(dir int) {
	if m.snap == nil || m.wrapped(m.focus) {
		return
	}
	ps := m.panels()
	p, h := ps[m.focus], m.heights(len(m.top()), ps)[m.focus]
	start, end := window(p, h, m.scroll[m.focus])
	step := max(m.width/4, 8)
	m.hscroll[m.focus] = min(max(m.hscroll[m.focus]+dir*step, 0), panLimit(p.render(start, end), m.innerWidth()))
}

// panLimit is how far lines can shift left: until the widest one ends at the
// right edge.
func panLimit(lines []string, width int) int {
	widest := 0
	for _, l := range lines {
		widest = max(widest, ansi.StringWidth(l))
	}
	return max(widest-width, 0)
}

// wrapped reports whether panel i wraps its lines.
func (m *tuiModel) wrapped(i int) bool { return m.wrapWidth() > 0 && i != panelPods }

// wrapWidth is the width events and logs wrap at, or 0 when they don't.
func (m *tuiModel) wrapWidth() int {
	if m.wrap {
		return m.innerWidth()
	}
	return 0
}

// window is the range of lines panel p shows in h rows, scroll lines away
// from its anchor.
func window(p panel, h, scroll int) (start, end int) {
	start = min(scroll, max(p.n-h, 0))
	if p.fromBottom {
		start = max(p.n-h-start, 0)
	}
	return start, min(start+h, p.n)
}

// panel is a scrollable list of n lines; only the visible ones are rendered.
type panel struct {
	title      string
	n          int
	render     func(start, end int) []string
	fromBottom bool // newest at the bottom: follow the tail by default
}

func (m *tuiModel) View() string {
	if m.snap == nil && m.app == nil {
		return "kubemon: waiting for the first snapshot…"
	}
	out := m.top()
	if m.snap == nil { // an app without workloads
		return m.fit(append(out, styleDim.Render(m.footer())))
	}
	inner := m.innerWidth()
	ps := m.panels()
	hs := m.heights(len(out), ps)
	for i, p := range ps {
		n, h := p.n, hs[i]
		start, end := window(p, h, m.scroll[i])
		lines := p.render(start, end)
		pan := 0
		if !m.wrapped(i) && inner > 0 {
			pan = min(m.hscroll[i], panLimit(lines, inner))
		}
		if pan > 0 {
			for j := range lines {
				lines[j] = ansi.TruncateLeft(lines[j], pan, "")
			}
		}

		title := p.title
		if n > h {
			title += fmt.Sprintf(" · %d–%d of %d", start+1, end, n)
		}
		if pan > 0 {
			title += fmt.Sprintf(" · col %d", pan+1)
		}
		accent := colorDim
		if i == m.focus && !m.overview {
			accent, title = colorFocus, styleBold.Foreground(colorFocus).Render("▸ "+title)
		} else {
			title = styleDim.Render(title)
		}
		out = append(out, box(title, "", lines, inner, accent)...)
	}
	out = append(out, styleDim.Render(m.footer()))
	return m.fit(out)
}

func (m *tuiModel) footer() string {
	keys := "tab focus · ↑/↓ pgup/pgdn scroll · ←/→ pan · w wrap · e warnings only · q quit"
	if m.app != nil {
		mode := "following"
		if m.pinned {
			mode = "pinned"
		}
		keys = "[/] workload · f " + mode + " · " + keys
	}
	return keys
}

// fit cuts the view to the terminal.
func (m *tuiModel) fit(out []string) string {
	if m.height > 0 && len(out) > m.height {
		out = out[:m.height]
	}
	if m.width > 0 {
		fit := lipgloss.NewStyle().MaxWidth(m.width)
		for i := range out {
			out[i] = fit.Render(out[i])
		}
	}
	return strings.Join(out, "\n")
}

// innerWidth is the width inside a box's border and padding, or 0 before the
// terminal size is known.
func (m *tuiModel) innerWidth() int {
	if m.width <= 0 {
		return 0
	}
	return max(m.width-4, 10)
}

// heights splits the rows left under the header between the panels: each gets
// an equal share, and rows a panel does not need go to the others in order.
func (m *tuiModel) heights(headerRows int, ps []panel) []int {
	hs := make([]int, len(ps))
	if m.height <= 0 {
		for i, p := range ps {
			hs[i] = p.n
		}
		return hs
	}
	avail := max(m.height-headerRows-2*len(ps)-1, 0) // panel borders and footer
	share := avail / len(ps)
	for i, p := range ps {
		hs[i] = min(p.n, share)
		avail -= hs[i]
	}
	for i, p := range ps {
		more := min(p.n-hs[i], avail)
		hs[i] += more
		avail -= more
	}
	return hs
}

// header is the release at a glance, framed in the phase's color: the step
// timeline, where traffic goes, the analysis runs and the revisions.
func (m *tuiModel) header() []string {
	s := m.snap
	inner := m.innerWidth()
	elapsed := m.now.Sub(m.start).Truncate(time.Second)
	title := strings.Join(nonEmpty(styleBold.Render("kubemon"), targetText(s.Target)), " ")
	right := styleDim.Render("elapsed " + elapsed.String())
	accent := colorDim
	var lines []string
	if r := s.Rollout; r != nil {
		title += " " + styleDim.Render("·") + " " + r.Strategy
		right = phaseBadge(r.Phase) + " " + right
		accent = phaseColor(r.Phase)
		lines = m.rolloutLines(s, inner)
	} else {
		ready, total := 0, 0
		for _, p := range s.Pods {
			if !p.Deleting {
				total++
				if p.Healthy() {
					ready++
				}
			}
		}
		lines = append(lines, fmt.Sprintf("%d/%d pods ready", ready, total))
	}
	return box(title, right, append(lines, revisionLines(s)...), inner, accent)
}

func (m *tuiModel) rolloutLines(s *model.Snapshot, width int) []string {
	r := s.Rollout
	var lines []string
	if tl := stepTimeline(r, width); tl != "" {
		lines = append(lines, tl)
	}
	var prog []string
	if st := stepText(r); st != "" {
		prog = append(prog, st)
	}
	if isCanary(r) {
		prog = append(prog, fmt.Sprintf("weight %d%%", r.Weight))
	}
	if r.Paused {
		prog = append(prog, styleYellow.Render(strings.Join(nonEmpty("paused", pauseText(r, m.now)), ", ")))
	}
	if len(prog) > 0 {
		lines = append(lines, strings.Join(prog, " · "))
	}
	if b := trafficBar(r, width); b != "" {
		lines = append(lines, b)
	}
	lines = append(lines, routeLines(s)...)
	lines = append(lines, scaleDownLines(s.Revisions, m.now)...)
	if h := promoteHint(s); h != "" {
		lines = append(lines, styleDim.Render(h))
	}
	if r.Message != "" {
		style := styleYellow
		switch {
		case r.Phase == model.PhaseHealthy:
			style = styleDim
		case r.Failed():
			style = styleRed
		}
		lines = append(lines, style.Render(sanitize(r.Message)))
	}
	for _, a := range r.Analysis {
		lines = append(lines, analysisCard(a)...)
	}
	if r.AnalysisLimited {
		lines = append(lines, styleDim.Render(analysisLimitedText))
	}
	return lines
}

// revisionLines lists the visible revisions with a dot per pod.
func revisionLines(s *model.Snapshot) []string {
	byHash := map[string][]model.Pod{}
	for _, p := range s.Pods {
		byHash[p.Hash] = append(byHash[p.Hash], p)
	}
	var rows [][]string
	var revs []model.Revision
	for _, r := range s.Revisions {
		if visibleRevision(r) {
			revs = append(revs, r)
			rows = append(rows, []string{r.Role, shortHash(r.Hash), revNumber(r), imageTags(r.Images), fmt.Sprintf("%d/%d", r.Ready, r.Desired)})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	lines := []string{styleDim.Render("REVISIONS")}
	align(rows)
	for i, r := range revs {
		ready := styleYellow
		if r.Ready == r.Desired {
			ready = styleGreen
		}
		c := rows[i]
		lines = append(lines, styleBold.Render(c[0])+"  "+c[1]+"  "+c[2]+"  "+c[3]+"  "+ready.Render(c[4])+"  "+podDots(byHash[r.Hash]))
	}
	return lines
}

func phaseBadge(phase string) string {
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(phaseColor(phase)).Padding(0, 1).Render(phase)
}

func revNumber(r model.Revision) string {
	if r.Number == 0 {
		return ""
	}
	return fmt.Sprintf("#%d", r.Number)
}

func (m *tuiModel) panels() []panel {
	pods, evs := m.podRows(), m.visibleEvents()
	ps := []panel{
		{title: fmt.Sprintf("PODS %d", len(m.snap.Pods)), n: len(pods), render: func(a, b int) []string { return renderPodRows(pods[a:b]) }},
		{title: "EVENTS", n: len(evs), render: func(a, b int) []string { return renderEvents(evs[a:b], 0) }, fromBottom: true},
	}
	shown := m.shownLogs()
	if m.showLogs {
		ps = append(ps, panel{title: "LOGS", n: len(shown), render: func(a, b int) []string { return renderLogs(shown[a:b]) }, fromBottom: true})
	}
	// Wrapped, an event or log line takes a row count known only once it is
	// wrapped: wrap them all, and scroll over rows.
	if w := m.wrapWidth(); w > 0 {
		ps[panelEvents] = rowsPanel("EVENTS", renderEvents(evs, w))
		if m.showLogs {
			ps[panelLogs] = rowsPanel("LOGS", wrappedLogs(shown, w))
		}
	}
	if m.warnOnly {
		ps[panelEvents].title += " (warnings only)"
	}
	return ps
}

// rowsPanel is a tail-following panel over rendered rows.
func rowsPanel(title string, rows []string) panel {
	return panel{title: title, n: len(rows), render: func(a, b int) []string { return rows[a:b] }, fromBottom: true}
}

// shownLogs are the log lines the logs panel shows: all of them, or those of
// the selected workload when watching an app.
func (m *tuiModel) shownLogs() []*logEntry {
	out := make([]*logEntry, 0, len(m.logs))
	for i := range m.logs {
		if e := &m.logs[i]; m.app == nil || e.workload == m.selected {
			out = append(out, e)
		}
	}
	return out
}

// wrappedLogs is every log line wrapped to width columns.
func wrappedLogs(entries []*logEntry, width int) []string {
	var rows []string
	for _, e := range entries {
		if e.wrapW != width {
			e.wrapped, e.wrapW = logRows(e.Line, width), width
		}
		rows = append(rows, e.wrapped...)
	}
	return rows
}

// podRow is one unstyled line of the pods panel: a revision group heading
// (group), a pod (cells), or why the pod above is not ready (why).
type podRow struct {
	group string
	dots  string // the group's pods, one dot each
	cells []string
	pod   model.Pod
	why   string
}

// podRows groups pods under their revision, newest revision first.
func (m *tuiModel) podRows() []podRow {
	s := m.snap
	type group struct {
		title string
		pods  []model.Pod
	}
	byHash := map[string][]model.Pod{}
	for _, p := range s.Pods {
		byHash[p.Hash] = append(byHash[p.Hash], p)
	}
	var groups []group
	for _, r := range s.Revisions {
		if pods := byHash[r.Hash]; len(pods) > 0 {
			groups = append(groups, group{strings.Join(nonEmpty(r.Role, shortHash(r.Hash), revNumber(r)), " "), pods})
			delete(byHash, r.Hash)
		}
	}
	var other []model.Pod
	for _, p := range s.Pods {
		if _, ok := byHash[p.Hash]; ok {
			other = append(other, p)
		}
	}
	if len(other) > 0 {
		groups = append(groups, group{"other", other})
	}

	var rows []podRow
	var cells [][]string
	for _, g := range groups {
		rows = append(rows, podRow{group: g.title, dots: podDots(g.pods)})
		for _, p := range g.pods {
			c := []string{p.Name, p.Status, fmt.Sprintf("%d/%d", p.Ready, p.Total), restartText(p, m.now), since(p.Created, m.now), p.Node}
			cells = append(cells, c)
			rows = append(rows, podRow{cells: c, pod: p})
			if !p.Healthy() && !p.Deleting {
				if why := m.why(p); why != "" {
					rows = append(rows, podRow{why: why})
				}
			}
		}
	}
	align(cells) // in place: rows share the cell slices
	return rows
}

func renderPodRows(rows []podRow) []string {
	lines := make([]string, len(rows))
	for i, r := range rows {
		switch c := r.cells; {
		case c != nil:
			restarts := c[3]
			if r.pod.Restarts > 0 {
				restarts = styleYellow.Render(restarts)
			}
			lines[i] = "  " + podDot(r.pod) + " " + c[0] + "  " + sevStyle(podSeverity(r.pod)).Render(c[1]) + "  " + c[2] + "  " + restarts + "  " + c[4] + "  " + styleDim.Render(c[5])
		case r.why != "":
			lines[i] = styleDim.Render("    └ " + r.why)
		default:
			lines[i] = styleDim.Render("── "+r.group) + "  " + r.dots
		}
	}
	return lines
}

// why explains a not-ready pod: its first problematic container, or else the
// latest warning event about it (e.g. FailedScheduling for a Pending pod).
func (m *tuiModel) why(p model.Pod) string {
	if s := problem(p); s != "" {
		return s
	}
	evs := m.snap.Events
	for i := len(evs) - 1; i >= 0; i-- {
		if e := evs[i]; e.Type == "Warning" && e.Object == "Pod/"+p.Name {
			return strings.Join(nonEmpty(e.Reason, sanitize(e.Message)), ": ")
		}
	}
	return ""
}

func (m *tuiModel) visibleEvents() []model.Event {
	if !m.warnOnly {
		return m.snap.Events
	}
	var evs []model.Event
	for _, e := range m.snap.Events {
		if e.Type == "Warning" {
			evs = append(evs, e)
		}
	}
	return evs
}

// renderEvents renders events one line each, or wrapped to width columns.
func renderEvents(evs []model.Event, width int) []string {
	var lines []string
	for _, e := range evs {
		ts, icon := e.Time.Format("15:04:05"), eventIcon(e)
		rows := wrapRows(ts+" "+icon+" "+eventText(e), width)
		if e.Type == "Warning" {
			rows = styleRows(rows, styleRed)
		} else if p := ts + " " + icon; strings.HasPrefix(rows[0], p) {
			rows[0] = styleDim.Render(ts) + " " + styleCyan.Render(icon) + rows[0][len(p):]
		}
		lines = append(lines, rows...)
	}
	return lines
}

func renderLogs(entries []*logEntry) []string {
	lines := make([]string, len(entries))
	for i, l := range entries {
		lines[i] = l.view
	}
	return lines
}

// logRows styles a log line for the logs panel: one row, or wrapped to width
// columns. Each row is styled on its own, so it renders alone when the rows
// before it are scrolled away.
func logRows(l logs.Line, width int) []string {
	text := sanitize(l.Text)
	prefix := "[" + l.Pod + "/" + l.Container + "]"
	if l.Err { // Text is "logs unavailable: <why>"
		return styleRows(wrapRows("! "+prefix+" "+text, width), styleRed)
	}
	if l.Previous {
		return styleRows(wrapRows(prefix+" (previous) "+text, width), styleDim)
	}
	rows := wrapRows(prefix+" "+text, width)
	n := min(len(prefix), len(rows[0])) // pod and container names are ASCII
	rest := rows[0][n:]
	if st, ok := levelStyle(text); ok {
		rest = st.Render(rest)
		styleRows(rows[1:], st)
	}
	rows[0] = lipgloss.NewStyle().Foreground(podColor(l.Pod)).Render(rows[0][:n]) + rest
	return rows
}

// wrapRows cuts unstyled text into rows of width columns; width 0 is one row.
func wrapRows(text string, width int) []string {
	if width <= 0 {
		return []string{text}
	}
	return strings.Split(ansi.Hardwrap(text, width, true), "\n")
}

func styleRows(rows []string, st lipgloss.Style) []string {
	for i, r := range rows {
		rows[i] = st.Render(r)
	}
	return rows
}

func podColor(pod string) lipgloss.Color {
	h := fnv.New32a()
	h.Write([]byte(pod))
	return podPalette[h.Sum32()%uint32(len(podPalette))]
}

// align pads every cell to its column's width, in place.
func align(rows [][]string) {
	var w []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(w) {
				w = append(w, 0)
			}
			w[i] = max(w[i], lipgloss.Width(c))
		}
	}
	for _, r := range rows {
		for i, c := range r {
			r[i] = c + strings.Repeat(" ", w[i]-lipgloss.Width(c))
		}
	}
}
