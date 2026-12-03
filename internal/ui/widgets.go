package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/seneralkan/kubemon/internal/model"
)

// Glyphs are single-column in Western terminals; emoji are avoided because
// terminals disagree on their width.
var (
	colorDim   = lipgloss.Color("8")
	colorFocus = lipgloss.Color("6")
	styleCyan  = lipgloss.NewStyle().Foreground(colorFocus)
)

// box frames lines in a rounded border with title on the top edge at the left
// and right at the right. Lines are cut or padded to inner columns; inner 0
// sizes the box to its content.
func box(title, right string, lines []string, inner int, accent lipgloss.Color) []string {
	if inner <= 0 {
		inner = ansi.StringWidth(title) + ansi.StringWidth(right) + 6
		for _, l := range lines {
			inner = max(inner, ansi.StringWidth(l))
		}
	}
	b := lipgloss.NewStyle().Foreground(accent)
	head, tail := " "+title+" ", ""
	if right != "" {
		tail = " " + right + " "
	}
	if inner-ansi.StringWidth(head)-ansi.StringWidth(tail) < 1 {
		tail = "" // no room: the title matters more
	}
	head = ansi.Truncate(head, inner-1, "… ")
	fill := inner - ansi.StringWidth(head) - ansi.StringWidth(tail)

	out := make([]string, 0, len(lines)+2)
	out = append(out, b.Render("╭─")+head+b.Render(strings.Repeat("─", fill))+tail+b.Render("─╮"))
	side := b.Render("│")
	for _, l := range lines {
		l = ansi.Truncate(l, inner, "")
		out = append(out, side+" "+l+strings.Repeat(" ", inner-ansi.StringWidth(l))+" "+side)
	}
	return append(out, b.Render("╰"+strings.Repeat("─", inner+2)+"╯"))
}

func phaseColor(phase string) lipgloss.Color {
	switch phase {
	case model.PhaseHealthy:
		return "2"
	case model.PhaseProgressing, model.PhasePaused:
		return "3"
	case model.PhaseDegraded, model.PhaseAborted:
		return "1"
	}
	return "7"
}

// stepLabel shortens a canary step for the timeline: "setWeight: 20" → "20%".
func stepLabel(desc string) string {
	switch {
	case strings.HasPrefix(desc, "setWeight: "):
		return strings.TrimPrefix(desc, "setWeight: ") + "%"
	case strings.HasPrefix(desc, "pause: "):
		return "‖ " + strings.TrimPrefix(desc, "pause: ")
	case strings.HasPrefix(desc, "pause"):
		return "‖ promote"
	case strings.HasPrefix(desc, "analysis"):
		return "analysis"
	case strings.HasPrefix(desc, "experiment"):
		return "experiment"
	case strings.HasPrefix(desc, "setCanaryScale"):
		return "scale"
	}
	return desc
}

// stepTimeline draws the canary steps: done ●, current ◉, upcoming ○. Labels
// are dropped (but the current one) when they don't fit in width.
func stepTimeline(r *model.RolloutStatus, width int) string {
	if len(r.Steps) == 0 {
		return ""
	}
	current := styleBold.Foreground(lipgloss.Color("3"))
	if r.Failed() {
		current = styleBold.Foreground(lipgloss.Color("1"))
	}
	draw := func(labels bool) string {
		parts := make([]string, len(r.Steps))
		for i, d := range r.Steps {
			glyph, st := "○", styleDim
			switch {
			case i < r.CurrentStep:
				glyph, st = "●", styleGreen
			case i == r.CurrentStep:
				glyph, st = "◉", current
			}
			if labels || i == r.CurrentStep {
				glyph += " " + stepLabel(d)
			}
			parts[i] = st.Render(glyph)
		}
		return strings.Join(parts, styleDim.Render(" ─ "))
	}
	for _, labels := range []bool{true, false} {
		if s := draw(labels); width <= 0 || ansi.StringWidth(s) <= width {
			return s
		}
	}
	return ""
}

// pauseText counts down a timed pause: "resumes in 12s".
func pauseText(r *model.RolloutStatus, now time.Time) string {
	if !r.Paused || r.PauseUntil.IsZero() {
		return ""
	}
	if left := r.PauseUntil.Sub(now); left > 0 {
		return "resumes in " + left.Round(time.Second).String()
	}
	return "resuming"
}

// trafficBar shows where traffic goes: the canary weight against stable, or
// for a Deployment how many replicas are updated.
func trafficBar(r *model.RolloutStatus, width int) string {
	switch {
	case r.Strategy == "BlueGreen":
		return ""
	case isCanary(r):
		w := int(min(max(r.Weight, 0), 100))
		left, right := fmt.Sprintf("canary %3d%% ", w), fmt.Sprintf(" %d%% stable", 100-w)
		n := barWidth(width, left+right)
		return styleCyan.Render(left) + bar(w, 100, n, styleCyan, styleGreen) + styleGreen.Render(right)
	case r.Desired > 0:
		left, right := "updated ", fmt.Sprintf(" %d/%d · %d ready", r.Updated, r.Desired, r.Ready)
		return left + bar(int(r.Updated), int(r.Desired), barWidth(width, left+right), styleCyan, styleDim) + right
	}
	return ""
}

func barWidth(width int, text string) int {
	if width <= 0 {
		return 30
	}
	return min(max(width-ansi.StringWidth(text), 10), 40)
}

