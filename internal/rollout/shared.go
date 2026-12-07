package rollout

import (
	"context"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/model"
)

// Workload is one Deployment or Rollout of a group watched together.
type Workload struct {
	Kind     string // Deployment, Rollout
	Name     string
	UID      types.UID
	Selector string // label selector of its pods; "" when unknown
	// Folded are Deployments this Rollout takes over through spec.workloadRef:
	// shown as part of the Rollout, not on their own.
	Folded []string

	Deployment *appsv1.Deployment
	Rollout    *unstructured.Unstructured
}

// Key is "Kind/Name".
func (w Workload) Key() string { return w.Kind + "/" + w.Name }

// Object is the Kubernetes object of the workload.
func (w Workload) Object() metav1.Object {
	if w.Rollout != nil {
		return w.Rollout
	}
	return w.Deployment
}

// Group is the API group of the workload's kind.
func (w Workload) Group() string {
	if w.Kind == kindRollout {
		return rolloutGVR.Group
	}
	return "apps"
}

// Shared watches every Deployment, Argo Rollout and AnalysisRun in one
// namespace with one set of informers, and computes the status of any of
// them, for watching several workloads at once.
type Shared struct {
	kube      kubernetes.Interface
	dyn       dynamic.Interface
	namespace string

	// set by Start
	deployments appslisters.DeploymentLister
	rollouts    cache.GenericNamespaceLister // nil when Rollouts are not served or not readable
	runs        cache.GenericNamespaceLister // nil when AnalysisRuns are not served or not readable
	// RolloutsForbidden: Rollouts exist but RBAC does not allow listing them.
	RolloutsForbidden bool
	runsForbidden     bool
}

// NewShared creates the shared sources for one namespace.
func NewShared(c *kube.Clients, namespace string) *Shared {
	return &Shared{kube: c.Kube, dyn: c.Dynamic, namespace: namespace}
}

// Start runs the informers, calls notify on every change, and returns once
// caches are synced. Listing Deployments is required; Rollouts and
// AnalysisRuns are optional (not installed, or forbidden).
func (s *Shared) Start(ctx context.Context, notify func()) error {
	ns := s.namespace
	_, err := s.kube.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{Limit: 1})
	if err := listable(err, "deployments", ns); err != nil {
		return err
	}
	f := informers.NewSharedInformerFactoryWithOptions(s.kube, 0, informers.WithNamespace(ns))
	dInf := f.Apps().V1().Deployments()
	if _, err := dInf.Informer().AddEventHandler(notifyHandler(notify)); err != nil {
		return fmt.Errorf("add event handler: %w", err)
	}

	dyn := dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.dyn, 0, ns, nil)
	var rInf, arInf cache.SharedIndexInformer
	_, err = s.dyn.Resource(rolloutGVR).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
	switch {
	case err == nil:
		g := dyn.ForResource(rolloutGVR)
		rInf = g.Informer()
		s.rollouts = g.Lister().ByNamespace(ns)
	case apierrors.IsForbidden(err):
		s.RolloutsForbidden = true
	case apierrors.IsNotFound(err): // CRD not installed
	default:
		return fmt.Errorf("list rollouts.argoproj.io in namespace %s: %w", ns, err)
	}
	if rInf != nil {
		_, err = s.dyn.Resource(analysisRunGVR).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
		switch {
		case err == nil:
			g := dyn.ForResource(analysisRunGVR)
			arInf = g.Informer()
			s.runs = g.Lister().ByNamespace(ns)
		case apierrors.IsForbidden(err):
			s.runsForbidden = true
		case apierrors.IsNotFound(err):
		default:
			return fmt.Errorf("list analysisruns.argoproj.io in namespace %s: %w", ns, err)
		}
	}
	for _, inf := range []cache.SharedIndexInformer{rInf, arInf} {
		if inf == nil {
			continue
		}
		if _, err := inf.AddEventHandler(notifyHandler(notify)); err != nil {
			return fmt.Errorf("add event handler: %w", err)
		}
	}

	f.Start(ctx.Done())
	dyn.Start(ctx.Done())
	for typ, ok := range f.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return fmt.Errorf("sync %v cache: %w", typ, ctx.Err())
		}
	}
	for gvr, ok := range dyn.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return fmt.Errorf("sync %v cache: %w", gvr, ctx.Err())
		}
	}
	s.deployments = dInf.Lister()
	return nil
}

