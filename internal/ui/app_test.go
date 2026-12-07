package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
)

// workload builds one workload of an app around a snapshot.
func workload(s model.Snapshot, sum model.WorkloadSummary) model.WorkloadSnapshot {
	sum.Key, sum.Kind, sum.Name = s.Target.Kind+"/"+s.Target.Name, s.Target.Kind, s.Target.Name
	if s.Rollout != nil && sum.Phase == "" {
		sum.Phase = s.Rollout.Phase
	}
	return model.WorkloadSnapshot{Summary: sum, Snapshot: s}
}

func deploySnapshot(name, phase string, pods ...model.Pod) model.Snapshot {
	return model.Snapshot{
		Time:    at(0),
		Target:  model.Target{Kind: "Deployment", Name: name, Namespace: "shop"},
		Rollout: &model.RolloutStatus{Kind: "Deployment", Strategy: "RollingUpdate", Phase: phase, Ready: 2, Desired: 2, CurrentHash: "h-" + name},
		Pods:    pods,
	}
}

// shopApp: the canary is being released, the consumer crash-loops, the cron is quiet.
func shopApp() model.AppSnapshot {
	consumerPod := crashingPod("consumer-h1-a", "h-consumer", 3, at(-30))
	return model.AppSnapshot{
		Time: at(0), App: "shop", Namespace: "shop", Phase: model.PhaseProgressing,
		MatchedBy: "label app.kubernetes.io/instance=shop",
		Workloads: []model.WorkloadSnapshot{
			workload(canarySnapshot(0), model.WorkloadSummary{State: "step 3/8 · 40%", Ready: 3, Desired: 4, Changed: true, Severity: model.SeverityWarn}),
			workload(deploySnapshot("consumer", model.PhaseHealthy, consumerPod),
				model.WorkloadSummary{Ready: 1, Desired: 2, Restarts: 3, Problem: "CrashLoopBackOff (1 pod)", Severity: model.SeverityBad}),
			workload(deploySnapshot("cron", model.PhaseHealthy, runningPod("cron-h1-a", "h-cron")), model.WorkloadSummary{Ready: 1, Desired: 1}),
		},
	}
}

func TestTUIAppOverviewAndSelection(t *testing.T) {
	m := newTestTUI(160, 60)
	var selected []string
	m.onSelect = func(k string) { selected = append(selected, k) }
	m.Update(appMsg(shopApp()))

	v := m.View()
	assertContains(t, v,
		"app shop in shop", "label app.kubernetes.io/instance=shop",
		"ro/checkout", "step 3/8 · 40%", "3/4",
		"deploy/consumer", "↻3", "CrashLoopBackOff (1 pod)",
		"deploy/cron",
		"Rollout shop/checkout", // the selected workload's header below the overview
		"[/] workload · f following",
	)
	if strings.Index(v, "deploy/consumer") > strings.Index(v, "deploy/cron") {
		t.Errorf("overview should keep the display order:\n%s", v)
	}
	if fmt.Sprint(selected) != "[Rollout/checkout]" {
		t.Errorf("onSelect calls = %v, want the top row", selected)
	}

	// The overview has focus: ↓ selects the next workload and pins it.
	key(m, "down")
	v = m.View()
	assertContains(t, v, "Deployment shop/consumer", "f pinned", "consumer-h1-a")
	if strings.Contains(v, "Rollout shop/checkout") {
		t.Errorf("the checkout header should be gone after selecting consumer:\n%s", v)
	}

	// A new order keeps the pinned workload selected.
	a := shopApp()
	a.Workloads[0], a.Workloads[2] = a.Workloads[2], a.Workloads[0]
	m.Update(appMsg(a))
	if m.selected != "Deployment/consumer" {
		t.Errorf("selected = %s after reorder, want the pinned consumer", m.selected)
	}

	// f: follow again, the top row wins.
	key(m, "f")
	if m.selected != "Deployment/cron" || m.pinned {
		t.Errorf("selected = %s pinned=%v, want following the top row", m.selected, m.pinned)
	}

	// ] works from any panel.
	key(m, "tab") // focus leaves the overview
	if m.overview {
		t.Fatal("tab should move focus to the panels")
	}
	key(m, "]")
	if m.selected != "Deployment/consumer" {
		t.Errorf("] selected %s, want the next row", m.selected)
	}
	// The pinned workload disappears: follow mode resumes.
	a = shopApp()
	a.Workloads = a.Workloads[:1]
	m.Update(appMsg(a))
	if m.selected != "Rollout/checkout" || m.pinned {
		t.Errorf("selected = %s pinned=%v after the pinned workload went away", m.selected, m.pinned)
	}
}

