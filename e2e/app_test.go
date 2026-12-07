//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// createApp creates the workloads of ArgoCD app "shop" (see testdata/app.yaml;
// no ArgoCD needed) and waits until they are rolled out.
func (e *env) createApp(image string) {
	e.t.Helper()
	e.apply("app.yaml", struct {
		Image, Namespace string
		Argo             bool
	}{image, e.ns, haveArgo})
	for _, d := range []string{"api", "worker", "cron", "other"} {
		e.kubectl("rollout", "status", "deploy/"+d, "--timeout=3m")
	}
	if haveArgo {
		e.waitRolloutPhase("Healthy", 3*time.Minute)
	}
}

func TestAppWaitHealthy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createApp(imageOld)
	e.kubectl("set", "image", "deploy/api", "web="+imageNew)
	if haveArgo {
		e.setRolloutImage(imageNew)
	}

	r := e.kubemon(4*time.Minute, "app", "shop", "-o", "plain", "--wait", "--timeout", "3m")

	expectExit(t, r, 0)
	expectContains(t, "stdout", r.stdout,
		"app shop in "+e.ns, "matched by label app.kubernetes.io/instance=shop",
		"[deploy/api]", "[deploy/worker]", "[deploy/cron]", "1.28-alpine")
	if haveArgo {
		expectContains(t, "stdout", r.stdout, "[ro/web]")
	}
	if strings.Contains(r.stdout, "deploy/other") {
		t.Errorf("stdout shows deploy/other of app shop-other")
	}
	n := 3
	if haveArgo {
		n = 4
	}
	if !hasLine(r.stdout, fmt.Sprintf("final app shop: Healthy · %d/%d Healthy", n, n)) {
		t.Errorf("stdout has no final Healthy app line")
	}
}

func TestAppDegraded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createApp(imageOld)
	e.kubectl("patch", "deploy/worker", "--type", "strategic", "-p", fmt.Sprintf(
		`{"spec":{"progressDeadlineSeconds":20,"template":{"spec":{"containers":[{"name":"web","image":%q}]}}}}`, imageBad))

	r := e.kubemon(4*time.Minute, "app", "shop", "-o", "plain", "--wait", "--timeout", "3m")

	expectExit(t, r, 1)
	expectAny(t, "stdout", r.stdout, "ImagePullBackOff", "ErrImagePull")
	expectContains(t, "stderr", r.stderr, "release failed: deploy/worker Degraded")
	if !hasLine(r.stdout, "final app shop: Degraded") {
		t.Errorf("stdout has no final Degraded app line")
	}
}

func TestAppNoMatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.createApp(imageOld)

	r := e.kubemon(time.Minute, "app", "shp", "-o", "plain", "--wait", "--timeout", "30s")

	expectExit(t, r, 3)
	expectContains(t, "stderr", r.stderr, `no Deployment or Rollout of app "shp" in namespace `+e.ns, "apps seen here: shop (")
}
