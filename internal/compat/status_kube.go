package compat

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	apiext "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/moeryomenko/k8labs/internal/execx"
)

func readKind(ctx context.Context, tool string) ([]byte, error) {
	p, err := exec.LookPath(tool)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	env := []string{}
	for _, key := range []string{"PATH", "HOME", "XDG_RUNTIME_DIR", "KIND_EXPERIMENTAL_PROVIDER", "CONTAINER_HOST"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	result, err := execx.Run(
		ctx,
		execx.Request{Path: p, Args: []string{"get", "clusters"}, Env: env, OutputLimit: 1 << 20},
	)
	return result.Stdout, err
}

func explicitREST(path, contextName string) (*rest.Config, error) {
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return nil, err
	}
	for _, auth := range cfg.AuthInfos {
		if auth.Exec != nil || auth.AuthProvider != nil {
			return nil, fmt.Errorf("executable and auth-provider credentials are not allowed")
		}
	}
	if contextName == "" {
		contextName = cfg.CurrentContext
	}
	if contextName == "" || cfg.Contexts[contextName] == nil {
		return nil, fmt.Errorf("kubeconfig context missing")
	}
	cluster := cfg.Clusters[cfg.Contexts[contextName].Cluster]
	if cluster == nil || cluster.InsecureSkipTLSVerify {
		return nil, fmt.Errorf("unverified Kubernetes transport")
	}
	u, err := url.Parse(cluster.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("server must use HTTPS for Kubernetes")
	}
	rc, err := clientcmd.NewNonInteractiveClientConfig(*cfg, contextName, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
	if err != nil {
		return nil, err
	}
	if rc.ExecProvider != nil || rc.AuthProvider != nil || rc.Insecure {
		return nil, fmt.Errorf("unverified authentication or transport")
	}
	rc.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	rc.Timeout = 10 * time.Second
	return rc, nil
}

func readPlanes(
	ctx context.Context,
	mgmt, workload, contextName, name, namespace, provider string,
	expected int,
) (statusFacts, error) {
	var facts statusFacts
	facts.Kind = true
	cfg, err := explicitREST(mgmt, contextName)
	if err != nil {
		return facts, err
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return facts, err
	}
	ext, err := apiext.NewForConfig(cfg)
	if err != nil {
		return facts, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return facts, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = client.Discovery().ServerVersion(); err != nil {
		return facts, fmt.Errorf("management API unavailable: %w", err)
	}
	facts.API = true
	crds := []string{
		"clusters.cluster.x-k8s.io",
		"hypervisorclusters.infrastructure.cluster.x-k8s.io",
		"hypervisorclustertemplates.infrastructure.cluster.x-k8s.io",
		"hypervisormachines.infrastructure.cluster.x-k8s.io",
		"hypervisormachinetemplates.infrastructure.cluster.x-k8s.io",
	}
	for _, name := range crds {
		crd, e := ext.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(e) {
			return facts, nil
		}
		if e != nil {
			return facts, e
		}
		ready := false
		for _, v := range crd.Status.Conditions {
			if v.Type == "Established" && v.Status == conditionTrue {
				ready = true
			}
		}
		if !ready {
			return facts, nil
		}
	}
	deployment, err := client.AppsV1().Deployments(provider).Get(ctx, "controller-manager", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return facts, nil
	}
	if err != nil {
		return facts, err
	}
	for _, v := range deployment.Status.Conditions {
		if v.Type == "Available" && v.Status == conditionTrue {
			facts.CAPI = true
		}
	}
	if !facts.CAPI {
		return facts, nil
	}
	clusterResource := dyn.Resource(schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters"}).
		Namespace(namespace)
	cluster, err := clusterResource.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return facts, nil
	}
	if err != nil {
		return facts, err
	}
	facts.Workload = true
	if workload == "" {
		return facts, fmt.Errorf("explicit --workload-kubeconfig required for node inspection")
	}
	workConfig, err := explicitREST(workload, "")
	if err != nil {
		return facts, err
	}
	work, err := kubernetes.NewForConfig(workConfig)
	if err != nil {
		return facts, err
	}
	managementSystem, err := client.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return facts, fmt.Errorf("management identity unavailable: %w", err)
	}
	workloadSystem, err := work.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return facts, fmt.Errorf("workload identity unavailable: %w", err)
	}
	if managementSystem.UID == "" || workloadSystem.UID == "" || managementSystem.UID == workloadSystem.UID {
		return facts, fmt.Errorf("management and workload identity must be distinct and verified")
	}
	facts.Expected = expected
	if !endpointMatches(cluster, workConfig.Host) || cluster.GetUID() == "" || cluster.GetResourceVersion() == "" ||
		cluster.GetDeletionTimestamp() != nil {
		return facts, nil
	}
	machineResource := dyn.Resource(schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "machines"}).
		Namespace(namespace)
	selector := metav1.ListOptions{LabelSelector: "cluster.x-k8s.io/cluster-name=" + name}
	machines, err := machineResource.List(ctx, selector)
	if err != nil {
		return facts, nil
	}
	ready, known := matchingNodes(ctx, work, machines.Items, name, expected)
	if !known {
		return facts, nil
	}
	again, err := machineResource.List(ctx, selector)
	if err != nil || len(again.Items) != len(machines.Items) {
		return facts, nil
	}
	versions := make(map[string]string, len(machines.Items))
	for _, m := range machines.Items {
		if m.GetResourceVersion() == "" {
			return facts, nil
		}
		versions[string(m.GetUID())] = m.GetResourceVersion()
	}
	for _, m := range again.Items {
		if m.GetUID() == "" || versions[string(m.GetUID())] != m.GetResourceVersion() || m.GetDeletionTimestamp() != nil {
			return facts, nil
		}
		delete(versions, string(m.GetUID()))
	}
	if len(versions) != 0 {
		return facts, nil
	}
	current, err := clusterResource.Get(ctx, name, metav1.GetOptions{})
	if err != nil || current.GetUID() != cluster.GetUID() ||
		current.GetResourceVersion() != cluster.GetResourceVersion() ||
		current.GetDeletionTimestamp() != nil {
		return facts, nil
	}
	facts.Ready, facts.ReadyKnown = ready, true
	return facts, nil
}

