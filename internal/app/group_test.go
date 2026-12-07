package app

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/seneralkan/kubemon/internal/argocd"
	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/model"
)

var (
	rolloutsGVR     = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	runsGVR         = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "analysisruns"}
	applicationsGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
)

func fakeClients(kubeObjs []runtime.Object, dynObjs ...runtime.Object) (*kube.Clients, *fake.Clientset) {
	kc := fake.NewClientset(kubeObjs...)
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		rolloutsGVR: "RolloutList", runsGVR: "AnalysisRunList", applicationsGVR: "ApplicationList",
	}, dynObjs...)
	return &kube.Clients{Kube: kc, Dynamic: dyn, Namespace: "ns"}, kc
}

func deployment(name, uid string, labels, ann map[string]string, healthy bool) *appsv1.Deployment {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(uid), Generation: 1, Labels: labels, Annotations: ann},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr(int32(1)),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "shop"}}, // overlapping on purpose
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1},
	}
	if healthy {
		d.Status.ReadyReplicas, d.Status.AvailableReplicas = 1, 1
	}
	return d
}

func replicaSet(name, ownerKind, ownerName, ownerUID, hash string) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "ns", UID: types.UID(name + "-uid"),
		Labels:          map[string]string{"app": "shop", "pod-template-hash": hash},
		OwnerReferences: []metav1.OwnerReference{{Kind: ownerKind, Name: ownerName, UID: types.UID(ownerUID), Controller: ptr(true)}},
	}, Spec: appsv1.ReplicaSetSpec{Replicas: ptr(int32(1))}}
}

func pod(name, rs, hash, waiting string) *corev1.Pod {
	st := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if waiting != "" {
		st = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waiting}}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "ns",
			Labels:          map[string]string{"app": "shop", "pod-template-hash": hash},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rs, UID: types.UID(rs + "-uid"), Controller: ptr(true)}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "app", Ready: waiting == "", State: st,
		}}},
	}
}

func rolloutObj(name, uid string, labels map[string]any, workloadRef string) *unstructured.Unstructured {
	spec := map[string]any{"replicas": int64(1), "strategy": map[string]any{"canary": map[string]any{}}}
	if workloadRef != "" {
		spec["workloadRef"] = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": workloadRef}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"name": name, "namespace": "ns", "uid": uid, "generation": int64(1), "labels": labels},
		"spec":     spec,
		"status": map[string]any{"phase": "Healthy", "observedGeneration": "1", "currentPodHash": "r1", "stableRS": "r1",
			"readyReplicas": int64(1), "availableReplicas": int64(1), "updatedReplicas": int64(1)},
	}}
}

func nextApp(t *testing.T, ch <-chan model.AppSnapshot, until func(model.AppSnapshot) bool) model.AppSnapshot {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s, ok := <-ch:
			if !ok {
				t.Fatal("stream closed")
			}
			if until == nil || until(s) {
				return s
			}
		case <-deadline:
			t.Fatal("no matching app snapshot")
		}
	}
}

func keys(a model.AppSnapshot) string {
	var ks []string
	for _, w := range a.Workloads {
		ks = append(ks, w.Summary.Key)
	}
	return strings.Join(ks, ",")
}

