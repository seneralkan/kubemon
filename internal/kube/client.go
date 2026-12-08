// Package kube builds Kubernetes clients the same way kubectl does
// (--kubeconfig, --context, -n, KUBECONFIG, in-cluster fallback).
package kube

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// ErrNoKubeconfig means there is no kubeconfig to load and no other way to
// reach a cluster. Without this check client-go falls back to
// http://localhost:8080 and the run fails later as a connection error.
var ErrNoKubeconfig = errors.New("no kubeconfig found")

// Clients bundles the typed and dynamic clients plus the effective namespace.
type Clients struct {
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	// Namespace is the --namespace flag, else the kubeconfig context namespace, else "default".
	Namespace string
}

// New builds clients from kubectl-style config flags.
func New(flags *genericclioptions.ConfigFlags) (*Clients, error) {
	if err := CheckConfig(flags); err != nil {
		return nil, err
	}
	cfg, err := flags.ToRESTConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	cfg.QPS, cfg.Burst = 50, 100

	ns, _, err := flags.ToRawKubeConfigLoader().Namespace()
	if err != nil {
		return nil, fmt.Errorf("resolve namespace: %w", err)
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build kubernetes client: %w", err)
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build dynamic client: %w", err)
	}
	return &Clients{Kube: k, Dynamic: d, Namespace: ns}, nil
}

// CheckConfig returns an error wrapping ErrNoKubeconfig when no kubeconfig
// could be loaded (the files are missing or empty), no --server was given
// and kubemon does not run inside a pod. It does not call the cluster. A
// missing --kubeconfig file is left to client-go, which reports it itself.
func CheckConfig(flags *genericclioptions.ConfigFlags) error {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" && os.Getenv("KUBERNETES_SERVICE_PORT") != "" {
		return nil // in-cluster config
	}
	if os.Getenv("KUBERNETES_MASTER") != "" || (flags.APIServer != nil && *flags.APIServer != "") {
		return nil // a server given without a kubeconfig
	}
	loader := flags.ToRawKubeConfigLoader()
	raw, err := loader.RawConfig()
	if err != nil || !clientcmdapi.IsConfigEmpty(&raw) {
		return nil // a load error (e.g. a missing --kubeconfig) is reported by client-go
	}
	where := "~/.kube/config does not exist or is empty"
	if v := os.Getenv("KUBECONFIG"); v != "" {
		where = fmt.Sprintf("KUBECONFIG=%s: no such file, or the file is empty", v)
	}
	if access := loader.ConfigAccess(); access != nil && access.GetExplicitFile() != "" {
		where = fmt.Sprintf("--kubeconfig %s is empty", access.GetExplicitFile())
	}
	return fmt.Errorf("%w (%s)", ErrNoKubeconfig, strings.TrimSpace(where))
}
