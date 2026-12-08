package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/demo"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/redact"
	"github.com/seneralkan/kubemon/internal/toon"
	"github.com/seneralkan/kubemon/internal/ui"
)

func newDemoCmd() *cobra.Command {
	var o runOptions
	var fail, blueGreen, appMode bool
	var step time.Duration
	c := &cobra.Command{
		Use:   "demo",
		Short: "Play a simulated Argo Rollouts release to see the UI (no cluster needed)",
		Long: `Play a scripted canary release of a "checkout" Rollout through the real UI:
new pods starting, a failing readiness probe, a pod that is OOMKilled and goes
into CrashLoopBackOff, events and logs, analysis, and promotion to 100%.
With --blue-green the release is blue-green: the preview revision comes up,
a pre-promotion analysis checks it, the rollout waits for promote, the active
service switches and the old revision is scaled down after the delay.
With --app the canary is one workload of an ArgoCD app, watched like
'kubemon app': a worker Deployment rolls out next to it and a consumer
Deployment that is not part of the release crash-loops for a while.
With --fail the analysis fails and the rollout is aborted.`,
		Example: `  kubemon demo
  kubemon demo --fail
  kubemon demo --blue-green
  kubemon demo --app
  kubemon demo -o plain --step 300ms`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.validate(cmd); err != nil {
				return err
			}
			if appMode && blueGreen {
				return fmt.Errorf("--app plays the canary release; it cannot be combined with --blue-green")
			}
			if o.output == outTOON || o.output == outEvents {
				if o.output == outTOON && !cmd.Flags().Changed("step") {
					step = time.Millisecond // nothing to watch: play it at once
				}
				return demoAgent(cmd.Context(), o, demo.Options{Fail: fail, BlueGreen: blueGreen, Step: step}, appMode)
			}
			mode := ui.Mode(o.output)
			opts := demo.Options{Fail: fail, BlueGreen: blueGreen, Step: step, KeepOpen: mode == ui.ModeTUI}
			uo := ui.Options{Mode: mode, Out: cmd.OutOrStdout(), ShowLogs: true}
			if appMode {
				apps, lines := demo.PlayApp(cmd.Context(), opts)
				return ui.Run(cmd.Context(), uo, ui.Input{Apps: apps, Logs: lines})
			}
			snaps, lines := demo.Play(cmd.Context(), opts)
			return ui.Run(cmd.Context(), uo, ui.Input{Snapshots: snaps, Logs: lines})
		},
	}
	c.Flags().StringVarP(&o.output, "output", "o", "", "tui, plain, json, toon or events (default: tui on a terminal, plain otherwise)")
	c.Flags().BoolVar(&o.full, "full", false, "-o toon: every pod and event, no truncation")
	c.Flags().BoolVar(&fail, "fail", false, "the analysis fails and the rollout is aborted")
	c.Flags().BoolVar(&blueGreen, "blue-green", false, "play a blue-green release instead of a canary")
	c.Flags().BoolVar(&appMode, "app", false, "play the canary as one workload of an ArgoCD app, next to three Deployments")
	c.Flags().DurationVar(&step, "step", 1500*time.Millisecond, "time between steps of the script")
	o.logs = logsNone
	return c
}

func init() { rootCmd.AddCommand(newDemoCmd()) }

// demoAgent plays the demo for agents: -o toon prints the final document of
// the whole release, -o events streams its changes. The context is "demo",
// so nothing in it can be mistaken for a cluster.
func demoAgent(ctx context.Context, o runOptions, opts demo.Options, appMode bool) error {
	o.wait = true
	actx := agent.Ctx{
		Context: "demo", Namespace: "payments", Carry: "-n payments", Full: o.full, Now: time.Now(),
		Redact: &redact.Redactor{Off: o.noRedact}, EventsSince: o.eventsSince,
	}
	o.spikeCount, o.spikeWindow = 3, 30*time.Second // the demo logs a handful of errors, not hundreds
	o.timeout = agent.MaxEventsDuration
	began := time.Now()
	differ := agent.NewDiffer()
	if appMode {
		apps, lines := demo.PlayApp(ctx, opts)
		owners := map[string]string{}
		var last model.AppSnapshot
		r := agentRun[model.AppSnapshot]{
			o: o, actx: actx, began: began, workload: "app/checkout", sub: "demo --app", logsRef: "ro/checkout",
			diff: func(a model.AppSnapshot, at time.Time) []agent.Change {
				for _, w := range a.Workloads {
					for _, p := range w.Snapshot.Pods {
						owners[p.Name] = model.ShortKind(w.Summary.Kind) + "/" + w.Summary.Name
					}
				}
				last = a
				return differ.App(a, at)
			},
			owner: func(pod string) string { return owners[pod] },
			phase: func(a model.AppSnapshot) string { return a.Phase },
			body:  func(a model.AppSnapshot) *toon.Doc { actx.Now = time.Now(); return agent.App(actx, a, nil) },
		}
		got, ok := r.consume(apps, lines)
		done, failed := last.Outcome()
		var rows [][]any
		for _, w := range last.Workloads {
			if ro := w.Snapshot.Rollout; ro.Failed() {
				rows = append(rows, []any{model.ShortKind(w.Summary.Kind) + "/" + w.Summary.Name, ro.Phase, ro.Message})
			}
		}
		return r.finish(ctx, got, ok, done || failed, failed, rows)
	}
	snaps, lines := demo.Play(ctx, opts)
	r := agentRun[model.Snapshot]{
		o: o, actx: actx, began: began, workload: "ro/checkout", sub: "demo", logsRef: "ro/checkout",
		diff:  differ.Snapshot,
		owner: func(string) string { return "ro/checkout" },
		phase: func(s model.Snapshot) string { return s.Rollout.Phase },
		body:  func(s model.Snapshot) *toon.Doc { actx.Now = time.Now(); return agent.Rollout(actx, s, nil) },
	}
	last, ok := r.consume(snaps, lines)
	return r.finish(ctx, last, ok, ok && (last.Rollout.Done() || last.Rollout.Failed()), ok && last.Rollout.Failed(), nil)
}
