package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	ref "github.com/toon-format/toon-go"

	"github.com/seneralkan/kubemon/internal/demo"
	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/redact"
)

func testCtx() Ctx {
	return Ctx{Context: "kind-kubemon", Cluster: "127.0.0.1:6443", Namespace: "payments", Carry: "-n payments",
		Now: time.Now(), Redact: &redact.Redactor{}, EventsSince: 10 * time.Minute}
}

// decode checks a document with the reference TOON decoder.
func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := ref.DecodeString(s, ref.WithStrictMode(true))
	if err != nil {
		t.Fatalf("not valid TOON: %v\n%s", err, s)
	}
	b, _ := json.Marshal(v)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		// ordered objects marshal as their fields; fall back to a lookup
		o, ok := v.(ref.Object)
		if !ok {
			t.Fatalf("decoded %T", v)
		}
		m = map[string]any{}
		for _, f := range o.Fields {
			m[f.Key] = f.Value
		}
	}
	return m
}

func canary(t *testing.T, fail bool) []model.Snapshot {
	t.Helper()
	snaps, _ := demo.Play(context.Background(), demo.Options{Step: time.Millisecond, Fail: fail})
	var out []model.Snapshot
	for s := range snaps {
		out = append(out, s)
	}
	return out
}

func appSnaps(t *testing.T, fail bool) []model.AppSnapshot {
	t.Helper()
	apps, _ := demo.PlayApp(context.Background(), demo.Options{Step: time.Millisecond, Fail: fail})
	var out []model.AppSnapshot
	for a := range apps {
		out = append(out, a)
	}
	return out
}

func TestRolloutMidCanaryWithCrash(t *testing.T) {
	snaps := canary(t, false)
	s := snaps[11] // the second new pod crash-loops after an OOM kill
	doc := Rollout(testCtx(), s, nil).String()
	m := decode(t, doc)
	if m["workload"] != "ro/checkout" || m["context"] != "kind-kubemon" || m["namespace"] != "payments" {
		t.Errorf("header: %v", m)
	}
	for _, want := range []string{
		"phase: Progressing", "releasing: true", "CrashLoopBackOff", "OOMKilled, exit 137",
		"problems[", "warnings[", "Run `kubemon logs ro/checkout -n payments -o toon --since 10m`",
		"--wait --timeout 15m`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q in:\n%s", want, doc)
		}
	}
	if len(doc) > 1500 {
		t.Errorf("default rollout document is %d bytes, budget 1500:\n%s", len(doc), doc)
	}
	if strings.Index(doc, "context:") > strings.Index(doc, "phase:") {
		t.Error("context must come before cluster data")
	}
}

func TestRolloutFullAndTruncation(t *testing.T) {
	snaps := canary(t, true)
	s := snaps[len(snaps)-1]
	c := testCtx()
	short := Rollout(c, s, nil).String()
	decode(t, short)
	c.Full = true
	full := Rollout(c, s, nil).String()
	decode(t, full)
	if strings.Contains(full, "(truncated") {
		t.Errorf("--full output truncated:\n%s", full)
	}
	if !strings.Contains(full, "allPods[") || !strings.Contains(full, "allEvents[") {
		t.Errorf("--full lacks pods or events:\n%s", full)
	}
	if strings.Contains(short, "(truncated") != strings.Contains(short, "--full`") {
		t.Errorf("the --full hint must show exactly when something was cut:\n%s", short)
	}
}

func TestRolloutEmptySelector(t *testing.T) {
	s := model.Snapshot{Target: model.Target{Namespace: "payments", Selector: "app=nope"}}
	doc := Rollout(testCtx(), s, nil).String()
	decode(t, doc)
	if !strings.Contains(doc, "pods: 0 pods match app=nope in namespace payments") {
		t.Errorf("empty state:\n%s", doc)
	}
	if !strings.Contains(doc, "kubemon pods -l app=nope -n payments -o toon --wait") {
		t.Errorf("hint for a selector:\n%s", doc)
	}
}

func TestApp(t *testing.T) {
	apps := appSnaps(t, false)
	a := apps[9] // the consumer crash-loops while the canary pauses
	doc := App(testCtx(), a, nil).String()
	m := decode(t, doc)
	if m["app"] != "checkout" {
		t.Errorf("app: %v", m["app"])
	}
	if !strings.Contains(doc, "workloads[4]{workload,phase,ready,state}:") || !strings.Contains(doc, "CrashLoopBackOff") {
		t.Errorf("workloads:\n%s", doc)
	}
	if len(doc) > 900 {
		t.Errorf("app document is %d bytes, budget 900:\n%s", len(doc), doc)
	}
	c := testCtx()
	c.Fields = []string{"restarts", "changed"}
	doc = App(c, a, nil).String()
	decode(t, doc)
	if !strings.Contains(doc, "{workload,phase,ready,state,restarts,changed}") {
		t.Errorf("--fields:\n%s", doc)
	}
}

