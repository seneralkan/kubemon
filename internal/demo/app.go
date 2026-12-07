package demo

import (
	"context"
	"fmt"
	"sort"
	"time"

	kapp "github.com/seneralkan/kubemon/internal/app"
	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
)

// PlayApp plays the canary release of the checkout Rollout as part of an
// ArgoCD app with three Deployments next to it: checkout-worker rolls out the
// same version, checkout-consumer is not part of the release but one of its
// pods is OOMKilled and crash-loops for a while, and checkout-cron-api stays
// quiet. With o.Fail the canary aborts.
func PlayApp(ctx context.Context, o Options) (<-chan model.AppSnapshot, <-chan logs.Line) {
	if o.Step == 0 {
		o.Step = 1500 * time.Millisecond
	}
	out := make(chan model.AppSnapshot, 1)
	lines := make(chan logs.Line, 256)
	ro := newSim(lines, false, o.Step)
	worker := newDepSim(lines, app+"-worker", 2, 14, true)
	consumer := newDepSim(lines, app+"-consumer", 2, 9, false)
	cron := newDepSim(lines, app+"-cron-api", 1, 3, false)

	extra := map[int]func(){
		0: worker.start,
		2: func() { worker.ready(0); worker.retire(0) },
		3: func() { worker.drop(0); worker.add(1) },
		5: func() { worker.ready(1); worker.retire(1) },
		6: func() { worker.drop(1) },
		8: func() { consumer.oom(1) },
		9: func() { consumer.crashloop(1) },
		11: func() {
			consumer.runAgain(1)
		},
		13: func() { consumer.recover(1) },
	}
	tracker := kapp.NewTracker()
	base := model.AppSnapshot{App: app, Namespace: ns, MatchedBy: "annotation argocd.argoproj.io/tracking-id " + app}
	go func() {
		if !o.KeepOpen {
			defer close(out)
		}
		script := ro.script(o.Fail)
		for i, step := range script {
			step()
			if f := extra[i]; f != nil {
				f()
			}
			snaps := []model.Snapshot{ro.snapshot(), worker.snapshot(), consumer.snapshot(), cron.snapshot()}
			select {
			case out <- tracker.Build(time.Now(), base, snaps):
			case <-ctx.Done():
				return
			}
			if i == len(script)-1 {
				break
			}
			select {
			case <-time.After(o.Step):
			case <-ctx.Done():
				return
			}
		}
		if o.KeepOpen {
			<-ctx.Done()
		}
	}()
	return out, lines
}

// depSim is a Deployment with a rolling update from its old to its new
// revision (when released) and pods that can crash.
type depSim struct {
	lines      chan<- logs.Line
	name       string
	replicas   int32
	generation int64
	revision   int64 // of the serving revision before the release
	released   bool  // part of the release: rolls from old to hash once started
	started    bool
	hash, old  string // new and old revision hashes
	pods       map[string]*model.Pod
	ids        []string // pod ids of the new revision, in order of creation
	oldIDs     []string
	events     []model.Event
}

func newDepSim(lines chan<- logs.Line, name string, replicas int32, revision int64, released bool) *depSim {
	d := &depSim{
		lines: lines, name: name, replicas: replicas, generation: revision, revision: revision, released: released,
		hash: hashOf(name, revision+1), old: hashOf(name, revision), pods: map[string]*model.Pod{},
	}
	if !released {
		d.hash = d.old
	}
	created := time.Now().Add(-73 * time.Hour)
	for i := range replicas {
		id := []string{"t4f0q", "p8r1c", "n2c6v"}[i%3]
		hash := d.hash
		if released { // the release has not started yet: the old revision serves
			hash = d.old
		}
		p := d.addPod(hash, id, created.Add(time.Duration(i)*time.Second))
		running(p, true)
		if released {
			d.oldIDs = append(d.oldIDs, id)
		} else {
			d.ids = append(d.ids, id)
		}
	}
	return d
}

func hashOf(name string, revision int64) string {
	h := uint32(2166136261)
	for _, c := range fmt.Sprintf("%s-%d", name, revision) {
		h = (h ^ uint32(c)) * 16777619
	}
	return fmt.Sprintf("%09x", h)[:9]
}

func (d *depSim) podName(hash, id string) string { return d.name + "-" + hash + "-" + id }

func (d *depSim) image(hash string) string {
	if hash == d.hash && d.released {
		return newImage
	}
	return stableImage
}

func (d *depSim) addPod(hash, id string, created time.Time) *model.Pod {
	p := &model.Pod{
		Name: d.podName(hash, id), Namespace: ns, Hash: hash, Created: created, Total: 1,
		Phase: "Pending", Status: "Pending", Node: "ip-10-0-4-" + fmt.Sprint(10+len(d.pods)),
		Containers: []model.Container{{Name: "app", Image: d.image(hash), State: "Waiting"}},
	}
	d.pods[p.Name] = p
	return p
}

func (d *depSim) event(typ, reason, obj, msg string) {
	d.events = append(d.events, model.Event{Time: time.Now(), Type: typ, Reason: reason, Message: msg, Object: obj, Count: 1})
}

func (d *depSim) log(pod, text string, previous bool) {
	select {
	case d.lines <- logs.Line{Time: time.Now(), Pod: pod, Container: "app", Text: text, Previous: previous}:
	default:
	}
}

