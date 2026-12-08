package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const existing = `{
  "permissions": {
    "allow": ["Bash(ls:*)"]
  },
  "hooks": {
    "SessionStart": [
      {
        "matcher": "",
        "hooks": [
          {
            "type": "command",
            "command": "other-tool context"
          }
        ]
      }
    ]
  },
  "model": "opus"
}
`

func setup(t *testing.T) (Options, string) {
	t.Helper()
	root := t.TempDir()
	home := t.TempDir()
	p := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	return Options{Agents: Agents, Root: root, Home: home, Command: "kubemon home --offline"}, p
}

func TestInstallIdempotentAndRemove(t *testing.T) {
	o, claude := setup(t)

	dry := o
	dry.DryRun = true
	cs, err := Apply(dry)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(claude); string(b) != existing {
		t.Fatal("dry run wrote the file")
	}
	if cs[0].Action != "add" {
		t.Errorf("dry run action %q", cs[0].Action)
	}

	if _, err := Apply(o); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(claude)
	s := string(b)
	for _, want := range []string{`"other-tool context"`, `"kubemon home --offline"`, `"permissions"`, `"model": "opus"`} {
		if !strings.Contains(s, want) {
			t.Errorf("settings lost %s:\n%s", want, s)
		}
	}
	if strings.Index(s, `"permissions"`) > strings.Index(s, `"model"`) {
		t.Error("key order changed")
	}
	codexCfg, _ := os.ReadFile(filepath.Join(o.Home, ".codex", "config.toml"))
	if !strings.Contains(string(codexCfg), "[features]\nhooks = true") {
		t.Errorf("codex config: %q", codexCfg)
	}
	if _, err := os.Stat(filepath.Join(o.Root, ".opencode", "plugins", "kubemon.js")); err != nil {
		t.Errorf("opencode plugin: %v", err)
	}

	// Second run: nothing to do.
	cs, _ = Apply(o)
	for _, c := range cs {
		if c.Action != "unchanged" {
			t.Errorf("second run: %s %s %s", c.Agent, c.File, c.Action)
		}
	}

	// A moved binary updates the command in place.
	moved := o
	moved.Command = "/opt/kubemon/bin/kubemon home --offline"
	cs, _ = Apply(moved)
	if cs[0].Action != "update" {
		t.Errorf("moved binary: %s", cs[0].Action)
	}
	b, _ = os.ReadFile(claude)
	if strings.Count(string(b), "home --offline") != 1 {
		t.Errorf("duplicate hook:\n%s", b)
	}

	rm := o
	rm.Remove = true
	if _, err := Apply(rm); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(claude)
	if strings.Contains(string(b), "kubemon") || !strings.Contains(string(b), "other-tool context") {
		t.Errorf("after remove:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(o.Root, ".opencode", "plugins", "kubemon.js")); !os.IsNotExist(err) {
		t.Error("opencode plugin not removed")
	}
}

func TestOpenCodeLeavesForeignFile(t *testing.T) {
	o, _ := setup(t)
	p := filepath.Join(o.Root, ".opencode", "plugins", "kubemon.js")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte("// mine\n"), 0o644)
	o.Agents = []string{"opencode"}
	cs, err := Apply(o)
	if err != nil || cs[0].Action != "skip" {
		t.Fatalf("got %+v %v", cs, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "// mine\n" {
		t.Error("foreign plugin overwritten")
	}
}

func TestEnableCodexHooks(t *testing.T) {
	cases := map[string]string{
		"":                                    "[features]\nhooks = true\n",
		"model = \"x\"\n":                     "model = \"x\"\n\n[features]\nhooks = true\n",
		"[features]\nfoo = 1\n[other]\na = 2": "[features]\nfoo = 1\nhooks = true\n[other]\na = 2",
		"[features]\nhooks = false\n":         "[features]\nhooks = true\n",
	}
	for in, want := range cases {
		if got, _ := enableCodexHooks(in); got != want {
			t.Errorf("enableCodexHooks(%q) = %q, want %q", in, got, want)
		}
	}
	if _, changed := enableCodexHooks("[features]\nhooks = true\n"); changed {
		t.Error("already enabled reported a change")
	}
}
