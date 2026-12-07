package app

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/seneralkan/kubemon/internal/model"
)

// Tracker turns per-workload snapshots into app snapshots: it summarizes
// each workload, remembers what changed since the start, and orders them.
// Not safe for concurrent use.
type Tracker struct {
	seen map[string]*history // per workload key
	ever bool                // a snapshot with workloads was built
}

type history struct {
	hash       string // newest revision when first seen
	generation int64
	late       bool // appeared after the first snapshot
	released   bool // seen in the middle of a release: pods of two revisions, not Healthy
	prev       model.WorkloadSummary
	prevHash   string
}

// NewTracker returns an empty tracker.
func NewTracker() *Tracker { return &Tracker{seen: map[string]*history{}} }

// Build makes the app snapshot at now from base (app, namespace, matchedBy,
// notes) and the snapshots of its workloads.
func (t *Tracker) Build(now time.Time, base model.AppSnapshot, snaps []model.Snapshot) model.AppSnapshot {
	a := base
	a.Time = now
	a.Workloads = make([]model.WorkloadSnapshot, 0, len(snaps))
	for _, s := range snaps {
		sum := Summarize(s)
		cur := currentHash(s)
		h := t.seen[sum.Key]
		isNew := h == nil
		if isNew {
			h = &history{hash: cur, generation: generation(s.Rollout), late: t.ever}
			t.seen[sum.Key] = h
		}
		if h.hash == "" { // the newest revision was not known yet
			h.hash = cur
		}
		if sum.Phase != model.PhaseHealthy && releasing(s) {
			h.released = true // kubemon may have started after the release did
		}
		sum.Changed = h.late || h.released || cur != "" && cur != h.hash || generation(s.Rollout) > h.generation

		switch {
		case isNew && h.late:
			sum.ChangedAt = now
		case !isNew:
			p := h.prev
			sum.ChangedAt = p.ChangedAt
			if p.Phase != sum.Phase || sum.Severity > p.Severity || sum.Changed && !p.Changed || cur != h.prevHash {
				sum.ChangedAt = now
			}
		}
		h.prev, h.prevHash = sum, cur
		a.Workloads = append(a.Workloads, model.WorkloadSnapshot{Summary: sum, Snapshot: s})
	}
	Order(a.Workloads)
	a.Phase = appPhase(a.Workloads)
	if len(a.Workloads) == 0 && t.ever {
		a.Phase = model.PhaseDegraded
		a.Notes = append(slices.Clone(a.Notes), "no workloads left")
	}
	if len(a.Workloads) > 0 {
		t.ever = true
	}
	return a
}

func currentHash(s model.Snapshot) string {
	if s.Rollout != nil {
		return s.Rollout.CurrentHash
	}
	return ""
}

// releasing reports pods of more than one revision running side by side.
func releasing(s model.Snapshot) bool {
	hashes := map[string]bool{}
	for _, p := range s.Pods {
		if !p.Deleting && p.Hash != "" {
			hashes[p.Hash] = true
		}
	}
	return len(hashes) > 1
}

func generation(r *model.RolloutStatus) int64 {
	if r == nil {
		return 0
	}
	return r.Generation
}

// appPhase sums up the workloads: the worst of Aborted, Degraded; Healthy
// when all are; Paused when nothing else moves; else Progressing. With no
// workloads it is Progressing (nothing found yet).
func appPhase(ws []model.WorkloadSnapshot) string {
	count := map[string]int{}
	for _, w := range ws {
		count[w.Summary.Phase]++
	}
	switch {
	case len(ws) == 0:
		return model.PhaseProgressing
	case count[model.PhaseAborted] > 0:
		return model.PhaseAborted
	case count[model.PhaseDegraded] > 0:
		return model.PhaseDegraded
	case count[model.PhaseHealthy] == len(ws):
		return model.PhaseHealthy
	case count[model.PhasePaused]+count[model.PhaseHealthy] == len(ws):
		return model.PhasePaused
	}
	return model.PhaseProgressing
}

