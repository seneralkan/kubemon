// Package hooks installs kubemon's SessionStart hook into Claude Code, Codex
// and OpenCode. The hook runs `kubemon home --offline`, which never calls a
// cluster. Edits merge into existing files, keep their other entries and key
// order, and are idempotent; nothing is written without an explicit setup
// command.
package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Marker identifies kubemon's hook command in other tools' config files.
const Marker = "home --offline"

// Agents kubemon can install a hook for.
var Agents = []string{"claude", "codex", "opencode"}

// Change is one file the setup touches.
type Change struct {
	Agent  string
	File   string
	Action string // add, update, remove, unchanged, skip
	Note   string
}

// Options configure Apply.
type Options struct {
	Agents  []string // subset of Agents
	Root    string   // project directory, or the home directory for user scope
	Home    string   // the user's home directory
	Command string   // the hook command, e.g. "kubemon home --offline"
	Remove  bool
	DryRun  bool
}

const timeoutSeconds = 10

// Apply installs (or removes) the hooks and reports what changed.
func Apply(o Options) ([]Change, error) {
	var out []Change
	for _, a := range o.Agents {
		switch a {
		case "claude":
			c, err := jsonHook(o, "claude", filepath.Join(o.Root, ".claude", "settings.json"))
			if err != nil {
				return out, err
			}
			out = append(out, c)
		case "codex":
			c, err := jsonHook(o, "codex", filepath.Join(o.Root, ".codex", "hooks.json"))
			if err != nil {
				return out, err
			}
			out = append(out, c)
			if !o.Remove {
				c, err := codexFeature(o, filepath.Join(o.Home, ".codex", "config.toml"))
				if err != nil {
					return out, err
				}
				out = append(out, c)
			}
		case "opencode":
			dir := filepath.Join(o.Root, ".opencode", "plugins")
			if o.Root == o.Home {
				dir = filepath.Join(o.Home, ".config", "opencode", "plugins")
			}
			c, err := openCodePlugin(o, filepath.Join(dir, "kubemon.js"))
			if err != nil {
				return out, err
			}
			out = append(out, c)
		default:
			return out, fmt.Errorf("unknown agent %q, want one of %s", a, strings.Join(Agents, ", "))
		}
	}
	return out, nil
}

// jsonHook merges the SessionStart hook into a Claude Code style settings
// file: {"hooks":{"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":...}]}]}}.
func jsonHook(o Options, agent, path string) (Change, error) {
	ch := Change{Agent: agent, File: path}
	data, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ch, err
	}
	root := newObject()
	if exists && len(bytes.TrimSpace(data)) > 0 {
		v, err := parseJSON(data)
		if err != nil {
			return ch, fmt.Errorf("%s: %w", path, err)
		}
		r, ok := v.(*object)
		if !ok {
			return ch, fmt.Errorf("%s: not a JSON object", path)
		}
		root = r
	}
	hooksObj, _ := root.get("hooks").(*object)
	if hooksObj == nil {
		hooksObj = newObject()
	}
	groups, _ := hooksObj.get("SessionStart").([]any)

	found, changed := false, false
	var kept []any
	for _, g := range groups {
		gobj, ok := g.(*object)
		if !ok {
			kept = append(kept, g)
			continue
		}
		hs, _ := gobj.get("hooks").([]any)
		var keepHooks []any
		for _, h := range hs {
			hobj, ok := h.(*object)
			cmd, _ := hobjGet(hobj, ok, "command").(string)
			if !ok || !isOurs(cmd) {
				keepHooks = append(keepHooks, h)
				continue
			}
			if o.Remove || found {
				changed = true
				continue
			}
			found = true
			if cmd != o.Command || hobj.get("type") != "command" || fmt.Sprint(hobj.get("timeout")) != fmt.Sprint(timeoutSeconds) {
				hobj.set("type", "command")
				hobj.set("command", o.Command)
				hobj.set("timeout", json.Number(fmt.Sprint(timeoutSeconds)))
				changed = true
				ch.Action = "update"
			}
			keepHooks = append(keepHooks, hobj)
		}
		if len(keepHooks) == 0 && len(hs) > 0 {
			changed = true
			continue // the group only held our hook
		}
		gobj.set("hooks", keepHooks)
		kept = append(kept, gobj)
	}
	switch {
	case o.Remove && !changed:
		ch.Action = "unchanged"
		return ch, nil
	case o.Remove:
		ch.Action = "remove"
	case !found:
		g := newObject()
		g.set("matcher", "")
		h := newObject()
		h.set("type", "command")
		h.set("command", o.Command)
		h.set("timeout", json.Number(fmt.Sprint(timeoutSeconds)))
		g.set("hooks", []any{h})
		kept = append(kept, g)
		ch.Action = "add"
	case !changed:
		ch.Action = "unchanged"
		return ch, nil
	}
	if len(kept) == 0 {
		hooksObj.del("SessionStart")
	} else {
		hooksObj.set("SessionStart", kept)
	}
	if len(hooksObj.keys) == 0 {
		root.del("hooks")
	} else {
		root.set("hooks", hooksObj)
	}
	if o.DryRun {
		return ch, nil
	}
	return ch, write(path, append(encodeJSON(root), '\n'))
}

