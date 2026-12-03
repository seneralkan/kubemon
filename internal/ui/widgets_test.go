package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/seneralkan/kubemon/internal/model"
)

func TestBox(t *testing.T) {
	got := box("PODS", "ok", []string{"short", strings.Repeat("x", 30)}, 12, colorDim)
	want := []string{
		"╭─ PODS ── ok ─╮",
		"│ short        │",
		"│ xxxxxxxxxxxx │",
		"╰──────────────╯",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("box:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, l := range box(strings.Repeat("t", 40), "right", nil, 12, colorDim) {
		if w := ansi.StringWidth(l); w != 16 {
			t.Errorf("a long title must not widen the box: %q is %d wide", l, w)
		}
	}
}

func TestStepTimeline(t *testing.T) {
	r := &model.RolloutStatus{Steps: []string{"setWeight: 20", "pause: 5m", "analysis: error-rate", "setWeight: 100"}, CurrentStep: 1}
	if got := stepTimeline(r, 0); got != "● 20% ─ ◉ ‖ 5m ─ ○ analysis ─ ○ 100%" {
		t.Errorf("timeline = %q", got)
	}
	if got := stepTimeline(r, 20); got != "● ─ ◉ ‖ 5m ─ ○ ─ ○" {
		t.Errorf("narrow timeline = %q", got)
	}
	if got := stepTimeline(r, 5); got != "" {
		t.Errorf("too narrow: %q", got)
	}
}

func TestPauseText(t *testing.T) {
	r := &model.RolloutStatus{Paused: true, PauseUntil: t0.Add(90 * time.Second)}
	if got := pauseText(r, t0); got != "resumes in 1m30s" {
		t.Errorf("pauseText = %q", got)
	}
	if got := pauseText(r, t0.Add(2*time.Minute)); got != "resuming" {
		t.Errorf("past the end: %q", got)
	}
}

func TestTrafficBar(t *testing.T) {
	canary := &model.RolloutStatus{Strategy: "Canary", Weight: 25}
	if got := trafficBar(canary, 0); got != "canary  25% ████████░░░░░░░░░░░░░░░░░░░░░░ 75% stable" {
		t.Errorf("canary bar = %q", got)
	}
	dep := &model.RolloutStatus{Strategy: "RollingUpdate", Desired: 3, Updated: 1, Ready: 2}
	if got := trafficBar(dep, 0); got != "updated ██████████░░░░░░░░░░░░░░░░░░░░ 1/3 · 2 ready" {
		t.Errorf("deployment bar = %q", got)
	}
	if got := trafficBar(&model.RolloutStatus{Strategy: "BlueGreen"}, 0); got != "" {
		t.Errorf("blue-green has no bar: %q", got)
	}
}

func TestSparkline(t *testing.T) {
	for _, tt := range []struct {
		in   []float64
		want string
	}{
		{nil, ""},
		{[]float64{1}, ""},
		{[]float64{0, 0.5, 1}, "▁▅█"},
		{[]float64{2, 2}, "▅▅"},
	} {
		if got := sparkline(tt.in); got != tt.want {
			t.Errorf("sparkline(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAnalysisCard(t *testing.T) {
	a := model.Analysis{Kind: "Step", Phase: "Failed", Message: "assessed Failed", Metrics: []model.AnalysisMetric{
		{Name: "success-rate", Phase: "Failed", Value: "[0.9031]", Values: []float64{0.99, 0.91, 0.90}, Measured: 3, Count: 3, Failed: 2},
		{Name: "latency", Phase: "Successful", Value: "0.17", Measured: 3, Count: 3},
	}}
	want := []string{
		"◆ analysis Failed",
		"  ✗ success-rate  0.9031  █▂▁  3/3 (2 failed)",
		"  ✓ latency       0.17         3/3",
		"  └ assessed Failed",
	}
	if got := analysisCard(a); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("card:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	limited := model.Analysis{Kind: "Background", Phase: "Error", Metrics: []model.AnalysisMetric{{Name: "response-time", Phase: "Error"}}}
	if got := analysisCard(limited)[1]; got != "  ✗ response-time  Error" {
		t.Errorf("events-only metric = %q", got)
	}
}

func TestEventIcon(t *testing.T) {
	for _, tt := range []struct {
		e    model.Event
		want string
	}{
		{model.Event{Type: "Warning", Reason: "BackOff"}, "▲"},
		{model.Event{Reason: "ScalingReplicaSet", Message: "Scaled up ReplicaSet web-a"}, "↑"},
		{model.Event{Reason: "ScalingReplicaSet", Message: "Scaled down ReplicaSet web-b"}, "↓"},
		{model.Event{Reason: "AnalysisRunRunning"}, "◆"},
		{model.Event{Reason: "SomethingElse"}, "·"},
	} {
		if got := eventIcon(tt.e); got != tt.want {
			t.Errorf("eventIcon(%s) = %q, want %q", tt.e.Reason, got, tt.want)
		}
	}
}

func TestLevelStyle(t *testing.T) {
	for _, tt := range []struct {
		text string
		want bool
	}{
		{`{"level":"error","msg":"boom"}`, true},
		{`{"severity": "WARNING"}`, true},
		{`ts=1 level=debug msg=x`, true},
		{`ERROR connection refused`, true},
		{`panic: runtime error`, true},
		{`{"level":"info"}`, false},
		{`GET /healthz 200 1ms`, false},
	} {
		if _, ok := levelStyle(tt.text); ok != tt.want {
			t.Errorf("levelStyle(%q) = %v, want %v", tt.text, ok, tt.want)
		}
	}
}
