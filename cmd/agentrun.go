package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/toon"
)

// agentRun drives -o toon --wait and -o events for one target or an app:
// it diffs the snapshots into changes, and prints either one final
// document or a stream of event lines.
type agentRun[T any] struct {
	o        runOptions
	actx     agent.Ctx
	began    time.Time
	workload string // "ro/checkout", "app/shop", "selector app=x"
	sub      string // the kubemon subcommand that shows it: "rollout ro/checkout"
	logsRef  string // target for a `kubemon logs` hint, "" for none

	diff  func(T, time.Time) []agent.Change
	owner func(pod string) string // workload of a pod, for log spikes
	phase func(T) string
	body  func(T) *toon.Doc

	ev *agent.Events
	tl *agent.Timeline
}

// consume reads snapshots (and, for -o events, log lines for spike
// detection) until in is closed.
func (r *agentRun[T]) consume(in <-chan T, lines <-chan logs.Line) (last T, got bool) {
	r.tl = &agent.Timeline{Start: r.began}
	var spikes *agent.SpikeDetector
	if r.o.output == outEvents {
		r.ev = &agent.Events{Ctx: r.actx, W: os.Stdout, Lim: &agent.Limiter{}}
		r.ev.Start(r.workload, r.o.timeout)
		spikes = &agent.SpikeDetector{Threshold: r.o.spikeCount, Window: r.o.spikeWindow}
	}
	noted := false
	for in != nil {
		select {
		case s, ok := <-in:
			if !ok {
				in = nil
				continue
			}
			for _, c := range r.diff(s, time.Now()) {
				if r.ev != nil {
					r.ev.Change(c)
				} else {
					r.tl.Add(c)
				}
			}
			last, got = s, true
		case l, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if r.ev == nil {
				continue
			}
			if l.Err {
				if !noted {
					r.ev.Note(r.owner(l.Pod), "log spike detection limited: "+l.Text)
					noted = true
				}
				continue
			}
			if sp := spikes.Observe(time.Now(), r.owner(l.Pod), l); sp != nil {
				r.ev.Spike(*sp)
			}
		}
	}
	return last, got
}

// finish prints the result and returns the exit code as an error.
func (r *agentRun[T]) finish(waitCtx context.Context, last T, got, finished, failed bool, failedRows [][]any) error {
	outcome, exit := agent.OutcomeStopped, exitTimeout
	switch {
	case finished && failed:
		outcome, exit = agent.OutcomeFailed, exitFailed
	case finished:
		outcome, exit = agent.OutcomeHealthy, 0
	case errors.Is(waitCtx.Err(), context.DeadlineExceeded) && !r.o.wait:
		outcome = agent.OutcomeCapped
	case errors.Is(waitCtx.Err(), context.DeadlineExceeded):
		outcome = agent.OutcomeTimeout
	case !r.o.wait:
		exit = 0 // an interrupted stream without --wait: a normal way to quit
	}
	took := time.Since(r.began)

	if r.ev != nil {
		phase := ""
		if got {
			phase = r.phase(last)
		}
		help := r.actx.Cmd(r.sub)
		if outcome == agent.OutcomeFailed && r.logsRef != "" {
			help = r.actx.Cmd("logs "+r.logsRef, "--since "+sinceArg(took))
		}
		r.ev.End(r.workload, outcome, exit, phase, took, help, "", "")
	} else {
		if !got {
			return r.o.stopped(waitCtx, waitCtx.Err())
		}
		var help []string
		switch outcome {
		case agent.OutcomeFailed:
			if r.logsRef != "" {
				help = append(help, r.actx.Hint(r.actx.Cmd("logs "+r.logsRef, "--since "+sinceArg(took)), "for the errors and crashes of this release"))
			}
			help = append(help, r.actx.Hint(r.actx.Cmd(r.sub, "--full"), "for every pod and event"))
		case agent.OutcomeTimeout, agent.OutcomeStopped:
			help = append(help, r.actx.Hint(r.actx.Cmd(r.sub, "--wait --timeout 30m"), "to keep waiting"))
		}
		printDoc(agent.Final(outcome, exit, took, r.body(last), r.tl, failedRows, help))
	}
	if exit != 0 {
		return &exitError{code: exit}
	}
	return nil
}

// sinceArg is a --since value that covers a run of d: whole minutes, one more.
func sinceArg(d time.Duration) string {
	return fmt.Sprintf("%dm", int(d.Minutes())+2)
}
