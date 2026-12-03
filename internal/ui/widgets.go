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

// pauseText says what ends a pause: "waiting for promote", or a countdown,
// "resumes in 12s" (a canary pause step) or "promotes in 12s" (blue-green).
func pauseText(r *model.RolloutStatus, now time.Time) string {
	switch {
	case !r.Paused:
		return ""
	case r.AwaitingPromotion:
		return "waiting for promote"
	case r.PauseUntil.IsZero():
		return ""
	}
	verb, ing := "resumes", "resuming"
	if r.Strategy == "BlueGreen" {
		verb, ing = "promotes", "promoting"
	}
	if left := r.PauseUntil.Sub(now); left > 0 {
		return verb + " in " + left.Round(time.Second).String()
	}
	return ing
}

// promoteHint is the command that ends a pause waiting for promote.
func promoteHint(s *model.Snapshot) string {
	if s.Rollout == nil || !s.Rollout.AwaitingPromotion || s.Target.Kind != "Rollout" {
		return ""
	}
	return fmt.Sprintf("promote: kubectl argo rollouts promote %s -n %s", s.Target.Name, s.Target.Namespace)
}

// route is a blue-green service and the revision it sends traffic to.
type route struct {
	role, service, hash string
	rev                 *model.Revision // nil when the ReplicaSet is not seen
}

// routes lists the active and preview services of a blue-green rollout.
func routes(s *model.Snapshot) []route {
	r := s.Rollout
	if r == nil || r.Strategy != "BlueGreen" {
		return nil
	}
	var out []route
	for _, rt := range []route{
		{role: model.RoleActive, service: r.ActiveService, hash: r.ActiveHash},
		{role: model.RolePreview, service: r.PreviewService, hash: r.PreviewHash},
	} {
		if rt.service == "" && rt.hash == "" {
			continue
		}
		for i := range s.Revisions {
			if rt.hash != "" && s.Revisions[i].Hash == rt.hash {
				rt.rev = &s.Revisions[i]
			}
		}
		out = append(out, rt)
	}
	return out
}

func (rt route) serviceText() string {
	if rt.service == "" {
		return "no service"
	}
	return "svc/" + rt.service
}

// routesText is "active svc/web-active → 6d8f9c5 · preview svc/web-preview → 7b4c2e9".
func routesText(s *model.Snapshot) string {
	var parts []string
	for _, rt := range routes(s) {
		parts = append(parts, rt.role+" "+rt.serviceText()+" → "+shortHash(rt.hash))
	}
	return strings.Join(parts, " · ")
}

// routeLines draw where a blue-green rollout sends traffic, one aligned row
// per service: "active   svc/web-active   → 6d8f9c5  #7  4/4 ready".
func routeLines(s *model.Snapshot) []string {
	rts := routes(s)
	rows := make([][]string, len(rts))
	for i, rt := range rts {
		num, ready := "", ""
		if rt.rev != nil {
			num = revNumber(*rt.rev)
			st := styleYellow
			if rt.rev.Ready == rt.rev.Desired {
				st = styleGreen
			}
			ready = st.Render(fmt.Sprintf("%d/%d ready", rt.rev.Ready, rt.rev.Desired))
		}
		rows[i] = []string{styleBold.Render(rt.role), rt.serviceText(), "→ " + shortHash(rt.hash), num, ready}
	}
	align(rows)
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = strings.TrimRight(strings.Join(r, "  "), " ")
	}
	return lines
}

// scaleDownLines count down ReplicaSets Argo is about to scale down: the
// previous active revision after a promotion can still take traffic back.
func scaleDownLines(revs []model.Revision, now time.Time) []string {
	var lines []string
	for _, r := range revs {
		if r.ScaleDownAt.IsZero() || r.Desired == 0 {
			continue
		}
		text := "scaling down"
		if left := r.ScaleDownAt.Sub(now); left > 0 {
			text = "scales down in " + left.Round(time.Second).String()
			if r.Role == model.RoleOld {
				text += " · rollback is instant until then"
			}
		}
		lines = append(lines, styleYellow.Render(strings.Join(nonEmpty(r.Role, shortHash(r.Hash), revNumber(r), text), " ")))
	}
	return lines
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
