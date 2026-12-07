// Package argocd recognises the workloads ArgoCD deploys for an Application,
// from the tracking label or annotation ArgoCD writes on every resource it
// manages. It needs no access to ArgoCD itself, and no Kubernetes client.
package argocd

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Tracking metadata ArgoCD writes on the resources of an Application.
const (
	// DefaultLabelKey is the instance label of label tracking (the classic
	// default; configurable in ArgoCD as application.instanceLabelKey).
	DefaultLabelKey = "app.kubernetes.io/instance"
	// TrackingIDAnnotation is set by annotation tracking (the default in
	// newer ArgoCD): "<app>:<group>/<kind>:<namespace>/<name>".
	TrackingIDAnnotation = "argocd.argoproj.io/tracking-id"
)

// TrackingID is a parsed tracking-id annotation.
type TrackingID struct {
	App, Group, Kind, Namespace, Name string
}

// ParseTrackingID parses "<app>:<group>/<kind>:<namespace>/<name>". The group
// is empty for core resources.
func ParseTrackingID(s string) (TrackingID, bool) {
	app, rest, ok := strings.Cut(s, ":")
	if !ok || app == "" {
		return TrackingID{}, false
	}
	gk, nsName, ok := strings.Cut(rest, ":")
	if !ok {
		return TrackingID{}, false
	}
	group, kind, ok := strings.Cut(gk, "/")
	if !ok || kind == "" {
		return TrackingID{}, false
	}
	ns, name, ok := strings.Cut(nsName, "/")
	if !ok {
		ns, name = "", nsName // cluster-scoped
	}
	if name == "" {
		return TrackingID{}, false
	}
	return TrackingID{App: app, Group: group, Kind: kind, Namespace: ns, Name: name}, true
}

// Matcher recognises the workloads of one Application.
type Matcher struct {
	App      string
	LabelKey string // "" = DefaultLabelKey
}

func (m Matcher) labelKey() string { return cmp.Or(m.LabelKey, DefaultLabelKey) }

// Match reports whether obj (of the given API group and kind) belongs to the
// app, and the tracked app value that matched: NAME itself, or
// "<namespace>_NAME", which ArgoCD writes for apps outside its own namespace.
// how says which tracking matched, e.g. "label app.kubernetes.io/instance".
func (m Matcher) Match(obj metav1.Object, group, kind string) (value, how string, ok bool) {
	if v := obj.GetLabels()[m.labelKey()]; SameApp(v, m.App) {
		return v, "label " + m.labelKey(), true
	}
	if id, ok := ParseTrackingID(obj.GetAnnotations()[TrackingIDAnnotation]); ok && SameApp(id.App, m.App) &&
		// ArgoCD checks the id names this very object, so a copied manifest is not claimed.
		id.Group == group && id.Kind == kind && id.Namespace == obj.GetNamespace() && id.Name == obj.GetName() {
		return id.App, "annotation " + TrackingIDAnnotation, true
	}
	return "", "", false
}

// SameApp reports whether a tracked app value names app: equal, or app with a
// "<namespace>_" prefix.
func SameApp(value, app string) bool {
	if value == "" || app == "" {
		return false
	}
	if value == app {
		return true
	}
	i := strings.LastIndex(value, "_")
	return i > 0 && value[i+1:] == app
}

// AppOf returns the app an object is tracked under, by label or annotation,
// or "" when it carries neither.
func AppOf(obj metav1.Object, labelKey string) string {
	if v := obj.GetLabels()[cmp.Or(labelKey, DefaultLabelKey)]; v != "" {
		return v
	}
	if id, ok := ParseTrackingID(obj.GetAnnotations()[TrackingIDAnnotation]); ok {
		return id.App
	}
	return ""
}

// Candidate is an app seen in a namespace, with its number of workloads.
type Candidate struct {
	App       string
	Workloads int
}

func (c Candidate) String() string { return fmt.Sprintf("%s (%d)", c.App, c.Workloads) }

// Candidates lists the apps objs are tracked under, for an error message when
// want matched nothing: names containing want first, then by workload count,
// at most limit.
func Candidates(objs []metav1.Object, labelKey, want string, limit int) []Candidate {
	count := map[string]int{}
	for _, o := range objs {
		if a := AppOf(o, labelKey); a != "" {
			count[a]++
		}
	}
	out := make([]Candidate, 0, len(count))
	for a, n := range count {
		out = append(out, Candidate{a, n})
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		ca, cb := strings.Contains(a.App, want), strings.Contains(b.App, want)
		switch {
		case ca && !cb:
			return -1
		case cb && !ca:
			return 1
		}
		return cmp.Or(cmp.Compare(b.Workloads, a.Workloads), cmp.Compare(a.App, b.App))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