func endpointMatches(cluster *unstructured.Unstructured, server string) bool {
	host, ok, _ := unstructured.NestedString(cluster.Object, specKey, "controlPlaneEndpoint", "host")
	port, hasPort, _ := unstructured.NestedInt64(cluster.Object, specKey, "controlPlaneEndpoint", "port")
	u, err := url.Parse(server)
	if !ok || !hasPort || host == "" || port < 1 || port > 65535 || err != nil {
		return false
	}
	actualPort := u.Port()
	if actualPort == "" {
		actualPort = "443"
	}
	return strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), strings.TrimSuffix(host, ".")) &&
		actualPort == strconv.FormatInt(port, 10)
}

func matchingNodes(
	ctx context.Context,
	client kubernetes.Interface,
	machines []unstructured.Unstructured,
	cluster string,
	expected int,
) (int, bool) {
	if expected <= 0 || len(machines) != expected {
		return 0, false
	}
	providers, names, uids, machineUIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	ready := 0
	controlPlanes := 0
	now := time.Now()
	for _, m := range machines {
		owner, ok, _ := unstructured.NestedString(m.Object, specKey, fieldClusterName)
		provider, hasProvider, _ := unstructured.NestedString(m.Object, specKey, providerIDKey)
		nodeName, hasNode, _ := unstructured.NestedString(m.Object, commandStatus, nodeRefKey, nameKey)
		refUID, hasUID, uidErr := unstructured.NestedString(m.Object, commandStatus, nodeRefKey, uidKey)
		if uidErr != nil || (hasUID && refUID == "") {
			return 0, false
		}
		_, machineControl := m.GetLabels()["cluster.x-k8s.io/control-plane"]
		if machineControl {
			controlPlanes++
		}
		prefix := "hypervisor://" + cluster + "/"
		if !ok || owner != cluster || !hasProvider || !strings.HasPrefix(provider, prefix) || len(provider) == len(prefix) ||
			!hasNode ||
			nodeName == "" ||
			m.GetUID() == "" ||
			m.GetDeletionTimestamp() != nil ||
			providers[provider] ||
			names[nodeName] ||
			machineUIDs[string(m.GetUID())] ||
			strings.Contains(strings.TrimPrefix(provider, prefix), "/") {
			return 0, false
		}
		providers[provider], names[nodeName], machineUIDs[string(m.GetUID())] = true, true, true
		node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil || node.UID == "" || node.DeletionTimestamp != nil || node.Spec.ProviderID != provider ||
			uids[string(node.UID)] {
			return 0, false
		}
		if hasUID && string(node.UID) != refUID {
			return 0, false
		}
		_, nodeControl := node.Labels["node-role.kubernetes.io/control-plane"]
		_, legacyControl := node.Labels["node-role.kubernetes.io/master"]
		if machineControl != nodeControl || (legacyControl && !nodeControl) {
			return 0, false
		}
		uids[string(node.UID)] = true
		found := false
		for _, condition := range node.Status.Conditions {
			if condition.Type == "Ready" {
				if found || condition.LastHeartbeatTime.IsZero() ||
					condition.LastHeartbeatTime.Time.Before(now.Add(-5*time.Minute)) ||
					condition.LastHeartbeatTime.After(now.Add(30*time.Second)) {
					return 0, false
				}
				if condition.Status != conditionTrue && condition.Status != "False" {
					return 0, false
				}
				found = true
				if condition.Status == conditionTrue {
					ready++
				}
			}
		}
		if !found || node.ResourceVersion == "" {
			return 0, false
		}
		current, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil || current.UID != node.UID || current.ResourceVersion != node.ResourceVersion ||
			current.DeletionTimestamp != nil {
			return 0, false
		}
	}
	if controlPlanes != 1 {
		return 0, false
	}
	return ready, true
}
