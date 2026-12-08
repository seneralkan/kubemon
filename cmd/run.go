package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"k8s.io/klog/v2"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/app"
	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/rollout"
	"github.com/seneralkan/kubemon/internal/toon"
	"github.com/seneralkan/kubemon/internal/ui"
)

// Exit codes.
const (
	exitFailed  = 1 // release degraded or aborted
	exitTimeout = 2 // --wait timed out
)

// Log modes.
const (
	logsNone = "none"
	logsNew  = "new"
	logsAll  = "all"
)

type runOptions struct {
	output      string
	logs        string
	container   string
	tail        int64
	wait        bool
	timeout     time.Duration
	eventsSince time.Duration

	// For agents (-o toon, -o events).
	once        bool
	full        bool
	fields      []string
	noRedact    bool
	spikeCount  int
	spikeWindow time.Duration
	timeoutSet  bool // --timeout given
	logsSet     bool // --logs given
}

func addRunFlags(c *cobra.Command, o *runOptions) {
	f := c.Flags()
	f.StringVarP(&o.output, "output", "o", "", "tui, plain, json, toon (one TOON document for AI agents) or events (NDJSON stream of changes for agents) (default: tui on a terminal, plain otherwise)")
	f.StringVar(&o.logs, "logs", logsNone, "follow container logs: --logs (= new, newest revision only) or --logs=all; at most 20 pods")
	f.Lookup("logs").NoOptDefVal = logsNew
	f.StringVarP(&o.container, "container", "c", "", "only follow logs of this container")
	f.Int64Var(&o.tail, "tail", 20, "log lines to show when a container's stream starts (-1 = all)")
	f.BoolVarP(&o.wait, "wait", "w", false, "exit when the release finishes: 0 healthy, 1 failed/aborted, 2 timeout")
	f.DurationVar(&o.timeout, "timeout", 15*time.Minute, "give up waiting after this long (with --wait; a one-shot snapshot gives up after 30s)")
	f.DurationVar(&o.eventsSince, "events-since", 10*time.Minute, "also show events up to this long before start")
	f.BoolVar(&o.once, "once", false, "print one snapshot and exit (implied by -o toon without --wait)")
	f.BoolVar(&o.full, "full", false, "-o toon: every pod and event, no truncation")
	f.StringSliceVar(&o.fields, "fields", nil, "-o toon: extra columns of workload lists: "+strings.Join(agent.AppFields, ", "))
	f.BoolVar(&o.noRedact, "no-redact", false, "-o toon/events: do not mask secrets and e-mails in logs and messages")
	f.IntVar(&o.spikeCount, "spike-count", 50, "-o events: ERROR log lines within --spike-window that make a log spike")
	f.DurationVar(&o.spikeWindow, "spike-window", 30*time.Second, "-o events: window of --spike-count")
}

func (o *runOptions) validate(c *cobra.Command) error {
	switch o.logs {
	case logsNone, logsNew, logsAll:
	default:
		return fmt.Errorf("--logs must be none, new or all, got %q", o.logs)
	}
	if o.output == "" {
		o.output = string(ui.ModePlain)
		if term.IsTerminal(int(os.Stdout.Fd())) {
			o.output = string(ui.ModeTUI)
		}
	}
	switch o.output {
	case string(ui.ModeTUI), string(ui.ModePlain), string(ui.ModeJSON), outTOON, outEvents:
	default:
		return fmt.Errorf("--output must be tui, plain, json, toon or events, got %q", o.output)
	}
	if c != nil {
		o.timeoutSet = c.Flags().Changed("timeout")
		o.logsSet = c.Flags().Changed("logs")
	}
	agentMode := o.output == outTOON || o.output == outEvents
	switch {
	case o.noRedact && !agentMode:
		return fmt.Errorf("--no-redact only applies to -o toon or -o events")
	case (o.full || len(o.fields) > 0) && o.output != outTOON:
		return fmt.Errorf("--full and --fields only apply to -o toon")
	case o.once && o.wait:
		return fmt.Errorf("--once prints one snapshot; it cannot be combined with --wait")
	case o.once && (o.output == string(ui.ModeTUI) || o.output == outEvents):
		return fmt.Errorf("--once works with -o plain, json or toon")
	}
	for _, f := range o.fields {
		if !slices.Contains(agent.AppFields, f) {
			return fmt.Errorf("--fields: unknown field %q, want one of %s", f, strings.Join(agent.AppFields, ", "))
		}
	}
	if o.output == outEvents {
		if o.timeout > agent.MaxEventsDuration {
			return fmt.Errorf("--timeout %s is over the -o events cap of %s", o.timeout, agent.MaxEventsDuration)
		}
		if !o.logsSet {
			o.logs = logsNew // follow the new pods' logs for spike detection
		}
	}
	if o.snapshot() && !o.timeoutSet {
		o.timeout = snapshotTimeout
	}
	return nil
}

