package rollout

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"

	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/watch"
)

var (
	rolloutGVR     = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollouts"}
	analysisRunGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "analysisruns"}
)

const maxAnalysisRuns = 3

type rolloutSource struct {
	dyn    dynamic.Interface
	target model.Target
	// set by Start
	rollouts cache.GenericNamespaceLister
	runs     cache.GenericNamespaceLister // nil when the AnalysisRun CRD is not served or not readable
	// runsForbidden: RBAC hides AnalysisRuns, so they are rebuilt from events.
	runsForbidden bool
}

func newRolloutSource(ctx context.Context, c *kube.Clients, u *unstructured.Unstructured) (*rolloutSource, error) {
	sel, err := rolloutSelector(ctx, c, u)
	if err != nil {
		return nil, fmt.Errorf("rollout %s/%s: %w", u.GetNamespace(), u.GetName(), err)
	}
	return &rolloutSource{
		dyn:    c.Dynamic,
		target: model.Target{Kind: kindRollout, Name: u.GetName(), Namespace: u.GetNamespace(), Selector: sel},
	}, nil
}

// rolloutSelector is the label selector of the rollout's pods. A Rollout
// with spec.workloadRef has no selector of its own: it uses the one of the
// Deployment or ReplicaSet it references. Argo also publishes the selector it
// resolved in status.selector, the fallback when the reference can't be read.
func rolloutSelector(ctx context.Context, c *kube.Clients, u *unstructured.Unstructured) (string, error) {
	if _, ok, _ := unstructured.NestedMap(u.Object, "spec", "selector"); ok {
		return unstructuredSelector(u)
	}
	ref, hasRef, _ := unstructured.NestedMap(u.Object, "spec", "workloadRef")
	var refErr error
	if hasRef {
		var sel string
		sel, refErr = workloadRefSelector(ctx, c, u.GetNamespace(), str(ref, "kind"), str(ref, "name"))
		if refErr == nil {
			return sel, nil
		}
	}
	if st := str(u.Object, "status", "selector"); st != "" {
		if _, err := labels.Parse(st); err == nil {
			return st, nil
		}
	}
	if refErr != nil {
		return "", refErr
	}
	return selectorString(nil)
}

// workloadRefSelector reads the selector of the workload a Rollout references.
func workloadRefSelector(ctx context.Context, c *kube.Clients, ns, kind, name string) (string, error) {
	var sel *metav1.LabelSelector
	switch kind {
	case "Deployment":
		d, err := c.Kube.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("spec.workloadRef: get deployment %s: %w", name, err)
		}
		sel = d.Spec.Selector
	case "ReplicaSet":
		r, err := c.Kube.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("spec.workloadRef: get replicaset %s: %w", name, err)
		}
		sel = r.Spec.Selector
	default:
		return "", fmt.Errorf("spec.workloadRef: %s %s has no selector kubemon can read", kind, name)
	}
	if sel == nil {
		return "", fmt.Errorf("spec.workloadRef: %s %s has an empty selector", kind, name)
	}
	return selectorString(sel)
}

func (s *rolloutSource) Target() model.Target { return s.target }

func (s *rolloutSource) Start(ctx context.Context, notify func()) error {
	ns := s.target.Namespace
	_, err := s.dyn.Resource(rolloutGVR).Namespace(ns).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", s.target.Name).String(), Limit: 1})
	if err := listable(err, "rollouts.argoproj.io", ns); err != nil {
		return err
	}
	byName := dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.dyn, 0, ns, func(o *metav1.ListOptions) {
		o.FieldSelector = fields.OneTermEqualSelector("metadata.name", s.target.Name).String()
	})
	inf := byName.ForResource(rolloutGVR)
	if _, err := inf.Informer().AddEventHandler(notifyHandler(notify)); err != nil {
		return fmt.Errorf("add event handler: %w", err)
	}
	factories := []dynamicinformer.DynamicSharedInformerFactory{byName}

	var runs cache.GenericNamespaceLister
	_, err = s.dyn.Resource(analysisRunGVR).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
	switch {
	case err == nil:
		all := dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.dyn, 0, ns, nil)
		arInf := all.ForResource(analysisRunGVR)
		if _, err := arInf.Informer().AddEventHandler(notifyHandler(notify)); err != nil {
			return fmt.Errorf("add event handler: %w", err)
		}
		runs = arInf.Lister().ByNamespace(ns)
		factories = append(factories, all)
	case apierrors.IsForbidden(err):
		// Many teams may read Rollouts but not AnalysisRuns: fall back to events.
		s.runsForbidden = true
	case apierrors.IsNotFound(err):
		// AnalysisRuns not served: analysis is optional.
	default:
		return fmt.Errorf("list analysisruns: %w", err)
	}

	for _, f := range factories {
		f.Start(ctx.Done())
	}
	for _, f := range factories {
		for gvr, ok := range f.WaitForCacheSync(ctx.Done()) {
			if !ok {
				return fmt.Errorf("sync %v cache: %w", gvr, ctx.Err())
			}
		}
	}
	s.rollouts = inf.Lister().ByNamespace(ns)
	s.runs = runs
	return nil
}

