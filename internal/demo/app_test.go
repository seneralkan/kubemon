package demo

import (
	"context"
	"testing"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
)

func playApp(t *testing.T, fail bool) []model.AppSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	apps, _ := PlayApp(ctx, Options{Fail: fail, Step: time.Millisecond})
	var out []model.AppSnapshot
	for a := range apps {
		out = append(out, a)
	}
	if ctx.Err() != nil {
		t.Fatal("script did not finish")
	}
	return out
}

func TestAppScript(t *testing.T) {
	apps := playApp(t, false)
	consumer := "Deployment/" + app + "-consumer"
	crashedFirst := false
	for _, a := range apps {
		w := a.Workload(consumer)
		if w == nil {
			t.Fatalf("no %s in %+v", consumer, a)
		}
		if w.Summary.Problem == "CrashLoopBackOff (1 pod)" && a.Workloads[0].Summary.Key == consumer {
			crashedFirst = true
		}
	}
	if !crashedFirst {
		t.Error("the crash-looping consumer never came to the top")
	}
	last := apps[len(apps)-1]
	if done, failed := last.Outcome(); !done || failed {
		t.Errorf("final Outcome = %v, %v (phase %s); want done", done, failed, last.Phase)
	}
	if w := last.Workload("Deployment/" + app + "-worker"); w == nil || !w.Summary.Changed {
		t.Errorf("worker should be marked as released: %+v", w)
	}
	if w := last.Workload("Deployment/" + app + "-cron-api"); w == nil || w.Summary.Attention() {
		t.Errorf("cron-api should stay quiet: %+v", w)
	}
	if k := last.Workloads[len(last.Workloads)-1].Summary.Key; k != "Deployment/"+app+"-cron-api" && k != consumer {
		t.Errorf("last row = %s, want a quiet Deployment", k)
	}
}

func TestAppScriptFails(t *testing.T) {
	apps := playApp(t, true)
	last := apps[len(apps)-1]
	if done, failed := last.Outcome(); done || !failed || last.Phase != model.PhaseAborted {
		t.Errorf("final = %s, Outcome %v, %v; want Aborted", last.Phase, done, failed)
	}
	if last.Workloads[0].Summary.Key != "Rollout/"+app {
		t.Errorf("first row = %s, want the aborted Rollout", last.Workloads[0].Summary.Key)
	}
}