// snapshot reports a one-shot run: print the first snapshot and exit.
func (o *runOptions) snapshot() bool {
	return o.once || (o.output == outTOON && !o.wait)
}

func newClients() (*kube.Clients, error) {
	c, err := kube.New(configFlags)
	if errors.Is(err, kube.ErrNoKubeconfig) {
		return nil, &agent.Coded{Code: agent.CodeNoKubeconfig, Msg: err.Error(), Err: err, Help: agent.NoKubeconfigHelp}
	}
	return c, err
}

// start returns the context the whole command runs under: with --wait, a
// one-shot snapshot or an event stream it ends at --timeout, so slow lookups
// and cache syncs count against it too.
func (o *runOptions) start(parent context.Context) (context.Context, context.CancelFunc) {
	switch o.output {
	case string(ui.ModeTUI), outTOON, outEvents:
		// client-go logs watch errors to stderr, which would scribble over the
		// TUI or mix into an agent's captured output.
		klog.LogToStderr(false)
		klog.SetOutput(io.Discard)
	}
	if o.wait || o.snapshot() || o.output == outEvents {
		return context.WithTimeout(parent, o.timeout)
	}
	return context.WithCancel(parent)
}

// stopped turns an error caused by the run context ending (timeout or Ctrl+C)
// into the matching exit code; other errors pass through.
func (o *runOptions) stopped(ctx context.Context, err error) error {
	switch {
	case err == nil || ctx.Err() == nil:
		return err
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && o.snapshot():
		return &exitError{code: exitTimeout, msg: fmt.Sprintf("timed out after %s waiting for the first snapshot (caches did not sync: check list/watch permissions)", o.timeout)}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &exitError{code: exitTimeout, msg: fmt.Sprintf("timed out after %s waiting for the release", o.timeout)}
	case o.wait:
		return &exitError{code: exitTimeout, msg: "stopped before the release finished"}
	}
	return nil // interrupted without --wait: a normal way to quit
}

// run streams snapshots for src (or a bare selector when src is nil) into the UI.
// waitCtx comes from o.start.
func run(waitCtx context.Context, c *kube.Clients, src rollout.Source, selector string, o runOptions) error {
	ctx, cancel := context.WithCancel(waitCtx)
	defer cancel()
	began := time.Now()

	snaps, err := app.Stream(ctx, app.Config{
		Clients:     c,
		Namespace:   c.Namespace,
		Selector:    selector,
		Source:      src,
		EventsSince: time.Now().Add(-o.eventsSince),
	})
	if err != nil {
		return o.stopped(waitCtx, err)
	}
	if o.snapshot() {
		return snapshotOnce(waitCtx, snaps, o, func(s model.Snapshot) {
			var lines []logs.Line
			if o.logs != logsNone {
				lines = fetchLogs(c, logPods(s, o.logs), o)
			}
			printDoc(agent.Rollout(agentCtx(o), s, lines))
		}, func(ch <-chan model.Snapshot) error {
			return ui.Run(ctx, ui.Options{Mode: ui.Mode(o.output), Out: os.Stdout}, ui.Input{Snapshots: ch})
		})
	}

	var follower *logs.Follower
	var lines <-chan logs.Line
	if o.logs != logsNone && o.output != outTOON {
		follower = logs.NewFollower(c.Kube, c.Namespace, logs.Options{Container: o.container, TailLines: o.tail})
		lines = follower.Lines()
	}

	toUI := make(chan model.Snapshot, 1)
	var outcome int // 0 running/healthy, exitFailed
	finished := false
	teeDone := make(chan struct{})
	go func() {
		defer close(teeDone)
		defer close(toUI)
		for s := range snaps {
			if follower != nil {
				follower.Sync(ctx, logPods(s, o.logs))
			}
			app.Send(toUI, s)
			if o.wait {
				if done, failed := finishedState(s); done || failed {
					finished = true
					if failed {
						outcome = exitFailed
					}
					cancel()
					return
				}
			}
		}
	}()

	if o.output == outTOON || o.output == outEvents {
		actx := agentCtx(o)
		ref := ""
		if src != nil {
			ref = agent.Ref(src.Target())
		}
		sub := "rollout " + ref
		if ref == "" {
			sub = "pods -l " + selector
		}
		workload := ref
		if workload == "" {
			workload = "selector " + selector
		}
		differ := agent.NewDiffer()
		ar := agentRun[model.Snapshot]{
			o: o, actx: actx, began: began, workload: workload, sub: sub, logsRef: ref,
			diff:  differ.Snapshot,
			owner: func(string) string { return workload },
			phase: func(s model.Snapshot) string {
				if s.Rollout != nil {
					return s.Rollout.Phase
				}
				return ""
			},
			body: func(s model.Snapshot) *toon.Doc {
				var ls []logs.Line
				if o.logs != logsNone {
					ls = fetchLogs(c, logPods(s, o.logs), o)
				}
				return agent.Rollout(actx, s, ls)
			},
		}
		last, got := ar.consume(toUI, lines)
		cancel()
		<-teeDone
		return ar.finish(waitCtx, last, got, finished, outcome == exitFailed, nil)
	}

	uiErr := ui.Run(ctx, ui.Options{Mode: ui.Mode(o.output), Out: os.Stdout, ShowLogs: follower != nil}, ui.Input{Snapshots: toUI, Logs: lines})
	cancel()
	<-teeDone
	if uiErr != nil && !errors.Is(uiErr, context.Canceled) && !errors.Is(uiErr, context.DeadlineExceeded) {
		return uiErr
	}

	switch {
	case !o.wait:
		return nil
	case finished && outcome == exitFailed:
		return &exitError{code: exitFailed, msg: "release failed"}
	case finished:
		return nil
	case waitCtx.Err() != nil:
		return o.stopped(waitCtx, waitCtx.Err())
	default: // user quit the TUI
		return &exitError{code: exitTimeout, msg: "stopped before the release finished"}
	}
}