func (s *rolloutSource) Status(rs []*appsv1.ReplicaSet, pods []model.Pod, events []model.Event) (*model.RolloutStatus, []model.Revision) {
	var u *unstructured.Unstructured
	if s.rollouts != nil {
		if obj, err := s.rollouts.Get(s.target.Name); err == nil {
			u, _ = obj.(*unstructured.Unstructured)
		}
	}
	if u == nil {
		return &model.RolloutStatus{Kind: kindRollout, Phase: model.PhaseDegraded,
			Message: fmt.Sprintf("rollout %s not found", s.target.Name)}, GroupRevisions(rs, pods)
	}
	var runs []*unstructured.Unstructured
	if s.runs != nil {
		objs, _ := s.runs.List(labels.Everything())
		for _, o := range objs {
			if r, ok := o.(*unstructured.Unstructured); ok {
				runs = append(runs, r)
			}
		}
	}
	st, revs := rolloutStatus(u, runs, rs, pods)
	if s.runsForbidden {
		st.Analysis = eventAnalyses(u, st.CurrentHash, events)
		st.AnalysisLimited = usesAnalysis(u.Object)
	}
	return st, revs
}

// rolloutStatus reads an Argo Rollout, its AnalysisRuns and ReplicaSets.
func rolloutStatus(u *unstructured.Unstructured, runs []*unstructured.Unstructured, rs []*appsv1.ReplicaSet, pods []model.Pod) (*model.RolloutStatus, []model.Revision) {
	obj := u.Object
	st := &model.RolloutStatus{
		Kind:        kindRollout,
		Generation:  u.GetGeneration(),
		Desired:     1,
		Updated:     int32(num(obj, "status", "updatedReplicas")),
		Ready:       int32(num(obj, "status", "readyReplicas")),
		Available:   int32(num(obj, "status", "availableReplicas")),
		StableHash:  str(obj, "status", "stableRS"),
		CurrentHash: str(obj, "status", "currentPodHash"),
		Message:     str(obj, "status", "message"),
	}
	if n, ok := intField(obj, "spec", "replicas"); ok {
		st.Desired = int32(n)
	}
	// Argo stores observedGeneration as a string; very old versions stored a spec hash.
	observed, observedKnown := intField(obj, "status", "observedGeneration")
	st.ObservedGeneration = observed

	paused, _, _ := unstructured.NestedBool(obj, "spec", "paused")
	pauseConds, _, _ := unstructured.NestedSlice(obj, "status", "pauseConditions")
	st.Paused = paused || len(pauseConds) > 0
	aborted, _, _ := unstructured.NestedBool(obj, "status", "abort")

	st.Phase = str(obj, "status", "phase")
	switch {
	case aborted:
		st.Phase = model.PhaseAborted
		if st.Message == "" {
			st.Message = "rollout aborted"
		}
	case observedKnown && observed < st.Generation:
		st.Phase = model.PhaseProgressing
		st.Message = "waiting for rollout spec update to be observed"
	case st.Paused && st.Phase != model.PhaseDegraded:
		st.Phase = model.PhasePaused
	case st.Phase == "":
		st.Phase = model.PhaseProgressing
	}
	if st.Message == "" {
		st.Message = fmt.Sprintf("%d of %d updated replicas available", st.Available, st.Updated)
	}

	revs := revisions(ownedBy(rs, u.GetUID()))
	if _, ok, _ := unstructured.NestedMap(obj, "spec", "strategy", "blueGreen"); ok {
		st.Strategy = "BlueGreen"
		st.ActiveService = str(obj, "spec", "strategy", "blueGreen", "activeService")
		st.PreviewService = str(obj, "spec", "strategy", "blueGreen", "previewService")
		st.ActiveHash = str(obj, "status", "blueGreen", "activeSelector")
		st.PreviewHash = str(obj, "status", "blueGreen", "previewSelector")
		if !aborted {
			st.PauseUntil, st.AwaitingPromotion = blueGreenPause(obj)
		}
		for i := range revs {
			revs[i].Role = role(revs[i].Hash, st.ActiveHash, model.RoleActive, st.PreviewHash, model.RolePreview)
		}
	} else {
		st.Strategy = "Canary"
		canaryStatus(obj, st, aborted)
		for i := range revs {
			revs[i].Role = role(revs[i].Hash, st.StableHash, model.RoleStable, st.CurrentHash, model.RoleCanary)
		}
	}

	st.Analysis = analyses(runs, u, st.CurrentHash)
	return st, prune(revs, pods)
}