// TestStreamApp: a Rollout that takes over Deployment api through
// workloadRef, plus Deployment worker, all with overlapping pod selectors.
// Pods are attributed by owner, the folded Deployment is not its own row, an
// unrelated app is ignored, and workloads come and go while it runs.
func TestStreamApp(t *testing.T) {
	inst := map[string]string{argocd.DefaultLabelKey: "shop"}
	c, kc := fakeClients([]runtime.Object{
		deployment("api", "api-uid", inst, nil, true),
		deployment("worker", "worker-uid", inst, nil, false),
		deployment("other", "other-uid", map[string]string{argocd.DefaultLabelKey: "shop-other"}, nil, true),
		replicaSet("web-r1", "Rollout", "web", "web-uid", "r1"),
		replicaSet("worker-w1", "Deployment", "worker", "worker-uid", "w1"),
		replicaSet("other-o1", "Deployment", "other", "other-uid", "o1"),
		pod("web-r1-a", "web-r1", "r1", ""),
		pod("worker-w1-a", "worker-w1", "w1", "CrashLoopBackOff"),
		pod("other-o1-a", "other-o1", "o1", ""),
	}, rolloutObj("web", "web-uid", map[string]any{argocd.DefaultLabelKey: "shop"}, "api"))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snaps, err := StreamApp(ctx, AppConfig{Clients: c, Namespace: "ns", App: "shop", ArgoCDNamespace: "argocd", Debounce: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	first := nextApp(t, snaps, nil)
	if got, want := keys(first), "Deployment/worker,Rollout/web"; got != want {
		t.Fatalf("workloads = %s, want %s (worker first: it crash-loops)", got, want)
	}
	if first.MatchedBy != "label app.kubernetes.io/instance=shop" {
		t.Errorf("MatchedBy = %q", first.MatchedBy)
	}
	worker, web := first.Workloads[0], first.Workloads[1]
	if len(worker.Snapshot.Pods) != 1 || worker.Snapshot.Pods[0].Name != "worker-w1-a" {
		t.Errorf("worker pods = %+v", worker.Snapshot.Pods)
	}
	if len(web.Snapshot.Pods) != 1 || web.Snapshot.Pods[0].Name != "web-r1-a" {
		t.Errorf("web pods = %+v", web.Snapshot.Pods)
	}
	if worker.Summary.Problem != "CrashLoopBackOff (1 pod)" || worker.Summary.Severity != model.SeverityBad {
		t.Errorf("worker summary = %+v", worker.Summary)
	}
	if web.Summary.Phase != model.PhaseHealthy || web.Summary.Attention() {
		t.Errorf("web summary = %+v, want quiet and Healthy", web.Summary)
	}
	if first.Phase != model.PhaseProgressing {
		t.Errorf("app phase = %s, want Progressing", first.Phase)
	}

	// A workload of the app appears, tracked by annotation only.
	cron := deployment("cron", "cron-uid", nil, map[string]string{argocd.TrackingIDAnnotation: "shop:apps/Deployment:ns/cron"}, true)
	if _, err := kc.AppsV1().Deployments("ns").Create(ctx, cron, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	s := nextApp(t, snaps, func(a model.AppSnapshot) bool { return a.Workload("Deployment/cron") != nil })
	if w := s.Workload("Deployment/cron"); !w.Summary.Changed || w.Summary.ChangedAt.IsZero() {
		t.Errorf("late workload summary = %+v, want Changed", w.Summary)
	}

	// One goes away.
	if err := kc.AppsV1().Deployments("ns").Delete(ctx, "worker", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	s = nextApp(t, snaps, func(a model.AppSnapshot) bool { return a.Workload("Deployment/worker") == nil })
	if got := keys(s); got != "Deployment/cron,Rollout/web" {
		t.Errorf("workloads = %s", got)
	}
	if s.Phase != model.PhaseHealthy {
		t.Errorf("app phase = %s, want Healthy", s.Phase)
	}
	if done, failed := s.Outcome(); !done || failed {
		t.Errorf("Outcome = %v, %v; want done", done, failed)
	}
}

func TestStreamAppNoMatch(t *testing.T) {
	c, _ := fakeClients([]runtime.Object{
		deployment("a", "a-uid", map[string]string{argocd.DefaultLabelKey: "tgo-store-integration-service"}, nil, true),
		deployment("b", "b-uid", map[string]string{argocd.DefaultLabelKey: "payments"}, nil, true),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := StreamApp(ctx, AppConfig{Clients: c, Namespace: "ns", App: "tgo-store"})
	if err == nil || !strings.Contains(err.Error(), "apps seen here: tgo-store-integration-service (1), payments (1)") {
		t.Fatalf("err = %v, want the candidates", err)
	}
}

func TestStreamAppFromApplication(t *testing.T) {
	application := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "shop", "namespace": "argocd"},
		"status": map[string]any{"resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "ns", "name": "untracked"},
			map[string]any{"group": "", "kind": "Service", "namespace": "ns", "name": "untracked"},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "other-ns", "name": "x"},
		}},
	}}
	c, _ := fakeClients([]runtime.Object{deployment("untracked", "u-uid", nil, nil, true)}, application)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snaps, err := StreamApp(ctx, AppConfig{Clients: c, Namespace: "ns", App: "shop", ArgoCDNamespace: "argocd", Debounce: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	s := nextApp(t, snaps, nil)
	if keys(s) != "Deployment/untracked" || s.MatchedBy != "Application argocd/shop" {
		t.Errorf("workloads = %s by %q", keys(s), s.MatchedBy)
	}
	if len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "other-ns") {
		t.Errorf("notes = %q", s.Notes)
	}
}
