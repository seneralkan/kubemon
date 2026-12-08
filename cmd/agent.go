package cmd

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/kube"
	"github.com/seneralkan/kubemon/internal/redact"
)

// Agent output modes, next to ui's tui, plain and json.
const (
	outTOON   = "toon"   // one TOON document per run (AXI)
	outEvents = "events" // NDJSON stream of meaningful changes
)

// snapshotTimeout bounds a one-shot snapshot when --timeout is not given.
const snapshotTimeout = 30 * time.Second

// agentOutput reports the agent output mode named on the command line (or
// KUBEMON_OUTPUT), so errors raised before flags are parsed can use it.
func agentOutput(args []string) string {
	for i, a := range args {
		v := ""
		switch {
		case a == "-o" || a == "--output":
			if i+1 < len(args) {
				v = args[i+1]
			}
		case strings.HasPrefix(a, "--output="):
			v = strings.TrimPrefix(a, "--output=")
		case strings.HasPrefix(a, "-o="):
			v = strings.TrimPrefix(a, "-o=")
		case strings.HasPrefix(a, "-o") && len(a) > 2:
			v = a[2:]
		case a == "--":
			return ""
		}
		if v == outTOON || v == outEvents {
			return v
		}
	}
	if v := os.Getenv("KUBEMON_OUTPUT"); v == outTOON || v == outEvents {
		return v
	}
	return ""
}

// kubeInfo reads the context, API server host and namespace from the
// kubeconfig without calling the cluster.
func kubeInfo() (context, cluster, namespace string) {
	loader := configFlags.ToRawKubeConfigLoader()
	if raw, err := loader.RawConfig(); err == nil {
		context = raw.CurrentContext
	}
	if configFlags.Context != nil && *configFlags.Context != "" {
		context = *configFlags.Context
	}
	// without a kubeconfig client-go reports its localhost:8080 default
	if kube.CheckConfig(configFlags) == nil {
		if rc, err := loader.ClientConfig(); err == nil {
			cluster = rc.Host
			if u, err := url.Parse(rc.Host); err == nil && u.Host != "" {
				cluster = u.Host
			}
		}
	}
	namespace, _, _ = loader.Namespace()
	return context, cluster, namespace
}

// carry is the flags every suggested command repeats: -n, and --context
// and --kubeconfig when they were given.
func carry(namespace string) string {
	parts := []string{"-n " + shellWord(namespace)}
	if configFlags.Context != nil && *configFlags.Context != "" {
		parts = append(parts, "--context "+shellWord(*configFlags.Context))
	}
	if configFlags.KubeConfig != nil && *configFlags.KubeConfig != "" {
		parts = append(parts, "--kubeconfig "+shellWord(*configFlags.KubeConfig))
	}
	return strings.Join(parts, " ")
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"$`\\;&|<>*?()[]{}!#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// agentCtx describes the current target for agent documents.
func agentCtx(o runOptions) agent.Ctx {
	kctx, cluster, ns := kubeInfo()
	return agent.Ctx{
		Context:     kctx,
		Cluster:     cluster,
		Namespace:   ns,
		Carry:       carry(ns),
		Full:        o.full,
		Fields:      o.fields,
		Now:         time.Now(),
		Redact:      &redact.Redactor{Off: o.noRedact, Kinds: o.full},
		EventsSince: o.eventsSince,
	}
}

// printDoc writes a TOON document to stdout.
func printDoc(d interface{ String() string }) {
	fmt.Fprint(os.Stdout, d.String())
}

// flagError turns a flag parsing error into a usage error that lists the
// command's valid flags, so an agent can correct itself in one turn.
func flagError(c *cobra.Command, err error) error {
	return &agent.Coded{Code: agent.CodeUsage, Msg: err.Error(), Err: err, Help: []string{validFlags(c)}}
}

func validFlags(c *cobra.Command) string {
	var names []string
	c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		n := "--" + f.Name
		if f.Shorthand != "" {
			n = "-" + f.Shorthand + "/" + n
		}
		names = append(names, n)
	})
	return fmt.Sprintf("valid flags for `%s`: %s, plus kubectl flags -n, --context, --kubeconfig (--help always allowed)",
		c.CommandPath(), strings.Join(names, ", "))
}

// exactArgs is cobra.ExactArgs with a usage error that says what to pass.
func exactArgs(n int, what string) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(c, args); err != nil {
			return &agent.Coded{Code: agent.CodeUsage, Msg: err.Error(), Err: err,
				Help: []string{fmt.Sprintf("Run `%s %s -o toon`", c.CommandPath(), what)}}
		}
		return nil
	}
}

// renderError prints err for an agent: a TOON document on stdout, or the
// end line of an event stream.
func renderError(mode string, err error, exit int) {
	kctx, cluster, ns := kubeInfo()
	c := agent.Ctx{Context: kctx, Cluster: cluster, Namespace: ns, Carry: carry(ns)}
	if mode == outEvents {
		code, msg, _ := agent.Classify(err)
		e := &agent.Events{Ctx: c, W: os.Stdout}
		e.End("", agent.OutcomeError, exit, "", 0, "", code, msg)
		return
	}
	printDoc(agent.Error(c, err, exit))
}