func TestFinalFailed(t *testing.T) {
	snaps := canary(t, true)
	d := NewDiffer()
	tl := &Timeline{Start: snaps[0].Time}
	for _, s := range snaps {
		tl.Add(d.Snapshot(s, s.Time)...)
	}
	last := snaps[len(snaps)-1]
	doc := Final(OutcomeFailed, 1, 4*time.Minute, Rollout(testCtx(), last, nil), tl, nil, []string{"Run `x`"}).String()
	m := decode(t, doc)
	if m["outcome"] != "failed" || fmt.Sprint(m["exit"]) != "1" {
		t.Errorf("outcome: %v %v", m["outcome"], m["exit"])
	}
	for _, want := range []string{"timeline[", "Progressing → Aborted", "analysis checkout-7b4c2e9d1-8-3 Failed", "CrashLoopBackOff"} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q:\n%s", want, doc)
		}
	}
	if strings.Count(doc, "help[") != 1 {
		t.Errorf("one help block expected:\n%s", doc)
	}
}

func TestDifferReportsACrashOnce(t *testing.T) {
	snaps := canary(t, false)
	d := NewDiffer()
	crash := 0
	for _, s := range snaps {
		for _, c := range d.Snapshot(s, s.Time) {
			if c.Type == ChangePod && strings.Contains(c.Text, "CrashLoopBackOff") {
				crash++
			}
		}
	}
	if crash != 1 {
		t.Errorf("CrashLoopBackOff reported %d times", crash)
	}
}

func TestErrorDocument(t *testing.T) {
	err := fmt.Errorf("no Rollout or Deployment named chekout in namespace payments")
	doc := Error(testCtx(), err, 3).String()
	m := decode(t, doc)
	if m["code"] != CodeNotFound || fmt.Sprint(m["exit"]) != "3" {
		t.Errorf("error doc:\n%s", doc)
	}
	if !strings.Contains(doc, "Run `kubemon -n payments -o toon`") {
		t.Errorf("hint:\n%s", doc)
	}
}

func TestHome(t *testing.T) {
	ws := []model.WorkloadSummary{
		{Kind: "Rollout", Name: "checkout", Phase: "Paused", State: "step 2/5 · 20%", Ready: 4, Desired: 4, Severity: 1},
		{Kind: "Deployment", Name: "worker", Phase: "Healthy", Ready: 2, Desired: 2},
	}
	c := testCtx()
	doc := Home(c, HomeInfo{Bin: "~/bin/kubemon", Workloads: ws, Total: 812, Limit: 2, Apps: []HomeApp{{"checkout", 4}}}).String()
	decode(t, doc)
	for _, want := range []string{"bin: ~/bin/kubemon", "count: 2 of 812 total", "attention: 1", "apps[1]{app,workloads}:", "--limit 500"} {
		if !strings.Contains(doc, want) {
			t.Errorf("missing %q:\n%s", want, doc)
		}
	}
	off := Home(c, HomeInfo{Offline: true}).String()
	decode(t, off)
	if strings.Contains(off, "workloads") && !strings.Contains(off, "list the workloads") {
		t.Errorf("offline home lists workloads:\n%s", off)
	}
	empty := Home(c, HomeInfo{}).String()
	if !strings.Contains(empty, "workloads: 0 Deployments or Rollouts in namespace payments") {
		t.Errorf("empty:\n%s", empty)
	}
}

func TestHintsCarryFlags(t *testing.T) {
	c := Ctx{Carry: "-n payments --context kind-x"}
	if got := c.Cmd("rollout ro/a", "--wait"); got != "kubemon rollout ro/a -n payments --context kind-x -o toon --wait" {
		t.Errorf("Cmd = %q", got)
	}
	s := canary(t, false)[3]
	cc := testCtx()
	cc.Carry = "-n payments --context kind-x"
	doc := Rollout(cc, s, nil).String()
	for _, l := range strings.Split(doc, "\n") {
		if strings.Contains(l, "`kubemon ") && !strings.Contains(l, "--context kind-x") {
			t.Errorf("hint without --context: %s", l)
		}
	}
}

func TestLogsSummary(t *testing.T) {
	now := time.Now()
	var lines []logs.Line
	for i := range 6 {
		lines = append(lines, logs.Line{Time: now.Add(time.Duration(i-10) * time.Second), Pod: "checkout-x",
			Text: fmt.Sprintf("ERROR db: dial tcp 10.2.3.%d:5432: connect: connection refused", i)})
	}
	lines = append(lines,
		logs.Line{Time: now.Add(-3 * time.Second), Pod: "checkout-y", Text: "GET /healthz 200 1ms"},
		logs.Line{Time: now.Add(-2 * time.Second), Pod: "checkout-y", Text: "login ok password=hunter2 for jane@example.com"},
	)
	c := testCtx()
	c.Now = now
	doc := Logs(c, LogQuery{Workload: "ro/checkout", Pods: 2, Window: "since 10m", Cursor: "abc"}, lines).String()
	decode(t, doc)
	li, ti, la := strings.Index(doc, "levels["), strings.Index(doc, "top["), strings.Index(doc, "latest[")
	if li < 0 || li > ti || ti > la {
		t.Errorf("want levels, top, latest in order:\n%s", doc)
	}
	if !strings.Contains(doc, "ERROR db: dial tcp <ip>:<n>: connect: connection refused\",6,") {
		t.Errorf("repeats not grouped:\n%s", doc)
	}
	if strings.Contains(doc, "hunter2") || strings.Contains(doc, "jane@example.com") {
		t.Errorf("secret leaked:\n%s", doc)
	}
	if !strings.Contains(doc, "redaction: on (2 values redacted)") {
		t.Errorf("redaction header:\n%s", doc)
	}
	if !strings.Contains(doc, "--after <cursor>") {
		t.Errorf("cursor hint:\n%s", doc)
	}
	c.Redact = &redact.Redactor{Off: true}
	if off := Logs(c, LogQuery{Workload: "ro/checkout", Window: "since 10m"}, lines).String(); !strings.Contains(off, "redaction: OFF (--no-redact)") {
		t.Errorf("no-redact header:\n%s", off)
	}
	empty := Logs(c, LogQuery{Workload: "ro/checkout", Pods: 2, Window: "after cursor"}, nil).String()
	if !strings.Contains(empty, "lines: 0 lines after the cursor") {
		t.Errorf("empty:\n%s", empty)
	}
}