// Order sorts workloads for display, in place: the ones that need attention
// (released in this session, or not healthy) first, most recent change first,
// then the worst; the quiet rest after, Rollouts first, by name.
func Order(ws []model.WorkloadSnapshot) {
	slices.SortStableFunc(ws, func(x, y model.WorkloadSnapshot) int {
		a, b := x.Summary, y.Summary
		if a.Attention() != b.Attention() {
			if a.Attention() {
				return -1
			}
			return 1
		}
		if a.Attention() {
			if c := b.ChangedAt.Compare(a.ChangedAt); c != 0 {
				return c
			}
			if c := cmp.Compare(b.Severity, a.Severity); c != 0 {
				return c
			}
		} else if (a.Kind == "Rollout") != (b.Kind == "Rollout") {
			if a.Kind == "Rollout" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
}

// Summarize makes the overview line of one workload. Changed and ChangedAt
// need history and are left to the Tracker.
func Summarize(s model.Snapshot) model.WorkloadSummary {
	sum := model.WorkloadSummary{
		Key:  s.Target.Kind + "/" + s.Target.Name,
		Kind: s.Target.Kind,
		Name: s.Target.Name,
	}
	for _, p := range s.Pods {
		sum.Restarts += p.Restarts
	}
	r := s.Rollout
	if r == nil {
		sum.Phase = model.PhaseProgressing
		return sum
	}
	sum.Phase, sum.Ready, sum.Desired = r.Phase, r.Ready, r.Desired
	sum.State = stateText(s)
	sum.Problem, sum.Severity = worstProblem(s)
	if sum.Severity == model.SeverityOK && r.Phase != model.PhaseHealthy {
		sum.Severity = model.SeverityWarn
	}
	return sum
}

// stateText is where a release stands, empty when it is done.
func stateText(s model.Snapshot) string {
	r := s.Rollout
	if r.Phase == model.PhaseHealthy {
		return ""
	}
	var parts []string
	switch r.Strategy {
	case "Canary":
		if r.TotalSteps > 0 {
			parts = append(parts, fmt.Sprintf("step %d/%d", min(r.CurrentStep+1, r.TotalSteps), r.TotalSteps))
		}
		parts = append(parts, fmt.Sprintf("%d%%", r.Weight))
	case "BlueGreen":
		if r.PreviewHash != "" && r.PreviewHash != r.ActiveHash {
			for _, rev := range s.Revisions {
				if rev.Hash == r.PreviewHash {
					parts = append(parts, fmt.Sprintf("preview %d/%d ready", rev.Ready, rev.Desired))
				}
			}
		}
	default:
		if r.Updated < r.Desired {
			parts = append(parts, fmt.Sprintf("updated %d/%d", r.Updated, r.Desired))
		}
	}
	switch {
	case r.AwaitingPromotion:
		parts = append(parts, "waiting for promote")
	case r.Paused:
		parts = append(parts, "paused")
	}
	return strings.Join(parts, " · ")
}

// worstProblem is the first of: a failed release, failed analysis, broken
// pods, a pause waiting for promotion, pods not ready.
func worstProblem(s model.Snapshot) (string, int) {
	r := s.Rollout
	if r.Failed() {
		return cmp.Or(r.Message, r.Phase), model.SeverityBad
	}
	for _, a := range r.Analysis {
		if a.Phase == "Failed" || a.Phase == "Error" {
			return strings.TrimSpace(a.Kind + " analysis " + strings.ToLower(a.Phase)), model.SeverityBad
		}
	}
	bad := map[string]int{}
	notReady := 0
	for _, p := range s.Pods {
		if p.Deleting || p.Phase == "Succeeded" {
			continue
		}
		switch {
		case model.BadStatus(p.Status):
			bad[p.Status]++
		case !p.Healthy():
			notReady++
		}
	}
	if len(bad) > 0 {
		statuses := make([]string, 0, len(bad))
		for st := range bad {
			statuses = append(statuses, st)
		}
		sort.Slice(statuses, func(i, j int) bool {
			if bad[statuses[i]] != bad[statuses[j]] {
				return bad[statuses[i]] > bad[statuses[j]]
			}
			return statuses[i] < statuses[j]
		})
		return statuses[0] + plural(bad[statuses[0]], " (%d pod)", " (%d pods)"), model.SeverityBad
	}
	if r.AwaitingPromotion {
		return "waiting for promote", model.SeverityWarn
	}
	if notReady > 0 {
		return plural(notReady, "%d pod not ready", "%d pods not ready"), model.SeverityWarn
	}
	return "", model.SeverityOK
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf(one, n)
	}
	return fmt.Sprintf(many, n)
}