// bar is n cells: the part of_ total filled with █, the rest with ░.
func bar(part, total, n int, filled, empty lipgloss.Style) string {
	f := 0
	if total > 0 {
		f = min((part*n+total/2)/total, n)
		if part > 0 && f == 0 {
			f = 1 // any traffic at all shows
		}
	}
	return filled.Render(strings.Repeat("█", f)) + empty.Render(strings.Repeat("░", n-f))
}

// analysisCard is an AnalysisRun with one row per metric: state, latest value,
// a sparkline of its measurements and its progress.
func analysisCard(a model.Analysis) []string {
	sev := analysisSeverity(a)
	lines := []string{sevStyle(sev).Render("◆ " + analysisLabel(a.Kind) + " " + a.Phase)}
	rows := make([][]string, len(a.Metrics))
	sparks := false
	for i, m := range a.Metrics {
		value := metricValue(m.Value)
		if value == "" && m.Measured == 0 && m.Count == 0 && !m.Unbounded {
			value = m.Phase // rebuilt from events: the phase is all there is
		}
		rows[i] = []string{metricIcon(m.Phase) + " " + sanitize(m.Name), value, sparkline(m.Values), metricProgress(m)}
		sparks = sparks || rows[i][2] != ""
	}
	align(rows)
	for i, m := range a.Metrics {
		c := rows[i]
		line := metricStyle(m.Phase).Render(c[0]) + "  " + c[1]
		if sparks { // a column for every metric, so progress lines up
			line += "  " + styleCyan.Render(c[2])
		}
		lines = append(lines, "  "+strings.TrimRight(line+"  "+c[3], " "))
	}
	if a.Message != "" {
		lines = append(lines, sevStyle(sev).Render("  └ "+sanitize(a.Message)))
	}
	return lines
}

func metricStyle(phase string) lipgloss.Style {
	switch phase {
	case "Successful":
		return styleGreen
	case "Failed", "Error":
		return styleRed
	case "Inconclusive":
		return styleYellow
	}
	return lipgloss.NewStyle()
}

const sparkTicks = "▁▂▃▄▅▆▇█"

// sparkMax is how many of the newest measurements a sparkline shows.
const sparkMax = 16

// sparkline draws values scaled between their minimum and maximum; it needs
// two values to show a trend.
func sparkline(vs []float64) string {
	if len(vs) < 2 {
		return ""
	}
	vs = vs[max(len(vs)-sparkMax, 0):]
	lo, hi := vs[0], vs[0]
	for _, v := range vs {
		lo, hi = min(lo, v), max(hi, v)
	}
	ticks := []rune(sparkTicks)
	var b strings.Builder
	for _, v := range vs {
		i := len(ticks) / 2
		if hi > lo {
			i = int((v-lo)/(hi-lo)*float64(len(ticks)-1) + 0.5)
		}
		b.WriteRune(ticks[i])
	}
	return b.String()
}

// podDot marks a pod: ● ready, ◐ on its way, ✗ broken, ○ terminating.
func podDot(p model.Pod) string {
	switch {
	case p.Deleting:
		return styleDim.Render("○")
	case p.Healthy():
		return styleGreen.Render("●")
	case podSeverity(p) == sevBad:
		return styleRed.Render("✗")
	}
	return styleYellow.Render("◐")
}

// maxDots bounds the dots drawn for one revision.
const maxDots = 20

// podDots is one dot per pod, e.g. "●●◐".
func podDots(pods []model.Pod) string {
	var b strings.Builder
	for i, p := range pods {
		if i == maxDots {
			b.WriteString(styleDim.Render(fmt.Sprintf("+%d", len(pods)-maxDots)))
			break
		}
		b.WriteString(podDot(p))
	}
	return b.String()
}

// eventIcon marks what an event is about at a glance.
func eventIcon(e model.Event) string {
	switch {
	case e.Type == "Warning":
		return "▲"
	case strings.HasPrefix(e.Message, "Scaled up"):
		return "↑"
	case strings.HasPrefix(e.Message, "Scaled down"):
		return "↓"
	case e.Reason == "Pulling" || e.Reason == "Pulled":
		return "⇣"
	case e.Reason == "Scheduled":
		return "→"
	case e.Reason == "Started" || e.Reason == "Created" || e.Reason == "SuccessfulCreate":
		return "▸"
	case e.Reason == "Killing" || e.Reason == "SuccessfulDelete":
		return "×"
	case strings.HasPrefix(e.Reason, "AnalysisRun") || strings.HasPrefix(e.Reason, "Metric"):
		return "◆"
	case strings.HasPrefix(e.Reason, "Rollout"):
		return "◇"
	}
	return "·"
}

// logLevel finds a log line's level: a JSON "level" field, logfmt level=,
// or a leading word like ERROR or panic:.
var logLevel = regexp.MustCompile(`(?i)"(?:level|lvl|severity)"\s*:\s*"([a-z]+)"|\b(?:level|lvl)=([a-z]+)|^\W{0,2}(error|err|warn|warning|fatal|panic|debug|trace)\b`)

// levelStyle colors a log line by its level: errors red, warnings yellow,
// debug dim. ok is false for other levels and lines without one.
func levelStyle(text string) (st lipgloss.Style, ok bool) {
	if len(text) > 300 {
		text = text[:300]
	}
	m := logLevel.FindStringSubmatch(text)
	if m == nil {
		return st, false
	}
	switch strings.ToLower(m[1] + m[2] + m[3]) {
	case "error", "err", "fatal", "panic", "critical", "crit", "alert", "emerg":
		return styleRed, true
	case "warn", "warning":
		return styleYellow, true
	case "debug", "trace":
		return styleDim, true
	}
	return st, false
}