func TestEventsStream(t *testing.T) {
	var b strings.Builder
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	e := &Events{Ctx: testCtx(), W: &b, Now: func() time.Time { return at }, Lim: &Limiter{}}
	e.Start("ro/checkout", 15*time.Minute)
	d := NewDiffer()
	for _, s := range canary(t, true) {
		for _, c := range d.Snapshot(s, at) {
			e.Change(c)
		}
	}
	e.End("ro/checkout", OutcomeFailed, 1, "Aborted", time.Minute, "kubemon rollout ro/checkout -n payments -o toon", "", "")
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	var types []string
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %s", l)
		}
		if m["ctx"] != "kind-kubemon" || m["ns"] != "payments" {
			t.Errorf("line without ctx/ns: %s", l)
		}
		types = append(types, m["type"].(string))
	}
	if types[0] != EventStart || types[len(types)-1] != EventEnd {
		t.Errorf("types: %v", types)
	}
	joined := strings.Join(types, ",")
	for _, want := range []string{"phase", "step", "pod", "analysis"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s line in %v", want, types)
		}
	}
	if !strings.Contains(b.String(), `"outcome":"failed","exit":1`) {
		t.Errorf("end line: %s", lines[len(lines)-1])
	}
}

func TestLimiterFlappingPod(t *testing.T) {
	l := &Limiter{}
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pod := 0
	for i := range 300 { // 5 minutes, a status change every second
		now := start.Add(time.Duration(i) * time.Second)
		status := "CrashLoopBackOff"
		if i%2 == 1 {
			status = "Error"
		}
		if _, ok := l.Allow(now, ChangePod, "pod\x00ro/a\x00p1", status); ok {
			pod++
		}
	}
	if pod > 30 {
		t.Errorf("%d pod lines for one flapping pod over 5 minutes", pod)
	}
	same := &Limiter{}
	n := 0
	for i := range 300 {
		if _, ok := same.Allow(start.Add(time.Duration(i)*time.Second), ChangePod, "k", "CrashLoopBackOff"); ok {
			n++
		}
	}
	if n > 6 {
		t.Errorf("%d lines for one repeating status over 5 minutes, want ≤ 6", n)
	}
}

func TestLimiterBudgetKeepsPhase(t *testing.T) {
	l := &Limiter{}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	allowed := 0
	for i := range 100 {
		if _, ok := l.Allow(now, ChangeStep, fmt.Sprintf("k%d", i), ""); ok {
			allowed++
		}
	}
	if allowed != 30 {
		t.Errorf("budget let %d lines through, want 30", allowed)
	}
	if _, ok := l.Allow(now, ChangePhase, "p", ""); !ok {
		t.Error("phase line suppressed")
	}
	if c := l.flush(); c[ChangeStep] != 70 {
		t.Errorf("suppressed counts: %v", c)
	}
}

func TestSpikeDetector(t *testing.T) {
	s := &SpikeDetector{Threshold: 50, Window: 30 * time.Second}
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	fired := 0
	for i := range 200 {
		now := start.Add(time.Duration(i) * 100 * time.Millisecond)
		if sp := s.Observe(now, "ro/a", logs.Line{Pod: "p", Text: "ERROR db: connection refused"}); sp != nil {
			fired++
			if sp.Count < 50 || !strings.Contains(sp.Top, "connection refused") {
				t.Errorf("spike %+v", sp)
			}
		}
	}
	if fired != 1 {
		t.Errorf("fired %d times during one burst", fired)
	}
	// quiet for a window: re-armed
	later := start.Add(2 * time.Minute)
	if sp := s.Observe(later, "ro/a", logs.Line{Pod: "p", Text: "INFO ok"}); sp != nil {
		t.Error("fired on an info line")
	}
	for i := range 60 {
		if sp := s.Observe(later.Add(time.Duration(i)*100*time.Millisecond), "ro/a", logs.Line{Pod: "p", Text: "ERROR again"}); sp != nil {
			fired++
		}
	}
	if fired != 2 {
		t.Errorf("did not re-arm: fired %d", fired)
	}
}
