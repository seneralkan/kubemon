package cmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/seneralkan/kubemon/internal/model"
)

func appWorkload(kind, name, phase, hash string, attention bool, pods int) model.WorkloadSnapshot {
	s := model.Snapshot{
		Target:  model.Target{Kind: kind, Name: name},
		Rollout: &model.RolloutStatus{Kind: kind, Phase: phase, CurrentHash: hash},
	}
	for i := range pods {
		s.Pods = append(s.Pods, model.Pod{Name: fmt.Sprintf("%s-%s-%d", name, hash, i), Hash: hash})
		s.Pods = append(s.Pods, model.Pod{Name: fmt.Sprintf("%s-old-%d", name, i), Hash: "old"})
	}
	sum := model.WorkloadSummary{Key: kind + "/" + name, Kind: kind, Name: name, Phase: phase}
	if attention {
		sum.Changed = true
	}
	return model.WorkloadSnapshot{Summary: sum, Snapshot: s}
}

func podNames(ps []model.Pod) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return strings.Join(out, ",")
}

func TestAppLogPods(t *testing.T) {
	a := model.AppSnapshot{Workloads: []model.WorkloadSnapshot{
		appWorkload("Rollout", "web", model.PhaseProgressing, "new", true, 2),
		appWorkload("Deployment", "api", model.PhaseHealthy, "a1", false, 1),
	}}
	if got := podNames(appLogPods(a, logsNew, "")); got != "web-new-0,web-new-1" {
		t.Errorf("no selection = %s, want the new pods of workloads that need attention", got)
	}
	if got := podNames(appLogPods(a, logsNew, "Deployment/api")); got != "api-a1-0" {
		t.Errorf("selected api = %s, want its new revision's pods", got)
	}
	if got := podNames(appLogPods(a, logsAll, "")); got != "web-new-0,web-old-0,web-new-1,web-old-1,api-a1-0,api-old-0" {
		t.Errorf("--logs=all = %s, want every pod in display order", got)
	}
	if got := appLogPods(a, logsNone, "Rollout/web"); got != nil {
		t.Errorf("--logs none = %v", got)
	}

	big := model.AppSnapshot{Workloads: []model.WorkloadSnapshot{
		appWorkload("Deployment", "a", model.PhaseProgressing, "h", true, 15),
		appWorkload("Deployment", "b", model.PhaseProgressing, "h", true, 15),
	}}
	if got := appLogPods(big, logsNew, ""); len(got) != maxLogPods {
		t.Errorf("followed %d pods, want the cap of %d across workloads", len(got), maxLogPods)
	}
}

func TestAppFailure(t *testing.T) {
	a := model.AppSnapshot{App: "shop", Phase: model.PhaseDegraded, Workloads: []model.WorkloadSnapshot{
		appWorkload("Rollout", "web", model.PhaseHealthy, "h", false, 0),
		appWorkload("Deployment", "worker", model.PhaseDegraded, "h", true, 0),
	}}
	a.Workloads[1].Snapshot.Rollout.Message = "progress deadline exceeded"
	if got, want := appFailure(a), "release failed: deploy/worker Degraded: progress deadline exceeded"; got != want {
		t.Errorf("appFailure = %q, want %q", got, want)
	}
	empty := model.AppSnapshot{App: "shop", Phase: model.PhaseDegraded}
	if got := appFailure(empty); got != "release failed: app shop is Degraded" {
		t.Errorf("appFailure(empty) = %q", got)
	}
}
