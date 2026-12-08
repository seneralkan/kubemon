package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/app"
	"github.com/seneralkan/kubemon/internal/argocd"
	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/rollout"
)

type homeOptions struct {
	offline bool
	limit   int
	fields  []string
	output  string
}

func addHomeFlags(c *cobra.Command, o *homeOptions) {
	f := c.Flags()
	f.BoolVar(&o.offline, "offline", false, "do not call the cluster: only the context, namespace and hints (for session hooks)")
	f.IntVar(&o.limit, "limit", 50, "show at most this many workloads, releasing or unhealthy first")
	f.StringSliceVar(&o.fields, "fields", nil, "extra columns: "+strings.Join(agent.AppFields, ", "))
	f.StringVarP(&o.output, "output", "o", outTOON, "toon (the home view is always TOON)")
}

const homeLong = `With no arguments kubemon shows where it points (kubeconfig context,
cluster, namespace) and the Deployments and Argo Rollouts of the namespace,
the ones being released or not healthy first, in TOON: a compact format
that AI agents and people both read. It makes two read-only list calls.
--offline makes none.`

func newHomeCmd() *cobra.Command {
	var o homeOptions
	c := &cobra.Command{
		Use:   "home",
		Short: "Show the context, namespace and workloads that need attention (what kubemon with no arguments prints)",
		Long:  homeLong,
		Example: `  kubemon
  kubemon -n payments
  kubemon home --offline     # no cluster calls, for agent session hooks`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runHome(cmd.Context(), o) },
	}
	addHomeFlags(c, &o)
	return c
}

var rootHome homeOptions

func init() {
	rootCmd.AddCommand(newHomeCmd())
	addHomeFlags(rootCmd, &rootHome)
	rootCmd.Args = cobra.NoArgs
	rootCmd.Long += "\n\n" + homeLong
	rootCmd.RunE = func(cmd *cobra.Command, _ []string) error { return runHome(cmd.Context(), rootHome) }
}

func runHome(ctx context.Context, o homeOptions) error {
	agentErrors = true
	if o.output != outTOON {
		return fmt.Errorf("--output: the home view is always toon, got %q", o.output)
	}
	for _, f := range o.fields {
		if !contains(agent.AppFields, f) {
			return fmt.Errorf("--fields: unknown field %q, want one of %s", f, strings.Join(agent.AppFields, ", "))
		}
	}
	kctx, cluster, ns := kubeInfo()
	actx := agent.Ctx{Context: kctx, Cluster: cluster, Namespace: ns, Carry: carry(ns), Fields: o.fields, Now: time.Now()}
	h := agent.HomeInfo{Bin: binPath(), Offline: o.offline, Limit: o.limit}
	if o.offline {
		printDoc(agent.Home(actx, h))
		return nil
	}
	c, err := newClients()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	listed, err := rollout.ListWorkloads(ctx, c, c.Namespace, 500)
	if err != nil {
		h.Err = err
		printDoc(agent.Home(actx, h))
		return &exitError{code: 3}
	}
	ws := make([]model.WorkloadSnapshot, len(listed.Snapshots))
	for i, s := range listed.Snapshots {
		ws[i] = model.WorkloadSnapshot{Summary: app.Summarize(s), Snapshot: s}
	}
	app.Order(ws)
	for _, w := range ws {
		h.Workloads = append(h.Workloads, w.Summary)
	}
	h.Total, h.More, h.Notes = listed.Total, listed.More, listed.Notes
	var objs []metav1.Object
	for _, w := range listed.Workloads {
		objs = append(objs, w.Object())
	}
	for _, cand := range argocd.Candidates(objs, "", "", 10) {
		h.Apps = append(h.Apps, agent.HomeApp{Name: cand.App, Workloads: cand.Workloads})
	}
	printDoc(agent.Home(actx, h))
	return nil
}

// binPath is this executable's path with the home directory as ~.
func binPath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(filepath.Separator)) {
		p = "~" + p[len(home):]
	}
	return p
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
