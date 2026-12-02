package demo

import (
	"context"
	"testing"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
)

func play(t *testing.T, fail bool) []model.Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snaps, _ := Play(ctx, Options{Fail: fail, Step: time.Millisecond})
	var out []model.Snapshot
	for s := range snaps {
		out = append(out, s)
	}
	if ctx.Err() != nil {
		t.Fatal("script did not finish")
	}
	return out
}

func TestScriptSucceeds(t *testing.T) {
	snaps := play(t, false)
	last := snaps[len(snaps)-1]
	if !last.Rollout.Done() || last.Rollout.Weight != 100 || last.Rollout.StableHash != canaryHash {
		t.Fatalf("final rollout = %+v, want Healthy at 100%% on the new revision", last.Rollout)
	}
	sawCrash := false
	for _, s := range snaps {
		for _, p := range s.Pods {
			sawCrash = sawCrash || p.Status == "CrashLoopBackOff"
		}
	}
	if !sawCrash {
		t.Error("the script should show a CrashLoopBackOff pod")
	}
	for _, p := range last.Pods {
		if p.Hash != canaryHash || !p.Healthy() {
			t.Errorf("leftover pod %s (%s, %s)", p.Name, p.Hash, p.Status)
		}
	}
}

func TestScriptFails(t *testing.T) {
	last := play(t, true)
	end := last[len(last)-1]
	if !end.Rollout.Failed() || end.Rollout.Analysis[0].Phase != "Failed" {
		t.Fatalf("final rollout = %+v, want Aborted with a failed analysis", end.Rollout)
	}
	if m := end.Rollout.Analysis[0].Metrics[0]; m.Phase != "Failed" || m.Failed != 2 || m.Measured != m.Count {
		t.Errorf("failed metric = %+v", m)
	}
	if bg := end.Rollout.Analysis[1]; bg.Kind != "Background" || bg.Metrics[0].Error == 0 {
		t.Errorf("background run = %+v, want one with a provider error", bg)
	}
}

func TestScriptAnalysisRuns(t *testing.T) {
	end := play(t, false)
	runs := end[len(end)-1].Rollout.Analysis
	if len(runs) != 2 || runs[0].Kind != "Step" || runs[1].Kind != "Background" {
		t.Fatalf("runs = %+v, want the step run, then the background run", runs)
	}
	for _, r := range runs {
		if r.Phase != "Successful" {
			t.Errorf("%s: phase %s", r.Name, r.Phase)
		}
		for _, m := range r.Metrics {
			if m.Phase != "Successful" || (m.Count > 0 && m.Measured != m.Count) || m.Value == "" {
				t.Errorf("%s/%s = %+v, want done with a value", r.Name, m.Name, m)
			}
		}
	}
}
