package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/seneralkan/kubemon/internal/agent"
	"github.com/seneralkan/kubemon/internal/hooks"
	"github.com/seneralkan/kubemon/internal/toon"
)

// skillPath is where the repository keeps the generated skill.
const skillPath = "skills/kubemon/SKILL.md"

func newSetupCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "setup",
		Short: "Connect kubemon to AI agents: install its skill, or an opt-in session hook",
		Long: `Connect kubemon to AI agents (Claude Code, Codex, OpenCode).

Two ways, pick one or both:
  setup skill   installs SKILL.md, which an agent loads when a task is about
                a release. No per-session cost, no cluster calls. Recommended.
  setup hooks   adds a SessionStart hook that shows kubemon's offline home
                view (context, namespace, hints) at the start of every
                session. It never calls a cluster. Project scope by default.`,
	}
	c.AddCommand(newSetupSkillCmd(), newSetupHooksCmd())
	return c
}

func init() { rootCmd.AddCommand(newSetupCmd()) }

func newSetupSkillCmd() *cobra.Command {
	var print, check bool
	var dir string
	c := &cobra.Command{
		Use:   "skill",
		Short: "Print, install or check kubemon's agent skill (SKILL.md)",
		Example: `  kubemon setup skill --dir ~/.claude/skills     # Claude Code
  kubemon setup skill --dir ~/.codex/skills      # Codex
  kubemon setup skill --print > SKILL.md
  kubemon setup skill --check                    # is skills/kubemon/SKILL.md up to date?`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			skill := agent.Skill()
			switch {
			case check:
				path := skillPath
				if dir != "" {
					path = filepath.Join(dir, "kubemon", "SKILL.md")
				}
				b, err := os.ReadFile(path)
				if err != nil || string(b) != skill {
					return &exitError{code: 1, msg: path + " is out of date: run `kubemon setup skill --print > " + path + "`"}
				}
				fmt.Fprintln(cmd.OutOrStdout(), path+" is up to date")
				return nil
			case dir != "":
				path := filepath.Join(expandHome(dir), "kubemon", "SKILL.md")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(path, []byte(skill), 0o644); err != nil {
					return err
				}
				printDoc(toon.New().Field("skill", "installed").Field("file", path).
					List("help", []string{"Restart the agent session so it picks up the skill"}))
				return nil
			}
			fmt.Fprint(cmd.OutOrStdout(), skill)
			return nil
		},
	}
	c.Flags().BoolVar(&print, "print", false, "print SKILL.md (the default)")
	c.Flags().BoolVar(&check, "check", false, "exit 1 if the skill file differs from what this version generates")
	c.Flags().StringVar(&dir, "dir", "", "install into DIR/kubemon/SKILL.md (e.g. ~/.claude/skills)")
	return c
}

func newSetupHooksCmd() *cobra.Command {
	var agents []string
	var scope string
	var remove, dryRun bool
	c := &cobra.Command{
		Use:   "hooks",
		Short: "Install an opt-in SessionStart hook that shows the offline home view (no cluster calls)",
		Long: `Install (or remove) a SessionStart hook for Claude Code, Codex and OpenCode.
The hook runs 'kubemon home --offline': the kubeconfig context, cluster and
namespace plus next-step hints, about 60 tokens, and no call to any cluster.

--scope project (the default) writes .claude/settings.json, .codex/hooks.json
and .opencode/plugins/kubemon.js in the current directory, so only this
repository gets it. Codex also needs [features] hooks = true in
~/.codex/config.toml, which is set. Existing settings are merged, not
replaced; running it again changes nothing.`,
		Example: `  kubemon setup hooks --dry-run
  kubemon setup hooks --agent claude
  kubemon setup hooks --remove`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			root := home
			switch scope {
			case "project":
				if root, err = os.Getwd(); err != nil {
					return err
				}
			case "user":
			default:
				return fmt.Errorf("--scope must be project or user, got %q", scope)
			}
			if len(agents) == 1 && agents[0] == "all" {
				agents = hooks.Agents
			}
			changes, err := hooks.Apply(hooks.Options{
				Agents: agents, Root: root, Home: home, Command: hookCommand(), Remove: remove, DryRun: dryRun,
			})
			rows := make([][]any, len(changes))
			for i, ch := range changes {
				rows[i] = []any{ch.Agent, collapseHome(ch.File, home), ch.Action, ch.Note}
			}
			d := toon.New().Field("command", hookCommand()).Field("scope", scope).Field("dryRun", dryRun).
				Table("changes", []string{"agent", "file", "action", "note"}, rows)
			if dryRun {
				d.List("help", []string{"Run `kubemon setup hooks` without --dry-run to apply"})
			} else if !remove {
				d.List("help", []string{"Start a new agent session to see the hook; `kubemon setup hooks --remove` takes it out"})
			}
			printDoc(d)
			return err
		},
	}
	c.Flags().StringSliceVar(&agents, "agent", []string{"all"}, "claude, codex, opencode or all")
	c.Flags().StringVar(&scope, "scope", "project", "project (this directory) or user (every session)")
	c.Flags().BoolVar(&remove, "remove", false, "remove kubemon's hook")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change, write nothing")
	return c
}

// hookCommand runs this binary: by name when PATH finds this same
// executable, else by absolute path.
func hookCommand() string {
	self, err := os.Executable()
	if err == nil {
		self, _ = filepath.EvalSymlinks(self)
	}
	if p, err := exec.LookPath("kubemon"); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == self {
			return "kubemon " + hooks.Marker
		}
	}
	if self == "" {
		return "kubemon " + hooks.Marker
	}
	return shellWord(self) + " " + hooks.Marker
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

func collapseHome(p, home string) string {
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}