// start begins the rolling update: one new pod.
func (d *depSim) start() {
	d.started = true
	d.generation++
	d.event("Normal", "ScalingReplicaSet", "Deployment/"+d.name, fmt.Sprintf("Scaled up replica set %s-%s from 0 to 1", d.name, d.hash))
	d.add(0)
}

// add creates new pod number i.
func (d *depSim) add(i int) {
	id := []string{"v7b2m", "x3k9d", "h6q1z"}[i%3]
	p := d.addPod(d.hash, id, time.Now())
	creating(p)
	d.ids = append(d.ids, id)
	d.event("Normal", "Scheduled", "Pod/"+p.Name, "Successfully assigned "+ns+"/"+p.Name+" to "+p.Node)
}

func (d *depSim) newPod(i int) *model.Pod { return d.pods[d.podName(d.hash, d.ids[i])] }

func (d *depSim) ready(i int) {
	p := d.newPod(i)
	running(p, true)
	d.log(p.Name, "starting "+d.name+" 1.42.0 (commit 3f9a1c2, go1.27.4)", false)
	d.log(p.Name, "consuming orders.created (partitions 0-11)", false)
}

// retire terminates old pod number i.
func (d *depSim) retire(i int) {
	if p := d.pods[d.podName(d.old, d.oldIDs[i])]; p != nil {
		p.Deleting, p.Status = true, "Terminating"
		d.event("Normal", "ScalingReplicaSet", "Deployment/"+d.name,
			fmt.Sprintf("Scaled down replica set %s-%s from %d to %d", d.name, d.old, len(d.oldIDs)-i, len(d.oldIDs)-i-1))
	}
}

func (d *depSim) drop(i int) { delete(d.pods, d.podName(d.old, d.oldIDs[i])) }

func (d *depSim) oom(i int) {
	p := d.newPod(i)
	d.log(p.Name, "batch of 5000 orders loaded into memory", false)
	oom(p)
	d.event("Warning", "BackOff", "Pod/"+p.Name, "Back-off restarting failed container app in pod "+p.Name+"_"+ns)
}

func (d *depSim) crashloop(i int) {
	p := d.newPod(i)
	crashloop(p)
	d.log(p.Name, "batch of 5000 orders loaded into memory", true)
	d.log(p.Name, "fatal error: runtime: out of memory", true)
}

func (d *depSim) runAgain(i int) {
	p := d.newPod(i)
	running(p, false)
	d.log(p.Name, "starting "+d.name+" 1.41.0", false)
}

func (d *depSim) recover(i int) {
	p := d.newPod(i)
	running(p, true)
	d.log(p.Name, "consuming orders.created (partitions 6-11), batch size 500", false)
}

func (d *depSim) snapshot() model.Snapshot {
	s := model.Snapshot{
		Time:   time.Now(),
		Target: model.Target{Kind: "Deployment", Name: d.name, Namespace: ns, Selector: "app=" + d.name},
	}
	st := &model.RolloutStatus{
		Kind: "Deployment", Strategy: "RollingUpdate", Desired: d.replicas,
		Generation: d.generation, ObservedGeneration: d.generation,
	}
	cur, number := d.hash, d.revision+1
	if !d.started {
		cur, number = d.old, d.revision
	}
	newRev := &model.Revision{Name: d.name + "-" + cur, Hash: cur, Number: number, Images: []string{d.image(cur)}, Role: model.RoleNew}
	oldRev := &model.Revision{Name: d.name + "-" + d.old, Hash: d.old, Number: d.revision, Images: []string{stableImage}, Role: model.RoleOld}
	var total int32
	for _, p := range d.pods {
		s.Pods = append(s.Pods, clonePod(p))
		r := oldRev
		if p.Hash == cur {
			r = newRev
		}
		if p.Deleting {
			continue
		}
		r.Current++
		total++
		if p.Healthy() {
			r.Ready++
			r.Available++
			st.Ready++
		}
		if p.Hash == cur {
			st.Updated++
		}
	}
	newRev.Desired, oldRev.Desired = st.Updated, total-st.Updated
	st.Available = st.Ready
	st.CurrentHash = cur
	switch {
	case st.Updated < st.Desired:
		st.Phase, st.Message = model.PhaseProgressing, fmt.Sprintf("%d of %d new replicas updated", st.Updated, st.Desired)
	case total > st.Updated:
		st.Phase, st.Message = model.PhaseProgressing, fmt.Sprintf("%d old replicas pending termination", total-st.Updated)
	case st.Available < st.Updated:
		st.Phase, st.Message = model.PhaseProgressing, fmt.Sprintf("%d of %d updated replicas available", st.Available, st.Updated)
	default:
		st.Phase, st.Message = model.PhaseHealthy, fmt.Sprintf("%d of %d replicas available", st.Available, st.Desired)
	}
	sort.Slice(s.Pods, func(i, j int) bool {
		if !s.Pods[i].Created.Equal(s.Pods[j].Created) {
			return s.Pods[i].Created.After(s.Pods[j].Created)
		}
		return s.Pods[i].Name < s.Pods[j].Name
	})
	s.Revisions = []model.Revision{*newRev}
	if d.started {
		s.Revisions = append(s.Revisions, *oldRev)
	}
	s.Rollout = st
	s.Events = append([]model.Event(nil), d.events...)
	return s
}
