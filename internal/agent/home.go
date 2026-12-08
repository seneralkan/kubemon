package agent

import (
	"fmt"

	"github.com/seneralkan/kubemon/internal/model"
	"github.com/seneralkan/kubemon/internal/toon"
)

// Description is what kubemon is, in one sentence.
const Description = "Read-only release monitor for Kubernetes Deployments, Argo Rollouts and ArgoCD apps"

// HomeApp is an ArgoCD app seen in the namespace.
type HomeApp struct {
	Name      string
	Workloads int
}

// HomeInfo is what the home view shows.
type HomeInfo struct {
	Bin     string // executable path, home collapsed to ~
	Offline bool   // no cluster calls: context and hints only
	// Workloads in display order: releasing or unhealthy first.
	Workloads []model.WorkloadSummary
	Total     int
	More      bool // Total is a lower bound
	Limit     int
	Apps      []HomeApp
	Notes     []string
	Err       error // the cluster could not be listed
}

// Home is what `kubemon` prints with no arguments: what the tool is, where
// it points, and the workloads that need attention.
func Home(c Ctx, h HomeInfo) *toon.Doc {
	v := newView(c)
	d := toon.New()
	if h.Bin != "" {
		d.Field("bin", h.Bin)
	}
	d.Field("description", Description)
	v.header(d)
	if h.Offline {
		d.Field("mode", "offline: no cluster calls")
		d.List("help", []string{
			c.Hint(c.Cmd(""), "to list the workloads in this namespace (2 read-only list calls)"),
			c.Hint(c.Cmd("rollout <workload>"), "for one release: phase, step, pods, events"),
			c.Hint(c.Cmd("app <argocd-app>"), "for every workload of an ArgoCD app"),
		})
		return d
	}
	if h.Err != nil {
		code, msg, _ := Classify(h.Err)
		d.Field("error", v.text(msg, maxMessage))
		d.Field("code", code)
		d.List("help", []string{"Run `kubectl config current-context` to check which cluster is selected"})
		return d
	}
	if len(h.Workloads) == 0 {
		d.Field("workloads", "0 Deployments or Rollouts in namespace "+c.Namespace)
		for _, n := range h.Notes {
			d.Field("note", n)
		}
		d.List("help", []string{c.Hint("kubemon -n <namespace> -o toon", "to look at another namespace")})
		return d
	}
	total := fmt.Sprint(h.Total)
	if h.More {
		total += "+"
	}
	shown := h.Workloads
	if h.Limit > 0 && len(shown) > h.Limit {
		shown = shown[:h.Limit]
	}
	d.Field("count", fmt.Sprintf("%d of %s total", len(shown), total))
	attention := 0
	for _, w := range h.Workloads {
		if w.Attention() {
			attention++
		}
	}
	d.Field("attention", attention)
	v.workloadTable(d, shown)
	if len(h.Apps) > 0 {
		rows := make([][]any, len(h.Apps))
		for i, a := range h.Apps {
			rows[i] = []any{a.Name, a.Workloads}
		}
		d.Table("apps", []string{"app", "workloads"}, rows)
	}
	if len(h.Notes) > 0 {
		d.List("notes", h.Notes)
	}

	var help []string
	if attention > 0 {
		w := h.Workloads[0]
		ref := model.ShortKind(w.Kind) + "/" + w.Name
		help = append(help, c.Hint(c.Cmd("rollout "+ref), "for "+ref+"'s pods, events and analysis"))
	} else {
		help = append(help, c.Hint(c.Cmd("rollout <workload>"), "for one release: phase, step, pods, events"))
	}
	if len(h.Apps) > 0 {
		help = append(help, c.Hint(c.Cmd("app "+h.Apps[0].Name), "for every workload of an ArgoCD app"))
	}
	help = append(help, c.Hint(c.Cmd("rollout <workload>", "--wait --timeout 15m"), "to block until a release finishes"))
	if len(shown) < h.Total || h.More {
		help = append(help, c.Hint(c.Cmd("", "--limit 500"), fmt.Sprintf("for all %s workloads", total)))
	}
	d.List("help", help)
	return d
}
