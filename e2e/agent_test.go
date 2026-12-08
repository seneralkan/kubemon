//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Agent output: -o toon, -o events, the home view and kubemon logs.

func TestToonSnapshotHealthy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createDeployment(imageOld)

	start := time.Now()
	r := e.kubemon(time.Minute, "rollout", "deploy/web", "-o", "toon")

	expectExit(t, r, 0)
	expectContains(t, "stdout", r.stdout, "workload: deploy/web", "context: "+kubeContext, "namespace: "+e.ns,
		"phase: Healthy", "releasing: false", "pods: 2 · 2 healthy")
	if strings.Index(r.stdout, "context:") > strings.Index(r.stdout, "phase:") {
		t.Errorf("context must come before cluster data")
	}
	if r.stderr != "" {
		t.Errorf("stderr is not empty: %s", r.stderr)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("one snapshot took %s", d)
	}
}

func TestToonWaitDegraded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createDeployment(imageOld)
	e.kubectl("patch", "deploy/web", "--type", "strategic", "-p", fmt.Sprintf(
		`{"spec":{"progressDeadlineSeconds":20,"template":{"spec":{"containers":[{"name":"web","image":%q}]}}}}`, imageBad))

	r := e.kubemon(4*time.Minute, "rollout", "deploy/web", "-o", "toon", "--wait", "--timeout", "3m")

	expectExit(t, r, 1)
	expectContains(t, "stdout", r.stdout, "outcome: failed", "exit: 1", "timeline[", "phase: Degraded")
	expectAny(t, "stdout", r.stdout, "ImagePullBackOff", "ErrImagePull")
	if strings.Count(r.stdout, "outcome:") != 1 || strings.Contains(r.stdout, "final ") {
		t.Errorf("want one final document, not a stream")
	}
}

func TestToonNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	r := e.kubemon(time.Minute, "rollout", "deploy/nope", "-o", "toon")

	expectExit(t, r, 3)
	expectContains(t, "stdout", r.stdout, "code: not_found", "exit: 3", "help[")
	if r.stderr != "" {
		t.Errorf("an agent-mode error went to stderr: %s", r.stderr)
	}
}

func TestHomeView(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createDeployment(imageOld)

	r := e.kubemon(time.Minute)

	expectExit(t, r, 0)
	expectContains(t, "stdout", r.stdout, "description:", "context: "+kubeContext, "namespace: "+e.ns,
		"count: 1 of 1 total", "deploy/web,Healthy,2/2", "help[")
	if strings.Index(r.stdout, "context:") > strings.Index(r.stdout, "workloads[") {
		t.Errorf("context must come before the workloads")
	}

	off := e.kubemon(time.Minute, "home", "--offline")
	expectExit(t, off, 0)
	if strings.Contains(off.stdout, "deploy/web") {
		t.Errorf("offline home listed workloads:\n%s", off.stdout)
	}
}

func TestAppToon(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createApp(imageOld)

	r := e.kubemon(time.Minute, "app", "shop", "-o", "toon")

	expectExit(t, r, 0)
	expectContains(t, "stdout", r.stdout, "app: shop", "phase: Healthy", "deploy/api,Healthy", "deploy/worker,Healthy")
	if strings.Contains(r.stdout, "deploy/other") {
		t.Errorf("stdout shows deploy/other of app shop-other")
	}
}

func TestEventsDegraded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createDeployment(imageOld)
	e.kubectl("patch", "deploy/web", "--type", "strategic", "-p", fmt.Sprintf(
		`{"spec":{"progressDeadlineSeconds":20,"template":{"spec":{"containers":[{"name":"web","image":%q}]}}}}`, imageBad))

	r := e.kubemon(4*time.Minute, "rollout", "deploy/web", "-o", "events", "--wait", "--timeout", "3m")

	expectExit(t, r, 1)
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	var types []string
	podBad := false
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		if m["ctx"] != kubeContext || m["ns"] != e.ns {
			t.Errorf("line without ctx/ns: %s", l)
		}
		types = append(types, fmt.Sprint(m["type"]))
		if s := fmt.Sprint(m["status"]); m["type"] == "pod" && (s == "ImagePullBackOff" || s == "ErrImagePull") {
			podBad = true
		}
	}
	if types[0] != "start" || types[len(types)-1] != "end" {
		t.Errorf("types %v: want start first and end last", types)
	}
	if !podBad {
		t.Errorf("no pod line with ImagePullBackOff/ErrImagePull in %v", types)
	}
	expectContains(t, "end line", lines[len(lines)-1], `"outcome":"failed"`, `"exit":1`)
}

var counterLine = regexp.MustCompile(`line (\d+)`)

func counters(t *testing.T, out string) []int {
	t.Helper()
	var ns []int
	for _, m := range counterLine.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[1])
		ns = append(ns, n)
	}
	sort.Ints(ns)
	return ns
}

func cursorOf(t *testing.T, out string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if c, ok := strings.CutPrefix(l, "cursor: "); ok {
			return strings.Trim(c, `"`)
		}
	}
	t.Fatalf("no cursor in:\n%s", out)
	return ""
}

func TestLogsCursorAndRedaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply("logger.yaml", nil)
	e.kubectl("rollout", "status", "deploy/logger", "--timeout=3m")
	time.Sleep(2 * time.Second)

	r := e.kubemon(time.Minute, "logs", "deploy/logger", "--since", "5m")
	expectExit(t, r, 0)
	expectContains(t, "stdout", r.stdout, "workload: deploy/logger", "redaction: on (", "levels[", "latest[", "[REDACTED]")
	for _, secret := range []string{"hunter2", "jane@example.com", "eyJhbGciOiJIUzI1NiJ9"} {
		if strings.Contains(r.stdout, secret) {
			t.Errorf("secret %q leaked:\n%s", secret, r.stdout)
		}
	}

	first := e.kubemon(time.Minute, "logs", "deploy/logger", "--since", "5m", "--grep", "^line ", "--full")
	expectExit(t, first, 0)
	time.Sleep(3 * time.Second)
	second := e.kubemon(time.Minute, "logs", "deploy/logger", "--grep", "^line ", "--full", "--after", cursorOf(t, first.stdout))
	expectExit(t, second, 0)

	a, b := counters(t, first.stdout), counters(t, second.stdout)
	if len(a) == 0 || len(b) == 0 {
		t.Fatalf("counters: first %v second %v", a, b)
	}
	all := append(a, b...)
	for i := 1; i < len(all); i++ {
		if all[i] != all[i-1]+1 {
			t.Fatalf("lines not contiguous across the cursor: ...%d, %d... (first ends %d, second starts %d)",
				all[i-1], all[i], a[len(a)-1], b[0])
		}
	}
}
