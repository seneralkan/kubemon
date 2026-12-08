package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/seneralkan/kubemon/internal/agent"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// configFlags are the kubectl connection flags: --kubeconfig, --context, -n, ...
var configFlags = genericclioptions.NewConfigFlags(true)

var rootCmd = &cobra.Command{
	Use:   "kubemon",
	Short: "A command line tool for monitoring kubernetes resources while deploying releases",
	Long: `kubemon watches a release as it happens: rollout progress, pods grouped by
revision, the events behind them and the logs of the new pods, in one view.
Run it interactively, or in CI with --wait to block until the release finishes.`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

// exitError carries a process exit code out of a command.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// agentErrors is set by commands whose output is always for agents (the
// home view), so their errors come back as TOON too.
var agentErrors bool

// Execute runs the root command and exits with its code. With an agent
// output mode (-o toon, -o events) errors are printed on stdout in that
// format; exit codes are the same in every mode.
func Execute() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "-v" || args[0] == "-V" || args[0] == "--version") {
		fmt.Println(version) // fast path: no kubeconfig, no command tree
		return
	}
	mode := agentOutput(args)
	if c, _, err := rootCmd.Find(args); mode == "" && (err != nil || c == rootCmd || c.Name() == "home" || c.Name() == "logs") {
		// these always print TOON, so their errors do too
		if !slices.Contains(args, "--help") && !slices.Contains(args, "-h") {
			mode = outTOON
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err == nil {
		return
	}
	if mode == "" && agentErrors {
		mode = outTOON
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			if mode != "" {
				renderError(mode, ee, ee.code)
			} else {
				fmt.Fprintln(os.Stderr, ee.msg)
			}
		}
		os.Exit(ee.code)
	}
	if mode != "" {
		renderError(mode, err, 3)
	} else {
		fmt.Fprintln(os.Stderr, "Error:", err)
		var ce *agent.Coded
		if errors.As(err, &ce) && ce.Code == agent.CodeNoKubeconfig {
			for _, h := range ce.Help {
				fmt.Fprintln(os.Stderr, "  "+h)
			}
		}
	}
	os.Exit(3)
}

func init() {
	configFlags.AddFlags(rootCmd.PersistentFlags())
	rootCmd.SetFlagErrorFunc(flagError)
}