// role returns primaryRole for hash == primary, secondaryRole for hash ==
// secondary (when it differs from primary), else RoleOld.
func role(hash, primary, primaryRole, secondary, secondaryRole string) string {
	switch hash {
	case "":
		return model.RoleOld
	case primary:
		return primaryRole
	case secondary:
		return secondaryRole
	}
	return model.RoleOld
}

func canaryStatus(obj map[string]any, st *model.RolloutStatus, aborted bool) {
	steps, _, _ := unstructured.NestedSlice(obj, "spec", "strategy", "canary", "steps")
	st.TotalSteps = len(steps)
	st.CurrentStep = st.TotalSteps
	if n, ok := intField(obj, "status", "currentStepIndex"); ok && int(n) < st.TotalSteps {
		st.CurrentStep = int(n)
	}
	for _, s := range steps {
		st.Steps = append(st.Steps, describeStep(s))
	}
	if st.CurrentStep < st.TotalSteps {
		st.StepDesc = st.Steps[st.CurrentStep]
		st.PauseUntil = pauseUntil(obj, steps[st.CurrentStep])
		step, _ := steps[st.CurrentStep].(map[string]any)
		_, timed, _ := unstructured.NestedFieldNoCopy(step, "pause", "duration")
		_, paused := pauseStart(obj, "CanaryPauseStep")
		st.AwaitingPromotion = paused && !aborted && step["pause"] != nil && !timed
	}

	if w, ok := intField(obj, "status", "canary", "weights", "canary", "weight"); ok {
		st.Weight = int32(w)
		return
	}
	switch {
	case aborted:
		st.Weight = 0
	case st.CurrentStep >= st.TotalSteps:
		st.Weight = 100
	default:
		for _, s := range steps[:st.CurrentStep+1] {
			if m, ok := s.(map[string]any); ok {
				if w, ok := intField(m, "setWeight"); ok {
					st.Weight = int32(w)
				}
			}
		}
	}
}

// pauseUntil is when the current pause step ends: the time Argo paused at
// (status.pauseConditions, reason CanaryPauseStep) plus the step's duration.
// Zero for any other step, or a pause that waits to be promoted.
func pauseUntil(obj map[string]any, step any) time.Time {
	m, _ := step.(map[string]any)
	d, ok, _ := unstructured.NestedFieldNoCopy(m, "pause", "duration")
	if !ok {
		return time.Time{}
	}
	var dur time.Duration
	switch v := d.(type) {
	case string: // "30s", "5m", "1h", or seconds without a unit
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			dur = time.Duration(n) * time.Second
		} else if dur, err = time.ParseDuration(v); err != nil {
			return time.Time{}
		}
	default:
		dur = time.Duration(num(m, "pause", "duration")) * time.Second
	}
	if t, _ := pauseStart(obj, "CanaryPauseStep"); !t.IsZero() {
		return t.Add(dur)
	}
	return time.Time{}
}

// blueGreenPause reads a BlueGreenPause: the time it auto-promotes
// (startTime + autoPromotionSeconds), or that it waits for a manual promote.
func blueGreenPause(obj map[string]any) (until time.Time, manual bool) {
	start, ok := pauseStart(obj, "BlueGreenPause")
	if !ok {
		return time.Time{}, false
	}
	auto, set, _ := unstructured.NestedBool(obj, "spec", "strategy", "blueGreen", "autoPromotionEnabled")
	secs, _ := intField(obj, "spec", "strategy", "blueGreen", "autoPromotionSeconds")
	if (auto || !set) && secs > 0 {
		if start.IsZero() {
			return time.Time{}, false
		}
		return start.Add(time.Duration(secs) * time.Second), false
	}
	return time.Time{}, true
}