// snapshotOnce takes the first value, stops watching and prints it: as TOON
// for agents, else through the plain or JSON renderer.
func snapshotOnce[T any](waitCtx context.Context, in <-chan T, o runOptions, toonOut func(T), render func(<-chan T) error) error {
	var v T
	select {
	case s, ok := <-in:
		if !ok {
			return o.stopped(waitCtx, waitCtx.Err())
		}
		v = s
	case <-waitCtx.Done():
		return o.stopped(waitCtx, waitCtx.Err())
	}
	if o.output == outTOON {
		toonOut(v)
		return nil
	}
	ch := make(chan T, 1)
	ch <- v
	close(ch)
	return render(ch)
}

// fetchLogs reads the last lines of pods once, for -o toon. Its own short
// deadline: the run context may already be over when a --wait ends.
func fetchLogs(c *kube.Clients, pods []model.Pod, o runOptions) []logs.Line {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tail := o.tail
	if tail < 0 {
		tail = 0
	}
	lines, _, err := logs.Fetch(ctx, c.Kube, c.Namespace, pods, logs.FetchOptions{Container: o.container, TailLines: tail}, nil)
	if err != nil {
		return []logs.Line{{Time: time.Now(), Text: "logs unavailable: " + err.Error(), Err: true}}
	}
	if lines == nil {
		lines = []logs.Line{}
	}
	return lines
}

// finishedState reports whether a snapshot is terminal. With a rollout target
// that is its phase. A bare selector has no rollout object to ask, so done
// means settled: pods of a single revision only, none terminating, all healthy,
// and that revision at its desired count. Completed (Job) pods are ignored.
// It can never report failure.
func finishedState(s model.Snapshot) (done, failed bool) {
	if s.Rollout != nil {
		return s.Rollout.Done(), s.Rollout.Failed()
	}
	hashes := map[string]bool{}
	for _, p := range s.Pods {
		if p.Phase == "Succeeded" {
			continue
		}
		if !p.Healthy() {
			return false, false
		}
		hashes[p.Hash] = true
	}
	if len(hashes) != 1 {
		return false, false
	}
	if len(s.Revisions) > 0 {
		r := s.Revisions[0]
		if !hashes[r.Hash] || r.Desired == 0 || r.Ready < r.Desired {
			return false, false
		}
	}
	return true, false
}

// maxLogPods caps concurrent log streams; pods are newest first.
const maxLogPods = 20

// logPods picks which pods to follow logs for.
func logPods(s model.Snapshot, mode string) []model.Pod {
	newest := ""
	if mode == logsNew {
		switch {
		case s.Rollout != nil:
			newest = s.Rollout.CurrentHash
			if newest == "" {
				return nil // the new revision is not known yet
			}
		case len(s.Revisions) > 0:
			newest = s.Revisions[0].Hash
		}
	}
	var out []model.Pod
	for _, p := range s.Pods {
		if len(out) == maxLogPods {
			break
		}
		if newest == "" || p.Hash == newest {
			out = append(out, p)
		}
	}
	return out
}