func hobjGet(o *object, ok bool, k string) any {
	if !ok || o == nil {
		return nil
	}
	return o.get(k)
}

func isOurs(cmd string) bool {
	return strings.Contains(cmd, "kubemon") && strings.Contains(cmd, Marker)
}

// codexFeature makes sure [features] hooks = true is set in Codex's user
// config, which Codex needs before it runs any hook.
func codexFeature(o Options, path string) (Change, error) {
	ch := Change{Agent: "codex", File: path, Note: "[features] hooks = true"}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ch, err
	}
	next, changed := enableCodexHooks(string(data))
	if !changed {
		ch.Action = "unchanged"
		return ch, nil
	}
	ch.Action = "update"
	if len(data) == 0 {
		ch.Action = "add"
	}
	if o.DryRun {
		return ch, nil
	}
	return ch, write(path, []byte(next))
}

// enableCodexHooks sets hooks = true in the [features] table of a TOML file.
func enableCodexHooks(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	in := false
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") {
			if in { // end of [features] without a hooks key: insert it
				lines = append(lines[:i], append([]string{"hooks = true"}, lines[i:]...)...)
				return strings.Join(lines, "\n"), true
			}
			in = t == "[features]"
			continue
		}
		if in {
			k, v, ok := strings.Cut(t, "=")
			if ok && strings.TrimSpace(k) == "hooks" {
				if strings.TrimSpace(strings.SplitN(v, "#", 2)[0]) == "true" {
					return s, false
				}
				lines[i] = "hooks = true"
				return strings.Join(lines, "\n"), true
			}
		}
	}
	if in {
		s = strings.TrimRight(s, "\n") + "\nhooks = true\n"
		return s, true
	}
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	if s != "" {
		s += "\n"
	}
	return s + "[features]\nhooks = true\n", true
}

const openCodeMarker = "// kubemon managed opencode plugin"

// openCodePlugin writes (or removes) a plugin that adds the offline home
// view to the session's system context. It refuses to touch a file it did
// not write.
func openCodePlugin(o Options, path string) (Change, error) {
	ch := Change{Agent: "opencode", File: path}
	data, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ch, err
	}
	if exists && !strings.HasPrefix(string(data), openCodeMarker) {
		ch.Action, ch.Note = "skip", "not written by kubemon: left alone"
		return ch, nil
	}
	if o.Remove {
		if !exists {
			ch.Action = "unchanged"
			return ch, nil
		}
		ch.Action = "remove"
		if o.DryRun {
			return ch, nil
		}
		return ch, os.Remove(path)
	}
	next := openCodeSource(o.Command)
	switch {
	case exists && string(data) == next:
		ch.Action = "unchanged"
		return ch, nil
	case exists:
		ch.Action = "update"
	default:
		ch.Action = "add"
	}
	if o.DryRun {
		return ch, nil
	}
	return ch, write(path, []byte(next))
}

func openCodeSource(command string) string {
	cmd, _ := json.Marshal(command)
	return openCodeMarker + `
// Adds kubemon's offline home view (context, namespace, hints; no cluster
// calls) to each session's system context. Remove with: kubemon setup hooks --remove
import { exec } from "node:child_process";

const command = ` + string(cmd) + `;

function homeView(cwd) {
  return new Promise((resolve) => {
    exec(command, { cwd: cwd || process.cwd(), timeout: 10000 }, (err, stdout) => {
      resolve(err ? "" : String(stdout).trim());
    });
  });
}

function cached(directory) {
  const cache = new Map();
  return async (sessionID) => {
    const key = sessionID ?? "";
    if (!cache.has(key)) cache.set(key, await homeView(directory));
    const text = cache.get(key);
    return text ? "## kubemon (read-only release monitor)\n" + text : "";
  };
}

export default {
  id: "kubemon",
  async setup(ctx) {
    const context = cached(ctx.location.directory);
    await ctx.session.hook("context", async (event) => {
      const text = await context(event.sessionID);
      if (text) event.system.push({ type: "text", text });
    });
  },
  async server({ directory }) {
    const context = cached(directory);
    return {
      "experimental.chat.system.transform": async (input, output) => {
        const text = await context(input.sessionID);
        if (text) output.system.push(text);
      },
    };
  },
};
`
}

func write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp := path + ".kubemon-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
