package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/seneralkan/kubemon/internal/argocd"
	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/rollout"
	"github.com/seneralkan/kubemon/internal/watch"
)

// AppConfig selects the workloads of an ArgoCD app to stream.
type AppConfig struct {
	Clients   *kube.Clients
	Namespace string
	App       string
	// Selector, when set, picks the workloads by label instead of ArgoCD tracking.
	Selector string
	// LabelKey is ArgoCD's instance label key ("" = app.kubernetes.io/instance).
	LabelKey string
	// ArgoCDNamespace is where the Application object is looked up; "" skips
	// that lookup. Any error reading it falls back to tracking metadata.
	ArgoCDNamespace string
	EventsSince     time.Time     // ignore events older than this
	EventLimit      int           // keep at most this many events per workload (0 = 100)
	Debounce        time.Duration // coalesce bursts of changes (0 = 150ms)
}

var applicationGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}

// maxCandidates bounds the apps listed when nothing matches.
const maxCandidates = 10

// StreamApp watches every Deployment and Argo Rollout of an app and returns a
// latest-wins channel of app snapshots, closed when ctx is done. It returns
// after all caches are synced, or an error when nothing matches.
func StreamApp(ctx context.Context, cfg AppConfig) (<-chan model.AppSnapshot, error) {
	if cfg.EventLimit == 0 {
		cfg.EventLimit = 100
	}
	if cfg.Debounce == 0 {
		cfg.Debounce = 150 * time.Millisecond
	}
	ns := cfg.Namespace
	changed := make(chan struct{}, 1)
	notify := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}

	shared := rollout.NewShared(cfg.Clients, ns)
	if err := shared.Start(ctx, notify); err != nil {
		return nil, err
	}
	d, err := newDiscovery(ctx, cfg, shared)
	if err != nil {
		return nil, err
	}
	if ws := d.workloads(); len(ws) == 0 {
		return nil, d.noMatch()
	}

	// What the namespace-wide watcher wakes up for: objects the matched
	// workloads control (their ReplicaSets, and the pods of those), and
	// events of the names they ever owned. Rebuilt on every snapshot.
	var interest atomic.Pointer[interestSet]
	interest.Store(&interestSet{})
	related := func(kind, name string) bool { return interest.Load().related(kind, name) }
	w := watch.New(cfg.Clients.Kube, ns, "", related)
	w.Wake(func(o metav1.Object) bool { return interest.Load().wakes(o) })
	if err := w.Start(ctx, notify); err != nil {
		return nil, err
	}

	tracker := NewTracker()
	seen := map[string]map[string]bool{} // per workload: names of pods and ReplicaSets it ever owned
	base := model.AppSnapshot{App: cfg.App, Namespace: ns, MatchedBy: d.matchedBy, Notes: d.notes}
	build := func() model.AppSnapshot {
		ws := d.workloads()
		rs := w.ReplicaSets()
		pods := w.Pods()
		owner := map[string]types.UID{} // ReplicaSet name → controlling workload UID
		next := &interestSet{uids: map[types.UID]bool{}, names: map[string]bool{}}
		for _, r := range rs {
			if ref := metav1.GetControllerOf(r); ref != nil {
				owner[r.Name] = ref.UID
			}
		}
		snaps := make([]model.Snapshot, 0, len(ws))
		for _, wl := range ws {
			names := seen[wl.Key()]
			if names == nil {
				names = map[string]bool{}
				seen[wl.Key()] = names
			}
			next.uids[wl.UID] = true
			next.names[wl.Name] = true
			next.prefixes = append(next.prefixes, wl.Name+"-")
			for _, r := range rs {
				if owner[r.Name] == wl.UID {
					names[r.Name] = true
					next.uids[r.UID] = true
				}
			}
			var mine []model.Pod
			for _, p := range pods {
				if p.ReplicaSet != "" && owner[p.ReplicaSet] == wl.UID {
					mine = append(mine, p)
					names[p.Name] = true
				}
			}
			for n := range names {
				next.names[n] = true
			}
			rel := workloadRelated(wl.Name, names)
			s := model.Snapshot{
				Time:   time.Now(),
				Target: model.Target{Kind: wl.Kind, Name: wl.Name, Namespace: ns, Selector: wl.Selector},
				Pods:   mine,
			}
			// All events, not only recent ones: an AnalysisRun may have started before kubemon.
			s.Rollout, s.Revisions = shared.Status(wl, rs, mine, w.Events(time.Time{}, rel, 0))
			s.Events = w.Events(cfg.EventsSince, rel, cfg.EventLimit)
			snaps = append(snaps, s)
		}
		interest.Store(next)
		return tracker.Build(time.Now(), base, snaps)
	}

	out := make(chan model.AppSnapshot, 1)
	go loop(ctx, changed, cfg.Debounce, build, out)
	notify() // initial snapshot
	return out, nil
}

