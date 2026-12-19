package kube

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ExplicitClient constructs a direct client from the named kubeconfig and
// context. It rejects insecure TLS and executable credential plugins.
func ExplicitClient(path, contextName string, scheme *runtime.Scheme) (client.Client, error) {
	if !filepath.IsAbs(path) || contextName == "" || scheme == nil {
		return nil, errors.New("absolute kubeconfig, explicit context and scheme required")
	}

	raw, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return nil, err
	}

	if err := validateSelectedContext(raw, contextName); err != nil {
		return nil, err
	}

	conf, err := clientcmd.NewNonInteractiveClientConfig(*raw, contextName, &clientcmd.ConfigOverrides{}, nil).
		ClientConfig()
	if err != nil {
		return nil, err
	}

	return client.New(conf, client.Options{Scheme: scheme})
}

func validateSelectedContext(raw *clientcmdapi.Config, contextName string) error {
	selected, ok := raw.Contexts[contextName]
	if !ok || selected == nil {
		return errors.New("unknown kubeconfig context")
	}

	cluster, ok := raw.Clusters[selected.Cluster]
	if !ok || cluster == nil {
		return errors.New("unknown kubeconfig cluster")
	}

	auth, ok := raw.AuthInfos[selected.AuthInfo]
	if !ok || auth == nil {
		return errors.New("unknown kubeconfig user")
	}

	if auth.Exec != nil || auth.AuthProvider != nil {
		return errors.New("external credential plugins are unsupported")
	}

	return validateClusterEndpoint(cluster)
}

func validateClusterEndpoint(cluster *clientcmdapi.Cluster) error {
	u, err := url.Parse(cluster.Server)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || cluster.InsecureSkipTLSVerify {
		return errors.New("verified HTTPS endpoint required")
	}

	return nil
}

func OpenManagement(ctx context.Context, path, name string, scheme *runtime.Scheme, id Identity) (Management, error) {
	c, err := ExplicitClient(path, name, scheme)
	if err != nil {
		return Management{}, err
	}

	return BindManagement(ctx, c, c, id)
}

func OpenWorkload(ctx context.Context, path, name string, scheme *runtime.Scheme, id Identity) (Workload, error) {
	c, err := ExplicitClient(path, name, scheme)
	if err != nil {
		return Workload{}, err
	}

	return BindWorkload(ctx, c, c, id)
}
