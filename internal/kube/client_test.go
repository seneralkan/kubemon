package kube

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/cli-runtime/pkg/genericclioptions"
)

const badServerKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: bad
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: bad
  context: {cluster: bad, user: u}
users:
- name: u
  user: {token: x}
current-context: bad
`

// isolate clears the environment CheckConfig reads, so the developer's
// own kubeconfig or a CI pod never leaks into a test.
func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("KUBERNETES_MASTER", "")
}

func TestCheckConfigMissingKubeconfig(t *testing.T) {
	isolate(t)
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	err := CheckConfig(genericclioptions.NewConfigFlags(false))
	if !errors.Is(err, ErrNoKubeconfig) {
		t.Fatalf("err = %v, want ErrNoKubeconfig", err)
	}
	if _, err := New(genericclioptions.NewConfigFlags(false)); !errors.Is(err, ErrNoKubeconfig) {
		t.Fatalf("New err = %v, want ErrNoKubeconfig", err)
	}
}

func TestCheckConfigEmptyKubeconfig(t *testing.T) {
	isolate(t)
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	if err := CheckConfig(genericclioptions.NewConfigFlags(false)); !errors.Is(err, ErrNoKubeconfig) {
		t.Fatalf("err = %v, want ErrNoKubeconfig", err)
	}
}

func TestCheckConfigBadServerIsNotMissing(t *testing.T) {
	isolate(t)
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(badServerKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	if err := CheckConfig(genericclioptions.NewConfigFlags(false)); err != nil {
		t.Fatalf("err = %v, want nil for a kubeconfig with an unreachable server", err)
	}
	c, err := New(genericclioptions.NewConfigFlags(false))
	if err != nil {
		t.Fatalf("New err = %v, want clients", err)
	}
	if c.Namespace != "default" {
		t.Errorf("namespace = %q, want default", c.Namespace)
	}
}

func TestCheckConfigInCluster(t *testing.T) {
	isolate(t)
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	if err := CheckConfig(genericclioptions.NewConfigFlags(false)); err != nil {
		t.Fatalf("err = %v, want nil inside a pod", err)
	}
}

func TestCheckConfigServerFlag(t *testing.T) {
	isolate(t)
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	f := genericclioptions.NewConfigFlags(false)
	server := "https://127.0.0.1:1"
	f.APIServer = &server
	if err := CheckConfig(f); err != nil {
		t.Fatalf("err = %v, want nil with --server", err)
	}
}
