package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/seneralkan/kubemon/internal/demo"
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
			if err := o.validate(); err != nil {
				return err
			}
			mode := ui.Mode(o.output)
			opts := demo.Options{Fail: fail, BlueGreen: blueGreen, Step: step, KeepOpen: mode == ui.ModeTUI}
			uo := ui.Options{Mode: mode, Out: cmd.OutOrStdout(), ShowLogs: true}
			if appMode {
				if blueGreen {
					return fmt.Errorf("--app plays the canary release; it cannot be combined with --blue-green")
				}
				apps, lines := demo.PlayApp(cmd.Context(), opts)
				return ui.Run(cmd.Context(), uo, ui.Input{Apps: apps, Logs: lines})
			}
			snaps, lines := demo.Play(cmd.Context(), opts)
			return ui.Run(cmd.Context(), uo, ui.Input{Snapshots: snaps, Logs: lines})
		},
	}
	c.Flags().StringVarP(&o.output, "output", "o", "", "tui, plain or json (default: tui on a terminal, plain otherwise)")
	c.Flags().BoolVar(&fail, "fail", false, "the analysis fails and the rollout is aborted")
	c.Flags().BoolVar(&blueGreen, "blue-green", false, "play a blue-green release instead of a canary")
	c.Flags().BoolVar(&appMode, "app", false, "play the canary as one workload of an ArgoCD app, next to three Deployments")
	c.Flags().DurationVar(&step, "step", 1500*time.Millisecond, "time between steps of the script")
	o.logs = logsNone
	return c
}

func init() { rootCmd.AddCommand(newDemoCmd()) }