// pauseStart finds the pause condition with reason in status.pauseConditions
// and returns its startTime, zero when it has none.
func pauseStart(obj map[string]any, reason string) (time.Time, bool) {
	conds, _, _ := unstructured.NestedSlice(obj, "status", "pauseConditions")
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if str(cm, "reason") == reason {
			t, _ := time.Parse(time.RFC3339, str(cm, "startTime"))
			return t, true
		}
	}
	return time.Time{}, false
}

// describeStep renders one canary step, e.g. "setWeight: 20" or "pause: 5m".
func describeStep(step any) string {
	m, ok := step.(map[string]any)
	if !ok || len(m) == 0 {
		return ""
	}
	switch {
	case m["setWeight"] != nil:
		return fmt.Sprintf("setWeight: %d", num(m, "setWeight"))
	case m["pause"] != nil:
		if d, ok, _ := unstructured.NestedFieldNoCopy(m, "pause", "duration"); ok {
			if s, isStr := d.(string); isStr {
				return "pause: " + s
			}
			return fmt.Sprintf("pause: %ds", num(m, "pause", "duration"))
		}
		return "pause (until promoted)"
	case m["analysis"] != nil:
		return withTemplates("analysis", m, "analysis")
	case m["experiment"] != nil:
		return withTemplates("experiment", m, "experiment")
	case m["setCanaryScale"] != nil:
		sc, _ := m["setCanaryScale"].(map[string]any)
		switch {
		case sc["replicas"] != nil:
			return fmt.Sprintf("setCanaryScale: %d replicas", num(sc, "replicas"))
		case sc["weight"] != nil:
			return fmt.Sprintf("setCanaryScale: %d%%", num(sc, "weight"))
		}
		return "setCanaryScale: match traffic weight"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0]
}

