package model

import (
	"strings"
	"time"
)

// AppSnapshot is the state of every workload of one ArgoCD app.
type AppSnapshot struct {
	Time      time.Time `json:"time,omitzero"`
	App       string    `json:"app"`
	Namespace string    `json:"namespace"`
	// MatchedBy says how the workloads were found, e.g. "label
	// app.kubernetes.io/instance=shop" or "Application argocd/shop".
	MatchedBy string `json:"matchedBy"`
	// Phase sums up all workloads: Aborted or Degraded when any is, Healthy
	// when all are, else Paused or Progressing.
	Phase     string             `json:"phase"`
	Notes     []string           `json:"notes,omitempty"`     // e.g. "Rollouts not shown: no permission to list rollouts.argoproj.io"
	Workloads []WorkloadSnapshot `json:"workloads,omitempty"` // in display order: the ones that need attention first
}

// WorkloadSnapshot is one workload of an app.
type WorkloadSnapshot struct {
	Summary  WorkloadSummary `json:"summary"`
	Snapshot Snapshot        `json:"snapshot"` // the single-target view of this workload
}

// Severity of a workload summary.
const (
	SeverityOK   = 0 // healthy, nothing to look at
	SeverityWarn = 1 // on its way: progressing, paused, pods not ready yet
	SeverityBad  = 2 // broken until someone acts
)

// WorkloadSummary is one line of the app overview.
type WorkloadSummary struct {
	Key      string `json:"key"` // "Rollout/web": stable identity
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	State    string `json:"state,omitempty"` // "step 3/5 · 50%", "preview 4/4 ready · waiting for promote", "updated 2/4"
	Ready    int32  `json:"ready"`
	Desired  int32  `json:"desired"`
	Restarts int32  `json:"restarts"`
	Problem  string `json:"problem,omitempty"` // the worst problem, e.g. "CrashLoopBackOff (2 pods)"
	Severity int    `json:"severity"`          // one of the Severity* constants
	// Changed: a new revision or spec change was seen since kubemon started,
	// or the workload appeared after it started.
	Changed bool `json:"changed,omitempty"`
	// ChangedAt is the last change worth attention: new revision, phase
	// change, or a rise in severity. Ready counts do not move it.
	ChangedAt time.Time `json:"changedAt,omitzero"`
}

// Attention reports whether the workload belongs at the top of the overview:
// it is being released, or it is not healthy.
func (w WorkloadSummary) Attention() bool {
	return w.Changed || w.Phase != PhaseHealthy || w.Severity > SeverityOK
}

// Outcome reports whether the app release finished: done when every workload
// is Healthy, failed as soon as any is Degraded or Aborted (or all are gone).
func (a *AppSnapshot) Outcome() (done, failed bool) {
	if a == nil {
		return false, false
	}
	return a.Phase == PhaseHealthy, a.Phase == PhaseDegraded || a.Phase == PhaseAborted
}

// Workload returns the workload with key, or nil.
func (a *AppSnapshot) Workload(key string) *WorkloadSnapshot {
	if a == nil {
		return nil
	}
	for i := range a.Workloads {
		if a.Workloads[i].Summary.Key == key {
			return &a.Workloads[i]
		}
	}
	return nil
}

// ShortKind is the kubectl short name of a workload kind: "deploy", "ro".
func ShortKind(kind string) string {
	switch kind {
	case "Deployment":
		return "deploy"
	case "Rollout":
		return "ro"
	}
	return strings.ToLower(kind)
}

// badStatuses are pod statuses (and container reasons) that will not fix themselves.
var badStatuses = map[string]bool{
	"CrashLoopBackOff":           true,
	"Error":                      true,
	"OOMKilled":                  true,
	"ImagePullBackOff":           true,
	"ErrImagePull":               true,
	"InvalidImageName":           true,
	"CreateContainerConfigError": true,
	"CreateContainerError":       true,
	"RunContainerError":          true,
	"StartError":                 true,
	"ContainerStatusUnknown":     true,
	"Evicted":                    true,
	"Failed":                     true,
}

// BadStatus reports whether a kubectl-style pod status means the pod is
// broken until someone acts: CrashLoopBackOff, ImagePullBackOff, a non-zero
// exit, and so on. An "Init:" prefix is ignored.
func BadStatus(status string) bool {
	status = strings.TrimPrefix(status, "Init:")
	return badStatuses[status] || strings.HasPrefix(status, "ExitCode:") || strings.HasPrefix(status, "Signal:")
}