// workloadRelated marks the events of one workload: itself, the
// AnalysisRuns and Experiments it creates, and what it ever owned.
func workloadRelated(name string, owned map[string]bool) func(kind, name string) bool {
	return func(kind, n string) bool {
		if n == name || owned[n] {
			return true
		}
		return (kind == "AnalysisRun" || kind == "Experiment") && strings.HasPrefix(n, name+"-")
	}
}

// interestSet is what a namespace-wide watcher wakes up for.
type interestSet struct {
	uids     map[types.UID]bool // workloads and their ReplicaSets
	names    map[string]bool    // workloads and every pod and ReplicaSet they owned
	prefixes []string           // "<workload>-": AnalysisRuns, Experiments
}

func (s *interestSet) wakes(o metav1.Object) bool {
	if s.uids == nil { // before the first snapshot
		return true
	}
	if s.uids[o.GetUID()] {
		return true
	}
	ref := metav1.GetControllerOf(o)
	return ref != nil && s.uids[ref.UID]
}

func (s *interestSet) related(kind, name string) bool {
	if s.names[name] {
		return true
	}
	if kind == "AnalysisRun" || kind == "Experiment" {
		for _, p := range s.prefixes {
			if strings.HasPrefix(name, p) {
				return true
			}
		}
	}
	return false
}

// discovery finds the workloads of the app among the shared Deployments and Rollouts.
type discovery struct {
	cfg       AppConfig
	shared    *rollout.Shared
	matcher   argocd.Matcher
	selector  labels.Selector // -l
	fromApp   map[string]bool // "Kind/Name" from the Application object, when it was readable
	matchedBy string
	notes     []string
}

func newDiscovery(ctx context.Context, cfg AppConfig, shared *rollout.Shared) (*discovery, error) {
	d := &discovery{cfg: cfg, shared: shared, matcher: argocd.Matcher{App: cfg.App, LabelKey: cfg.LabelKey}}
	if shared.RolloutsForbidden {
		d.notes = append(d.notes, "Rollouts not shown: no permission to list rollouts.argoproj.io in "+cfg.Namespace)
	}
	if cfg.Selector != "" {
		sel, err := labels.Parse(cfg.Selector)
		if err != nil {
			return nil, fmt.Errorf("invalid selector %q: %w", cfg.Selector, err)
		}
		d.selector = sel
		d.matchedBy = "selector " + cfg.Selector
		return d, nil
	}
	if cfg.ArgoCDNamespace != "" {
		d.readApplication(ctx)
	}
	return d, nil
}