// withTemplates appends the step's template names: "analysis: success-rate".
func withTemplates(label string, m map[string]any, key string) string {
	tmpls, _, _ := unstructured.NestedSlice(m, key, "templates")
	var names []string
	for _, t := range tmpls {
		if tm, ok := t.(map[string]any); ok {
			if n := str(tm, "templateName"); n != "" {
				names = append(names, n)
			} else if n := str(tm, "name"); n != "" {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return label
	}
	return label + ": " + strings.Join(names, ", ")
}

// analyses summarizes the newest AnalysisRuns of the rollout's current revision.
func analyses(runs []*unstructured.Unstructured, owner *unstructured.Unstructured, hash string) []model.Analysis {
	var mine []*unstructured.Unstructured
	for _, r := range runs {
		if hash == "" || r.GetLabels()[watch.LabelRolloutsTemplateHash] != hash {
			continue
		}
		for _, ref := range r.GetOwnerReferences() {
			if ref.UID == owner.GetUID() {
				mine = append(mine, r)
				break
			}
		}
	}
	sort.SliceStable(mine, func(i, j int) bool {
		ti, tj := mine[i].GetCreationTimestamp(), mine[j].GetCreationTimestamp()
		if !ti.Equal(&tj) {
			return tj.Before(&ti)
		}
		return mine[i].GetName() > mine[j].GetName()
	})
	if len(mine) > maxAnalysisRuns {
		mine = mine[:maxAnalysisRuns]
	}

	var out []model.Analysis
	for _, r := range mine {
		out = append(out, analysis(r))
	}
	return out
}

// rolloutTypeLabel names what started an AnalysisRun: Step, Background,
// PrePromotion or PostPromotion.
const rolloutTypeLabel = "rollout-type"

// analysis summarizes one AnalysisRun: every metric of its spec, in spec
// order, with the results measured so far. A metric without results yet is
// Pending.
func analysis(r *unstructured.Unstructured) model.Analysis {
	a := model.Analysis{
		Name:    r.GetName(),
		Kind:    r.GetLabels()[rolloutTypeLabel],
		Phase:   str(r.Object, "status", "phase"),
		Message: str(r.Object, "status", "message"),
	}
	results := map[string]map[string]any{}
	var order []string
	rs, _, _ := unstructured.NestedSlice(r.Object, "status", "metricResults")
	for _, res := range rs {
		if m, ok := res.(map[string]any); ok {
			results[str(m, "name")] = m
			order = append(order, str(m, "name"))
		}
	}
	seen := map[string]bool{}
	specs, _, _ := unstructured.NestedSlice(r.Object, "spec", "metrics")
	for _, sp := range specs {
		spec, ok := sp.(map[string]any)
		if !ok || seen[str(spec, "name")] {
			continue
		}
		name := str(spec, "name")
		seen[name] = true
		a.Metrics = append(a.Metrics, metric(name, spec, results[name]))
	}
	for _, name := range order { // results whose spec is not readable
		if !seen[name] {
			seen[name] = true
			a.Metrics = append(a.Metrics, metric(name, nil, results[name]))
		}
	}
	return a
}

// metric merges a metric's spec (how many measurements) with its result
// (what was measured). Either may be nil.
func metric(name string, spec, res map[string]any) model.AnalysisMetric {
	m := model.AnalysisMetric{Name: name, Phase: "Pending"}
	if spec != nil {
		if n, ok := intField(spec, "count"); ok {
			m.Count = int32(n)
		} else if _, set, _ := unstructured.NestedFieldNoCopy(spec, "count"); !set {
			// No count: one measurement, or no limit when it repeats on an interval.
			if str(spec, "interval") == "" {
				m.Count = 1
			} else {
				m.Unbounded = true
			}
		}
		// A count that is not a number ("{{args.count}}") stays unknown.
	}
	if res == nil {
		return m
	}
	if p := str(res, "phase"); p != "" {
		m.Phase = p
	}
	m.Measured = int32(num(res, "count")) // measurements without an error
	m.Successful = int32(num(res, "successful"))
	m.Failed = int32(num(res, "failed"))
	m.Inconclusive = int32(num(res, "inconclusive"))
	m.Error = int32(num(res, "error"))
	m.DryRun, _, _ = unstructured.NestedBool(res, "dryRun")
	m.Message = str(res, "message")

	// The newest measurement may still be running without a value: show the
	// latest one that has a value, and the newest error message.
	ms, _, _ := unstructured.NestedSlice(res, "measurements")
	for _, meas := range ms[max(len(ms)-model.MaxMetricValues, 0):] {
		if mm, ok := meas.(map[string]any); ok {
			if f, ok := model.MetricNumber(str(mm, "value")); ok {
				m.Values = append(m.Values, f)
			}
		}
	}
	for i := len(ms) - 1; i >= 0; i-- {
		meas, ok := ms[i].(map[string]any)
		if !ok {
			continue
		}
		if m.Message == "" && str(meas, "phase") == "Error" {
			m.Message = str(meas, "message")
		}
		if v := str(meas, "value"); v != "" {
			m.Value = v
			break
		}
	}
	if m.Measured == 0 { // Argo's count leaves out errors; it is what completes a metric
		m.Measured = m.Successful + m.Failed + m.Inconclusive
	}
	return m
}

// intField reads a number that may be encoded as an integer, float or string.
func intField(obj map[string]any, path ...string) (int64, bool) {
	v, ok, _ := unstructured.NestedFieldNoCopy(obj, path...)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case float64:
		return int64(n), true
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	}
	return 0, false
}

func num(obj map[string]any, path ...string) int64 {
	n, _ := intField(obj, path...)
	return n
}

func str(obj map[string]any, path ...string) string {
	s, _, _ := unstructured.NestedString(obj, path...)
	return s
}

// Messages Argo records for AnalysisRuns: on the Rollout when a run changes
// phase ("Background Analysis Run 'web-h2-4' Status New: 'Error' Previous:
// 'Running'"), on the run when a metric completes ("Metric 'error-rate'
// Completed. Result: Successful") and when the run completes ("Analysis
// Completed. Result: Error").
var (
	runPhaseEvent    = regexp.MustCompile(`^(?:(\w+) )?Analysis Run '([^']+)' Status New: '(\w*)'`)
	metricPhaseEvent = regexp.MustCompile(`^Metric '([^']+)' Completed\. Result: (\w+)`)
	runDoneEvent     = regexp.MustCompile(`^Analysis Completed\. Result: (\w+)`)
)

// eventAnalyses rebuilds the AnalysisRuns of the current revision when RBAC
// does not allow reading them: from the run status the Rollout keeps and the
// events Argo records. Metric values and measurement counts are in neither.
// events are oldest first; the result is newest first, like analyses.
func eventAnalyses(u *unstructured.Unstructured, hash string, events []model.Event) []model.Analysis {
	if hash == "" {
		return nil
	}
	// Argo names a run <rollout>-<pod hash>-<revision>[-<step>|-pre|-post].
	prefix := u.GetName() + "-" + hash + "-"
	byName := map[string]*model.Analysis{}
	var order []string
	run := func(name string) *model.Analysis {
		if a := byName[name]; a != nil {
			return a
		}
		a := &model.Analysis{Name: name, Kind: runKind(strings.TrimPrefix(name, prefix)), Phase: "Running"}
		byName[name] = a
		order = append(order, name)
		return a
	}
	for _, e := range events {
		kind, name, _ := strings.Cut(e.Object, "/")
		switch {
		case kind == kindRollout && name == u.GetName():
			m := runPhaseEvent.FindStringSubmatch(e.Message)
			if m == nil || !strings.HasPrefix(m[2], prefix) {
				continue
			}
			a := run(m[2])
			if m[1] != "" {
				a.Kind = m[1]
			}
			if m[3] != "" {
				a.Phase = m[3]
			}
		case kind == "AnalysisRun" && strings.HasPrefix(name, prefix):
			if m := metricPhaseEvent.FindStringSubmatch(e.Message); m != nil {
				setMetricPhase(run(name), m[1], m[2])
			} else if m := runDoneEvent.FindStringSubmatch(e.Message); m != nil {
				run(name).Phase = m[1]
			}
		}
	}
	// The run status on the Rollout is the newest word while a run is current.
	for _, s := range []struct {
		kind string
		path []string
	}{
		{"Step", []string{"status", "canary", "currentStepAnalysisRunStatus"}},
		{"Background", []string{"status", "canary", "currentBackgroundAnalysisRunStatus"}},
		{"PrePromotion", []string{"status", "blueGreen", "prePromotionAnalysisRunStatus"}},
		{"PostPromotion", []string{"status", "blueGreen", "postPromotionAnalysisRunStatus"}},
	} {
		m, _, _ := unstructured.NestedMap(u.Object, s.path...)
		name := str(m, "name")
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		a := run(name)
		a.Kind = s.kind
		if p := str(m, "status"); p != "" {
			a.Phase = p
		}
		if msg := str(m, "message"); msg != "" {
			a.Message = msg
		}
	}
	var out []model.Analysis
	for i := len(order) - 1; i >= 0 && len(out) < maxAnalysisRuns; i-- {
		out = append(out, *byName[order[i]])
	}
	return out
}

// runKind guesses what started a run from its name after <rollout>-<hash>-:
// "4" is a background run, "4-2" a step run, "4-pre"/"4-post" blue-green ones.
func runKind(suffix string) string {
	_, rest, found := strings.Cut(suffix, "-")
	switch {
	case !found:
		return "Background"
	case rest == "pre":
		return "PrePromotion"
	case rest == "post":
		return "PostPromotion"
	}
	return "Step"
}

func setMetricPhase(a *model.Analysis, name, phase string) {
	for i := range a.Metrics {
		if a.Metrics[i].Name == name {
			a.Metrics[i].Phase = phase
			return
		}
	}
	a.Metrics = append(a.Metrics, model.AnalysisMetric{Name: name, Phase: phase})
}

// usesAnalysis reports whether the Rollout's strategy runs any AnalysisRun.
func usesAnalysis(obj map[string]any) bool {
	for _, path := range [][]string{
		{"spec", "strategy", "canary", "analysis"},
		{"spec", "strategy", "blueGreen", "prePromotionAnalysis"},
		{"spec", "strategy", "blueGreen", "postPromotionAnalysis"},
	} {
		if _, ok, _ := unstructured.NestedFieldNoCopy(obj, path...); ok {
			return true
		}
	}
	steps, _, _ := unstructured.NestedSlice(obj, "spec", "strategy", "canary", "steps")
	for _, s := range steps {
		if m, ok := s.(map[string]any); ok && m["analysis"] != nil {
			return true
		}
	}
	return false
}