// Deployments lists the namespace's Deployments, by name.
func (s *Shared) Deployments() []*appsv1.Deployment {
	if s.deployments == nil {
		return nil
	}
	list, _ := s.deployments.Deployments(s.namespace).List(labels.Everything())
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// Rollouts lists the namespace's Argo Rollouts, by name.
func (s *Shared) Rollouts() []*unstructured.Unstructured {
	if s.rollouts == nil {
		return nil
	}
	return sortedByName(listUnstructured(s.rollouts))
}

func listUnstructured(l cache.GenericNamespaceLister) []*unstructured.Unstructured {
	if l == nil {
		return nil
	}
	objs, _ := l.List(labels.Everything())
	out := make([]*unstructured.Unstructured, 0, len(objs))
	for _, o := range objs {
		if u, ok := o.(*unstructured.Unstructured); ok {
			out = append(out, u)
		}
	}
	return out
}

func sortedByName(us []*unstructured.Unstructured) []*unstructured.Unstructured {
	sort.Slice(us, func(i, j int) bool { return us[i].GetName() < us[j].GetName() })
	return us
}

// Workloads turns Deployments and Rollouts into workloads: a Deployment that
// a Rollout in the list takes over through spec.workloadRef is folded into
// that Rollout instead of standing on its own.
func Workloads(deps []*appsv1.Deployment, ros []*unstructured.Unstructured) []Workload {
	byName := map[string]*appsv1.Deployment{}
	for _, d := range deps {
		byName[d.Name] = d
	}
	folded := map[string]bool{}
	var out []Workload
	for _, u := range ros {
		w := Workload{Kind: kindRollout, Name: u.GetName(), UID: u.GetUID(), Rollout: u}
		if _, ok, _ := unstructured.NestedMap(u.Object, "spec", "selector"); ok {
			w.Selector, _ = unstructuredSelector(u)
		}
		if ref, ok, _ := unstructured.NestedMap(u.Object, "spec", "workloadRef"); ok && str(ref, "kind") == kindDeployment {
			name := str(ref, "name")
			if d := byName[name]; d != nil {
				folded[name] = true
				w.Folded = append(w.Folded, name)
				if w.Selector == "" {
					w.Selector, _ = selectorString(d.Spec.Selector)
				}
			}
		}
		if w.Selector == "" {
			w.Selector = str(u.Object, "status", "selector")
		}
		out = append(out, w)
	}
	for _, d := range deps {
		if folded[d.Name] {
			continue
		}
		sel, _ := selectorString(d.Spec.Selector)
		out = append(out, Workload{Kind: kindDeployment, Name: d.Name, UID: d.UID, Selector: sel, Deployment: d})
	}
	return out
}

// Status computes the release progress of w from its object, the ReplicaSets
// of the namespace (only those w controls are used), the pods w owns, and the
// events of w and the objects it creates, oldest first.
func (s *Shared) Status(w Workload, rs []*appsv1.ReplicaSet, pods []model.Pod, events []model.Event) (*model.RolloutStatus, []model.Revision) {
	switch {
	case w.Deployment != nil:
		return deploymentStatus(w.Deployment, rs, pods)
	case w.Rollout != nil:
		st, revs := rolloutStatus(w.Rollout, listUnstructured(s.runs), rs, pods)
		if s.runsForbidden {
			st.Analysis = eventAnalyses(w.Rollout, st.CurrentHash, events)
			st.AnalysisLimited = usesAnalysis(w.Rollout.Object)
		}
		return st, revs
	}
	return &model.RolloutStatus{Kind: w.Kind, Phase: model.PhaseDegraded, Message: w.Key() + " not found"}, nil
}
