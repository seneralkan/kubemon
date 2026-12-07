package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/seneralkan/kubemon/internal/app"
	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/ui"
)

type appOptions struct {
	selector        string
	labelKey        string
	argocdNamespace string
}

func newAppCmd() *cobra.Command {
	var o runOptions
	var a appOptions
	c := &cobra.Command{
		Use:   "app NAME",
		Short: "Watch every Deployment and Argo Rollout of an ArgoCD app at once",
		Long: `Watch every Deployment and Argo Rollout of an ArgoCD app in one view: one
line per workload on top, the ones being released or not healthy first, and
the full release view of the selected one below.

Workloads are found by the tracking metadata ArgoCD writes on them, the label
app.kubernetes.io/instance (or --label-key) or the annotation
argocd.argoproj.io/tracking-id, so no access to ArgoCD is needed. When the
Application object can be read (in --argocd-namespace), its resource list is
used instead. -l picks workloads by any label selector.

With --wait it exits 0 once every workload is Healthy, 1 as soon as any is
Degraded or Aborted, and 2 on timeout.`,
		Example: `  kubemon app checkout -n payments
  kubemon app checkout --logs                   # logs of the selected workload's new pods
  kubemon app checkout -o plain --wait          # CI: exit 0/1/2 for the whole app
  kubemon app checkout --label-key argocd.argoproj.io/instance
  kubemon app checkout -l team=payments,tier=backend`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := o.validate(); err != nil {
				return err
			}
			c, err := newClients()
			if err != nil {
				return err
			}
			ctx, cancel := o.start(cmd.Context())
			defer cancel()
			return runApp(ctx, c, app.AppConfig{
				Clients:         c,
				Namespace:       c.Namespace,
				App:             args[0],
				Selector:        a.selector,
				LabelKey:        a.labelKey,
				ArgoCDNamespace: a.argocdNamespace,
				EventsSince:     time.Now().Add(-o.eventsSince),
			}, o)
		},
	}
	addRunFlags(c, &o)
	f := c.Flags()
	f.StringVarP(&a.selector, "selector", "l", "", "pick workloads by this label selector instead of ArgoCD tracking")
	f.StringVar(&a.labelKey, "label-key", "", "ArgoCD's instance label key (default app.kubernetes.io/instance)")
	f.StringVar(&a.argocdNamespace, "argocd-namespace", "argocd", `namespace of the ArgoCD Application object, read when allowed ("" to skip)`)
	return c
}

func init() { rootCmd.AddCommand(newAppCmd()) }

// runApp streams app snapshots into the UI. waitCtx comes from o.start.
func runApp(waitCtx context.Context, c *kube.Clients, cfg app.AppConfig, o runOptions) error {
	ctx, cancel := context.WithCancel(waitCtx)
	defer cancel()

	apps, err := app.StreamApp(ctx, cfg)
	if err != nil {
		return o.stopped(waitCtx, err)
	}

	var follower *logs.Follower
	var lines <-chan logs.Line
	if o.logs != logsNone {
		follower = logs.NewFollower(c.Kube, c.Namespace, logs.Options{Container: o.container, TailLines: o.tail})
		lines = follower.Lines()
	}

	// The TUI reports the workload it shows; logs follow it.
	var selected atomic.Pointer[string]
	reselect := make(chan struct{}, 1)
	onSelect := func(key string) {
		selected.Store(&key)
		select {
		case reselect <- struct{}{}:
		default:
		}
	}
	selectedKey := func() string {
		if k := selected.Load(); k != nil {
			return *k
		}
		return ""
	}

	toUI := make(chan model.AppSnapshot, 1)
	var failure string // set when the app failed
	finished := false
	teeDone := make(chan struct{})
	go func() {
		defer close(teeDone)
		defer close(toUI)
		var last *model.AppSnapshot
		for {
			select {
			case a, ok := <-apps:
				if !ok {
					return
				}
				last = &a
				if follower != nil {
					follower.Sync(ctx, appLogPods(a, o.logs, selectedKey()))
				}
				app.Send(toUI, a)
				if o.wait {
					if done, failed := a.Outcome(); done || failed {
						finished = true
						if failed {
							failure = appFailure(a)
						}
						cancel()
						return
					}
				}
			case <-reselect:
				if follower != nil && last != nil {
					follower.Sync(ctx, appLogPods(*last, o.logs, selectedKey()))
				}
			}
		}
	}()

	uiErr := ui.Run(ctx, ui.Options{Mode: ui.Mode(o.output), Out: os.Stdout, ShowLogs: follower != nil, OnSelect: onSelect},
		ui.Input{Apps: toUI, Logs: lines})
	cancel()
	<-teeDone
	if uiErr != nil && !errors.Is(uiErr, context.Canceled) && !errors.Is(uiErr, context.DeadlineExceeded) {
		return uiErr
	}

	switch {
	case !o.wait:
		return nil
	case finished && failure != "":
		return &exitError{code: exitFailed, msg: failure}
	case finished:
		return nil
	case waitCtx.Err() != nil:
		return o.stopped(waitCtx, waitCtx.Err())
	default: // user quit the TUI
		return &exitError{code: exitTimeout, msg: "stopped before the release finished"}
	}
}

// appFailure names the workloads that failed: "release failed:
// deploy/worker Degraded: progress deadline exceeded".
func appFailure(a model.AppSnapshot) string {
	var parts []string
	for _, w := range a.Workloads {
		if r := w.Snapshot.Rollout; r.Failed() {
			s := model.ShortKind(w.Summary.Kind) + "/" + w.Summary.Name + " " + r.Phase
			if r.Message != "" {
				s += ": " + r.Message
			}
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("release failed: app %s is %s", a.App, a.Phase)
	}
	return "release failed: " + strings.Join(parts, "; ")
}

// appLogPods picks the pods to follow: those of the selected workload, or
// without a selection (plain, JSON) of the workloads that need attention, in
// display order (all workloads with --logs=all); at most maxLogPods in total.
func appLogPods(a model.AppSnapshot, mode, selected string) []model.Pod {
	if mode == logsNone {
		return nil
	}
	if w := a.Workload(selected); w != nil {
		return logPods(w.Snapshot, mode)
	}
	var out []model.Pod
	for _, w := range a.Workloads {
		if mode == logsNew && !w.Summary.Attention() {
			continue
		}
		for _, p := range logPods(w.Snapshot, mode) {
			if len(out) == maxLogPods {
				return out
			}
			out = append(out, p)
		}
	}
	return out
}
