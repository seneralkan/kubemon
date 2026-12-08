package rollout

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/model"
)

// Listed is the one-shot list of a namespace's workloads.
type Listed struct {
	Workloads []Workload
	Snapshots []model.Snapshot // status from the objects alone, one per workload
	// Total is how many Deployments and Rollouts exist; More is true when
	// the lists were cut at the limit and Total is a lower bound.
	Total int
	More  bool
	Notes []string
}

// ListWorkloads lists the Deployments and Argo Rollouts of a namespace with
// two calls, and their status from the objects only: no pods, ReplicaSets
// or events are read, so the cost does not grow with the namespace. A
// crash-looping pod of an unchanged Deployment therefore shows as not ready,
// not as CrashLoopBackOff.
func ListWorkloads(ctx context.Context, c *kube.Clients, namespace string, limit int64) (Listed, error) {
	var out Listed
	deps, err := c.Kube.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{Limit: limit})
	if err != nil {
		return out, listable(err, "deployments", namespace)
	}
	out.Total = len(deps.Items)
	if deps.Continue != "" {
		out.More = true
		if n := deps.RemainingItemCount; n != nil {
			out.Total += int(*n)
		}
	}
	var ros []*unstructured.Unstructured
	ul, err := c.Dynamic.Resource(rolloutGVR).Namespace(namespace).List(ctx, metav1.ListOptions{Limit: limit})
	switch {
	case err == nil:
		for i := range ul.Items {
			ros = append(ros, &ul.Items[i])
		}
		out.Total += len(ul.Items)
		if ul.GetContinue() != "" {
			out.More = true
			if n := ul.GetRemainingItemCount(); n != nil {
				out.Total += int(*n)
			}
		}
	case apierrors.IsNotFound(err):
		// Argo Rollouts is not installed
	case apierrors.IsForbidden(err):
		out.Notes = append(out.Notes, "Rollouts not shown: no permission to list rollouts.argoproj.io")
	default:
		return out, fmt.Errorf("list rollouts in namespace %s: %w", namespace, err)
	}
	depPtrs := make([]*appsv1.Deployment, len(deps.Items))
	for i := range deps.Items {
		depPtrs[i] = &deps.Items[i]
	}
	out.Workloads = Workloads(depPtrs, sortedByName(ros))
	for _, w := range out.Workloads {
		snap := model.Snapshot{Target: model.Target{Kind: w.Kind, Name: w.Name, Namespace: namespace, Selector: w.Selector}}
		switch {
		case w.Deployment != nil:
			snap.Rollout, _ = deploymentStatus(w.Deployment, nil, nil)
		case w.Rollout != nil:
			snap.Rollout, _ = rolloutStatus(w.Rollout, nil, nil, nil)
		}
		out.Snapshots = append(out.Snapshots, snap)
	}
	return out, nil
}