func TestTUIAppLogsFollowSelection(t *testing.T) {
	m := newTestTUI(160, 60)
	m.Update(appMsg(shopApp()))
	m.Update(logBatchMsg{
		{Pod: "checkout-abc12-x", Container: "app", Text: "canary line"},
		{Pod: "consumer-h1-a", Container: "app", Text: "consumer line"},
	})
	v := m.View()
	assertContains(t, v, "canary line")
	if strings.Contains(v, "consumer line") {
		t.Errorf("logs of another workload shown:\n%s", v)
	}
	key(m, "]")
	v = m.View()
	assertContains(t, v, "consumer line")
	if strings.Contains(v, "canary line") {
		t.Errorf("logs of the previous workload shown:\n%s", v)
	}
}

func TestTUIAppOverviewFits(t *testing.T) {
	m := newTestTUI(100, 24)
	a := shopApp()
	for i := range 12 {
		a.Workloads = append(a.Workloads, workload(deploySnapshot(fmt.Sprintf("job-%02d", i), model.PhaseHealthy), model.WorkloadSummary{Ready: 2, Desired: 2}))
	}
	m.Update(appMsg(a))
	v := m.View()
	assertFits(t, v, 100)
	if n := len(strings.Split(v, "\n")); n > 24 {
		t.Errorf("view has %d lines, want at most 24", n)
	}
	assertContains(t, v, "1–8 of 15")
	for range 10 {
		key(m, "down")
	}
	v = m.View()
	assertContains(t, v, "deploy/job-07", "7–14 of 15") // the selection stays in the middle
	if !strings.Contains(ansi.Strip(v), "▸ ") {
		t.Errorf("selected row not marked:\n%s", v)
	}
}

func TestTUIAppSummaryOnExit(t *testing.T) {
	m := newTestTUI(160, 60)
	m.Update(appMsg(shopApp()))
	got := strings.Join(m.summary(), "\n")
	for _, want := range []string{
		"final Rollout shop/checkout: Progressing",
		"final Deployment shop/consumer: Healthy",
		"final app shop: Progressing · 2/3 Healthy · worst deploy/consumer Healthy, CrashLoopBackOff (1 pod)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
}

func TestPlainApp(t *testing.T) {
	var buf bytes.Buffer
	p := newPlainApp(&buf, func() time.Time { return at(5) })
	p.snapshot(shopApp())
	p.log(logs.Line{Time: at(1), Pod: "consumer-h1-a", Container: "app", Text: "boom"})
	a := shopApp()
	a.Workloads = a.Workloads[:2] // cron removed
	a.Workloads[1].Snapshot.Rollout.Phase = model.PhaseDegraded
	a.Workloads[1].Summary.Phase = model.PhaseDegraded
	a.Workloads[1].Summary.Problem = "progress deadline exceeded"
	a.Phase = model.PhaseDegraded
	p.snapshot(a)
	p.final()
	out := buf.String()
	for _, want := range []string{
		"app shop in shop · Progressing · 3 workloads · matched by label app.kubernetes.io/instance=shop\n",
		"[ro/checkout] Rollout shop/checkout · Canary · Progressing",
		"[deploy/consumer] pod consumer-h1-a [h-consumer] CrashLoopBackOff",
		"[deploy/consumer] [consumer-h1-a/app] boom\n",
		"app phase Progressing → Degraded\n",
		"[deploy/consumer] rollout phase Healthy → Degraded\n",
		"workload removed: Deployment/cron\n",
		"final app shop: Degraded · 0/2 Healthy · worst deploy/consumer Degraded, progress deadline exceeded\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, " pod ") && !strings.Contains(line, "] pod ") {
			t.Errorf("pod line without workload prefix: %s", line)
		}
	}
}

func TestJSONApp(t *testing.T) {
	apps := make(chan model.AppSnapshot, 1)
	lines := make(chan logs.Line, 1)
	apps <- shopApp()
	close(apps)
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(50 * time.Millisecond)
		lines <- logs.Line{Pod: "consumer-h1-a", Container: "app", Text: "boom"}
		close(lines)
	}()
	j := newJSON(&buf)
	pump(ctx, apps, nil, j.app, eachLine(j.log), 0)
	for l := range lines {
		j.log(l)
	}
	dec := json.NewDecoder(&buf)
	var rec map[string]any
	if err := dec.Decode(&rec); err != nil || rec["type"] != "app" {
		t.Fatalf("first record = %v, %v; want type app", rec, err)
	}
	checkLowerCamel(t, rec)
	a := rec["app"].(map[string]any)
	if a["phase"] != "Progressing" || len(a["workloads"].([]any)) != 3 {
		t.Errorf("app record = %v", a)
	}
	if err := dec.Decode(&rec); err != nil || rec["type"] != "log" {
		t.Fatalf("second record = %v, %v; want type log", rec, err)
	}
	if w := rec["log"].(map[string]any)["workload"]; w != "Deployment/consumer" {
		t.Errorf("log workload = %v", w)
	}
}
