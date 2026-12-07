package app

import (
	"testing"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
)

func snap(kind, name, phase, hash string, pods ...model.Pod) model.Snapshot {
	return model.Snapshot{
		Target:  model.Target{Kind: kind, Name: name},
		Rollout: &model.RolloutStatus{Kind: kind, Phase: phase, CurrentHash: hash, Generation: 1, Ready: 1, Desired: 1},
		Pods:    pods,
	}
}

func order(a model.AppSnapshot) []string {
	var out []string
	for _, w := range a.Workloads {
		out = append(out, w.Summary.Key)
	}
	return out
}

func TestTrackerOrder(t *testing.T) {
	tr := NewTracker()
	t0 := time.Now()
	crash := model.Pod{Name: "c", Phase: "Running", Status: "CrashLoopBackOff", Total: 1}
	notReady := model.Pod{Name: "n", Phase: "Running", Status: "Running", Total: 1}
	base := model.AppSnapshot{App: "shop"}

	a := tr.Build(t0, base, []model.Snapshot{
		snap("Deployment", "b", model.PhaseHealthy, "b1"),
		snap("Deployment", "a", model.PhaseHealthy, "a1", crash), // unchanged but broken
		snap("Rollout", "web", model.PhaseHealthy, "w1"),
	})
	if got := order(a); got[0] != "Deployment/a" || got[1] != "Rollout/web" || got[2] != "Deployment/b" {
		t.Fatalf("order = %v, want broken first, then quiet Rollouts before Deployments", got)
	}
	if a.Phase != model.PhaseHealthy {
		t.Errorf("phase = %s: a crash-looping pod alone does not fail a Healthy Deployment", a.Phase)
	}

	// web starts a release: it comes first, newest change on top.
	t1 := t0.Add(time.Second)
	a = tr.Build(t1, base, []model.Snapshot{
		snap("Deployment", "b", model.PhaseHealthy, "b1"),
		snap("Deployment", "a", model.PhaseHealthy, "a1", crash),
		snap("Rollout", "web", model.PhaseProgressing, "w2", notReady),
	})
	if got := order(a); got[0] != "Rollout/web" || got[1] != "Deployment/a" {
		t.Fatalf("order = %v, want the release first", got)
	}
	if w := a.Workload("Rollout/web"); !w.Summary.Changed || !w.Summary.ChangedAt.Equal(t1) {
		t.Errorf("web = %+v, want Changed at t1", w.Summary)
	}

	// Only ready counts change: nothing moves.
	t2 := t1.Add(time.Second)
	web := snap("Rollout", "web", model.PhaseProgressing, "w2")
	web.Rollout.Ready = 0
	a = tr.Build(t2, base, []model.Snapshot{snap("Deployment", "b", model.PhaseHealthy, "b1"), snap("Deployment", "a", model.PhaseHealthy, "a1", crash), web})
	if w := a.Workload("Rollout/web"); !w.Summary.ChangedAt.Equal(t1) {
		t.Errorf("ChangedAt = %v, want unchanged t1", w.Summary.ChangedAt)
	}

	// b breaks later: it jumps above web.
	t3 := t2.Add(time.Second)
	a = tr.Build(t3, base, []model.Snapshot{
		snap("Deployment", "b", model.PhaseDegraded, "b1"), snap("Deployment", "a", model.PhaseHealthy, "a1", crash), web,
	})
	if got := order(a); got[0] != "Deployment/b" {
		t.Errorf("order = %v, want the newest breakage first", got)
	}
	if a.Phase != model.PhaseDegraded {
		t.Errorf("phase = %s, want Degraded", a.Phase)
	}
	if done, failed := a.Outcome(); done || !failed {
		t.Errorf("Outcome = %v, %v; want failed", done, failed)
	}

	// Everything gone after there was something: Degraded.
	a = tr.Build(t3, base, nil)
	if a.Phase != model.PhaseDegraded || len(a.Notes) != 1 {
		t.Errorf("empty app = %s %q, want Degraded with a note", a.Phase, a.Notes)
	}
}

func TestAppPhase(t *testing.T) {
	w := func(phases ...string) []model.WorkloadSnapshot {
		var out []model.WorkloadSnapshot
		for _, p := range phases {
			out = append(out, model.WorkloadSnapshot{Summary: model.WorkloadSummary{Phase: p}})
		}
		return out
	}
	for _, tc := range []struct {
		in   []model.WorkloadSnapshot
		want string
	}{
		{w(model.PhaseHealthy, model.PhaseHealthy), model.PhaseHealthy},
		{w(model.PhaseHealthy, model.PhaseProgressing), model.PhaseProgressing},
		{w(model.PhaseHealthy, model.PhasePaused), model.PhasePaused},
		{w(model.PhaseProgressing, model.PhaseDegraded), model.PhaseDegraded},
		{w(model.PhaseDegraded, model.PhaseAborted), model.PhaseAborted},
		{nil, model.PhaseProgressing},
	} {
		if got := appPhase(tc.in); got != tc.want {
			t.Errorf("appPhase(%v) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	canary := model.Snapshot{
		Target: model.Target{Kind: "Rollout", Name: "web"},
		Rollout: &model.RolloutStatus{Kind: "Rollout", Strategy: "Canary", Phase: model.PhasePaused, Paused: true, AwaitingPromotion: true,
			CurrentStep: 1, TotalSteps: 4, Weight: 20, Ready: 4, Desired: 4},
	}
	s := Summarize(canary)
	if s.State != "step 2/4 · 20% · waiting for promote" || s.Problem != "waiting for promote" || s.Severity != model.SeverityWarn {
		t.Errorf("canary summary = %+v", s)
	}

	bg := model.Snapshot{
		Target: model.Target{Kind: "Rollout", Name: "web"},
		Rollout: &model.RolloutStatus{Kind: "Rollout", Strategy: "BlueGreen", Phase: model.PhaseProgressing, ActiveHash: "a", PreviewHash: "p",
			Analysis: []model.Analysis{{Kind: "PrePromotion", Phase: "Failed"}}},
		Revisions: []model.Revision{{Hash: "p", Ready: 2, Desired: 4}, {Hash: "a", Ready: 4, Desired: 4}},
	}
	s = Summarize(bg)
	if s.State != "preview 2/4 ready" || s.Problem != "PrePromotion analysis failed" || s.Severity != model.SeverityBad {
		t.Errorf("blue-green summary = %+v", s)
	}

	dep := model.Snapshot{
		Target:  model.Target{Kind: "Deployment", Name: "api"},
		Rollout: &model.RolloutStatus{Kind: "Deployment", Strategy: "RollingUpdate", Phase: model.PhaseProgressing, Updated: 1, Desired: 3},
		Pods: []model.Pod{
			{Status: "ImagePullBackOff", Restarts: 0},
			{Status: "CrashLoopBackOff", Restarts: 3},
			{Status: "CrashLoopBackOff", Restarts: 2},
		},
	}
	s = Summarize(dep)
	if s.State != "updated 1/3" || s.Problem != "CrashLoopBackOff (2 pods)" || s.Restarts != 5 {
		t.Errorf("deployment summary = %+v", s)
	}
}
