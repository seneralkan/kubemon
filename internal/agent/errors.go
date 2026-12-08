package agent

import (
	"context"
	"errors"
	"net"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/seneralkan/kubemon/internal/text"
	"github.com/seneralkan/kubemon/internal/toon"
)

// Error codes of a structured error.
const (
	CodeUsage        = "usage"
	CodeNotFound     = "not_found"
	CodeForbidden    = "forbidden"
	CodeNoKubeconfig = "no_kubeconfig"
	CodeUnreachable  = "unreachable"
	CodeTimeout      = "timeout"
	CodeStopped      = "stopped"
	CodeInternal     = "internal"
)

// NoKubeconfigHelp is how to fix a missing or unusable kubeconfig.
var NoKubeconfigHelp = []string{
	"Set KUBECONFIG or pass --kubeconfig with the path to your kubeconfig file",
	"Run `kubectl config current-context` to check which cluster is selected",
}

// Coded is an error that already knows its code and a fix-it hint.
type Coded struct {
	Code string
	Msg  string
	Help []string
	Err  error
}

func (e *Coded) Error() string { return e.Msg }
func (e *Coded) Unwrap() error { return e.Err }

// Classify maps an error to a code and a short message without raw
// client-go noise; the original text goes to detail when it says more.
func Classify(err error) (code, msg, detail string) {
	var c *Coded
	if errors.As(err, &c) {
		return c.Code, c.Msg, ""
	}
	msg = err.Error()
	short := msg
	if i := strings.Index(short, ": "); i > 0 && (apierrors.IsForbidden(err) || apierrors.IsNotFound(err)) {
		short = short[:i]
	}
	var netErr net.Error
	switch {
	case strings.HasPrefix(msg, "no ") && strings.Contains(msg, " named "),
		strings.HasPrefix(msg, "no Deployment or Rollout of app"):
		return CodeNotFound, msg, ""
	case apierrors.IsNotFound(err):
		return CodeNotFound, short, msg
	case apierrors.IsForbidden(err), strings.Contains(msg, "not allowed to list"):
		return CodeForbidden, short, msg
	case strings.HasPrefix(msg, "load kubeconfig"), strings.Contains(msg, "invalid configuration"):
		return CodeNoKubeconfig, "no usable kubeconfig: " + msg, ""
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err),
		strings.HasPrefix(msg, "timed out"):
		return CodeTimeout, msg, ""
	case strings.HasPrefix(msg, "stopped"):
		return CodeStopped, msg, ""
	case errors.As(err, &netErr), strings.Contains(msg, "connection refused"), strings.Contains(msg, "no such host"):
		return CodeUnreachable, "cluster unreachable", msg
	case strings.HasPrefix(msg, "invalid "), strings.HasPrefix(msg, "unsupported kind"),
		strings.HasPrefix(msg, "--"), strings.Contains(msg, "unknown flag"), strings.Contains(msg, "accepts "),
		strings.Contains(msg, "required flag"), strings.HasPrefix(msg, "unknown command"):
		return CodeUsage, msg, ""
	}
	return CodeInternal, msg, ""
}

// Error is a structured error document. help may be nil: a default hint
// for the code is used.
func Error(c Ctx, err error, exit int) *toon.Doc {
	code, msg, detail := Classify(err)
	v := newView(c)
	d := toon.New().
		Field("error", text.Sanitize(msg)).
		Field("code", code).
		Field("exit", exit)
	if detail != "" && detail != msg {
		d.Field("detail", v.text(detail, maxMessage))
	}
	if c.Context != "" {
		d.Field("context", c.Context)
	}
	if c.Namespace != "" {
		d.Field("namespace", c.Namespace)
	}
	var help []string
	var ce *Coded
	if errors.As(err, &ce) {
		help = ce.Help
	}
	if help == nil {
		switch code {
		case CodeNotFound:
			help = []string{c.Hint(c.Cmd(""), "to list the workloads in this namespace")}
		case CodeForbidden:
			help = []string{"kubemon needs get/list/watch on pods, replicasets, events, deployments and rollouts.argoproj.io; ask for a read-only Role"}
		case CodeNoKubeconfig:
			help = NoKubeconfigHelp
		case CodeUnreachable:
			help = []string{"Run `kubectl config current-context` to check which cluster is selected"}
		case CodeTimeout:
			help = []string{"Run the same command with a longer `--timeout`"}
		}
	}
	if len(help) > 0 {
		d.List("help", help)
	}
	return d
}