// readApplication uses the resource list of the Application object when it
// can be read. Not found, forbidden or not installed: tracking metadata it is.
func (d *discovery) readApplication(ctx context.Context) {
	u, err := d.cfg.Clients.Dynamic.Resource(applicationGVR).Namespace(d.cfg.ArgoCDNamespace).Get(ctx, d.cfg.App, metav1.GetOptions{})
	if err != nil {
		return
	}
	res, _, _ := unstructured.NestedSlice(u.Object, "status", "resources")
	mine := map[string]bool{}
	elsewhere := map[string]bool{}
	for _, r := range res {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := m["kind"].(string)
		name, _ := m["name"].(string)
		rns, _ := m["namespace"].(string)
		if kind != "Deployment" && kind != "Rollout" {
			continue
		}
		if rns == d.cfg.Namespace {
			mine[kind+"/"+name] = true
		} else if rns != "" {
			elsewhere[rns] = true
		}
	}
	if len(mine) > 0 {
		d.fromApp = mine
		d.matchedBy = "Application " + d.cfg.ArgoCDNamespace + "/" + d.cfg.App
		if len(elsewhere) > 0 {
			d.notes = append(d.notes, fmt.Sprintf("the app also deploys workloads to %s (not watched)", joinKeys(elsewhere)))
		}
		return
	}
	if len(elsewhere) > 0 {
		d.notes = append(d.notes, fmt.Sprintf("Application %s/%s deploys its workloads to %s, not %s",
			d.cfg.ArgoCDNamespace, d.cfg.App, joinKeys(elsewhere), d.cfg.Namespace))
	}
}

func joinKeys(m map[string]bool) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), ", ")
}

// workloads returns the app's workloads from the current caches, and sets
// matchedBy from the first match when tracking metadata is used.
func (d *discovery) workloads() []rollout.Workload {
	var deps []*appsv1.Deployment
	var ros []*unstructured.Unstructured
	how, value := "", ""
	keep := func(o metav1.Object, group, kind string) bool {
		switch {
		case d.fromApp != nil:
			return d.fromApp[kind+"/"+o.GetName()]
		case d.selector != nil:
			return d.selector.Matches(labels.Set(o.GetLabels()))
		}
		v, h, ok := d.matcher.Match(o, group, kind)
		if ok && how == "" {
			how, value = h, v
		}
		return ok
	}
	for _, dep := range d.shared.Deployments() {
		if keep(dep, "apps", "Deployment") {
			deps = append(deps, dep)
		}
	}
	for _, ro := range d.shared.Rollouts() {
		if keep(ro, "argoproj.io", "Rollout") {
			ros = append(ros, ro)
		}
	}
	if how != "" && d.matchedBy == "" {
		if strings.HasPrefix(how, "label ") {
			d.matchedBy = how + "=" + value
		} else {
			d.matchedBy = how + " " + value
		}
	}
	return rollout.Workloads(deps, ros)
}

// noMatch is the error when the app has no workloads: it lists the apps
// that do have workloads in the namespace.
func (d *discovery) noMatch() error {
	var objs []metav1.Object
	for _, dep := range d.shared.Deployments() {
		objs = append(objs, dep)
	}
	for _, ro := range d.shared.Rollouts() {
		objs = append(objs, ro)
	}
	how := "by label " + argocdLabelKey(d.cfg.LabelKey) + " or annotation " + argocd.TrackingIDAnnotation
	switch {
	case d.selector != nil:
		how = "matching selector " + d.cfg.Selector
	case d.fromApp != nil:
		how = "from Application " + d.cfg.ArgoCDNamespace + "/" + d.cfg.App
	}
	msg := fmt.Sprintf("no Deployment or Rollout of app %q in namespace %s (looked %s)", d.cfg.App, d.cfg.Namespace, how)
	if cs := argocd.Candidates(objs, d.cfg.LabelKey, d.cfg.App, maxCandidates); len(cs) > 0 {
		names := make([]string, len(cs))
		for i, c := range cs {
			names[i] = c.String()
		}
		msg += "; apps seen here: " + strings.Join(names, ", ")
	} else {
		msg += "; no workload here carries ArgoCD tracking (try -l SELECTOR)"
	}
	for _, n := range d.notes {
		msg += "; " + n
	}
	return fmt.Errorf("%s", msg)
}

func argocdLabelKey(k string) string {
	if k == "" {
		return argocd.DefaultLabelKey
	}
	return k
}
