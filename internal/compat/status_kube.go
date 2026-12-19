package compat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiext "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/moeryomenko/k8labs/internal/execx"
)

const statusRESTUnsupportedCredentials = "executable and auth-provider credentials are not allowed"

func readKind(ctx context.Context, tool string) ([]byte, error) {
	p, err := exec.LookPath(tool)
	if err != nil {
		return nil, err
	}

	p, err = filepath.Abs(p)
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
	cfg, err := loadExplicitKubeconfig(path)
	if err != nil {
		return nil, err
	}

	if err := validateRESTAuthInfos(cfg); err != nil {
		return nil, err
	}

	cluster, resolvedContext, err := resolveRESTCluster(cfg, contextName)
	if err != nil {
		return nil, err
	}

	if err := validateRESTClusterServer(cluster); err != nil {
		return nil, err
	}

	rc, err := clientcmd.NewNonInteractiveClientConfig(*cfg, resolvedContext, &clientcmd.ConfigOverrides{}, nil).
		ClientConfig()
	if err != nil {
		return nil, err
	}

	if err := validateRESTClientConfig(rc); err != nil {
		return nil, err
	}

	rc.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	rc.Timeout = 10 * time.Second

	return rc, nil
}

func loadExplicitKubeconfig(path string) (*clientcmdapi.Config, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read kubeconfig %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("kubeconfig must not be a symlink")
	}

	if !info.Mode().IsRegular() {
		return nil, errors.New("kubeconfig must be a regular file")
	}

	return clientcmd.LoadFromFile(path)
}

func validateRESTAuthInfos(cfg *clientcmdapi.Config) error {
	for _, auth := range cfg.AuthInfos {
		if auth.Exec != nil || auth.AuthProvider != nil {
			return errors.New(statusRESTUnsupportedCredentials)
		}
	}

	return nil
}

func resolveRESTCluster(cfg *clientcmdapi.Config, contextName string) (*clientcmdapi.Cluster, string, error) {
	if contextName == "" {
		contextName = cfg.CurrentContext
	}

	if contextName == "" || cfg.Contexts[contextName] == nil {
		return nil, "", fmt.Errorf("kubeconfig context missing")
	}

	cluster := cfg.Clusters[cfg.Contexts[contextName].Cluster]
	if cluster == nil || cluster.InsecureSkipTLSVerify {
		return nil, "", fmt.Errorf("unverified Kubernetes transport")
	}

	return cluster, contextName, nil
}

func validateRESTClusterServer(cluster *clientcmdapi.Cluster) error {
	u, err := url.Parse(cluster.Server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("server must use HTTPS for Kubernetes")
	}

	return nil
}

func validateRESTClientConfig(rc *rest.Config) error {
	if rc.ExecProvider != nil || rc.AuthProvider != nil || rc.Insecure {
		return fmt.Errorf("unverified authentication or transport")
	}

	return nil
}

func readPlanes(
	ctx context.Context,
	mgmt, workload, contextName, name, namespace, provider string,
	expected int,
) (statusFacts, error) {
	var facts statusFacts

	facts.Kind = true

	clients, ctx, cancel, reachable, err := openManagementPlane(ctx, mgmt, contextName)
	if err != nil {
		return facts, err
	}

	if !reachable {
		return facts, nil
	}

	defer cancel()

	facts.API = true

	done, err := checkManagementControllers(ctx, &facts, clients, provider)
	if err != nil || done {
		return facts, err
	}

	clusterResource := clients.dyn.Resource(schema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}).Namespace(namespace)

	cluster, work, done, err := observeWorkloadCluster(
		ctx,
		&facts,
		clients,
		clusterResource,
		workload,
		name,
		namespace,
		expected,
	)
	if err != nil || done {
		return facts, err
	}

	ready, known, err := verifyMachineNodes(ctx, clients.dyn, clusterResource, work, cluster, namespace, name, expected)
	if err != nil || !known {
		return facts, err
	}

	facts.Ready, facts.ReadyKnown = ready, true

	return facts, nil
}

type planeClients struct {
	client kubernetes.Interface
	ext    apiext.Interface
	dyn    dynamic.Interface
}

func openManagementPlane(
	ctx context.Context,
	mgmt, contextName string,
) (planeClients, context.Context, context.CancelFunc, bool, error) {
	cfg, err := explicitREST(mgmt, contextName)
	if err != nil {
		return planeClients{}, nil, nil, false, err
	}

	clients, err := newPlaneClients(cfg)
	if err != nil {
		return planeClients{}, nil, nil, false, err
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if _, err = clients.client.Discovery().ServerVersion(); err != nil {
		cancel()

		if errors.Is(ctx.Err(), context.Canceled) {
			return planeClients{}, nil, nil, false, ctx.Err()
		}

		return planeClients{}, nil, nil, false, nil
	}

	return clients, timeoutCtx, cancel, true, nil
}

func newPlaneClients(cfg *rest.Config) (planeClients, error) {
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return planeClients{}, err
	}

	ext, err := apiext.NewForConfig(cfg)
	if err != nil {
		return planeClients{}, err
	}

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return planeClients{}, err
	}

	return planeClients{client: client, ext: ext, dyn: dyn}, nil
}

func checkManagementControllers(
	ctx context.Context,
	facts *statusFacts,
	clients planeClients,
	provider string,
) (bool, error) {
	ready, err := managementCRDsEstablished(ctx, clients.ext)
	if err != nil {
		return true, err
	}

	if !ready {
		return true, nil
	}

	available, err := providerDeploymentAvailable(ctx, clients.client, provider)
	if err != nil {
		return true, err
	}

	if !available {
		return true, nil
	}

	facts.CAPI = true

	return false, nil
}

func managementCRDsEstablished(ctx context.Context, ext apiext.Interface) (bool, error) {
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
			return false, nil
		}

		if e != nil {
			return false, e
		}

		ready := false

		for _, v := range crd.Status.Conditions {
			if v.Type == "Established" && v.Status == conditionTrue {
				ready = true
			}
		}

		if !ready {
			return false, nil
		}
	}

	return true, nil
}

func providerDeploymentAvailable(ctx context.Context, client kubernetes.Interface, provider string) (bool, error) {
	deployment, err := client.AppsV1().Deployments(provider).Get(ctx, "controller-manager", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	available := false

	for _, v := range deployment.Status.Conditions {
		if v.Type == "Available" && v.Status == conditionTrue {
			available = true
		}
	}

	return available, nil
}

func readWorkloadCluster(
	ctx context.Context,
	clusterResource dynamic.ResourceInterface,
	name string,
) (*unstructured.Unstructured, bool, error) {
	cluster, err := clusterResource.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, err
	}

	return cluster, true, nil
}

func observeWorkloadCluster(
	ctx context.Context,
	facts *statusFacts,
	clients planeClients,
	clusterResource dynamic.ResourceInterface,
	workload, name, namespace string,
	expected int,
) (*unstructured.Unstructured, *kubernetes.Clientset, bool, error) {
	cluster, found, err := readWorkloadCluster(ctx, clusterResource, name)
	if err != nil {
		return nil, nil, true, err
	}

	if !found {
		return nil, nil, true, nil
	}

	facts.Workload = true

	if workload == "" {
		return nil, nil, true, fmt.Errorf("explicit --workload-kubeconfig required for node inspection")
	}

	work, workHost, err := openWorkloadClient(workload)
	if err != nil {
		return nil, nil, true, err
	}

	if err := verifyDistinctIdentities(ctx, clients.client, work); err != nil {
		return nil, nil, true, err
	}

	facts.Expected = expected

	if !workloadClusterObservable(cluster, workHost) {
		return nil, nil, true, nil
	}

	return cluster, work, false, nil
}

func openWorkloadClient(path string) (*kubernetes.Clientset, string, error) {
	workConfig, err := explicitREST(path, "")
	if err != nil {
		return nil, "", err
	}

	work, err := kubernetes.NewForConfig(workConfig)
	if err != nil {
		return nil, "", err
	}

	return work, workConfig.Host, nil
}

func verifyDistinctIdentities(ctx context.Context, client, work kubernetes.Interface) error {
	managementSystem, err := client.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("management identity unavailable: %w", err)
	}

	workloadSystem, err := work.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("workload identity unavailable: %w", err)
	}

	if managementSystem.UID == "" || workloadSystem.UID == "" || managementSystem.UID == workloadSystem.UID {
		return fmt.Errorf("management and workload identity must be distinct and verified")
	}

	return nil
}

func workloadClusterObservable(cluster *unstructured.Unstructured, host string) bool {
	return endpointMatches(cluster, host) && cluster.GetUID() != "" &&
		cluster.GetResourceVersion() != "" && cluster.GetDeletionTimestamp() == nil
}

func verifyMachineNodes(
	ctx context.Context,
	dyn dynamic.Interface,
	clusterResource dynamic.ResourceInterface,
	work kubernetes.Interface,
	cluster *unstructured.Unstructured,
	namespace, name string,
	expected int,
) (readyCount int, knownResult bool, errResult error) {
	machineResource := dyn.Resource(schema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "machines",
	}).Namespace(namespace)
	selector := metav1.ListOptions{LabelSelector: "cluster.x-k8s.io/cluster-name=" + name}

	machines, err := machineResource.List(ctx, selector)
	if err != nil {
		return 0, false, machineListError(err)
	}

	ready, known, err := matchingNodesChecked(ctx, work, machines.Items, name, expected)
	if err != nil || !known {
		return 0, false, err
	}

	again, err := machineResource.List(ctx, selector)
	if err != nil {
		return 0, false, machineListError(err)
	}

	if len(again.Items) != len(machines.Items) {
		return 0, false, nil
	}

	if !machinesFresh(machines.Items, again.Items) {
		return 0, false, nil
	}

	current, err := clusterStillCurrent(ctx, clusterResource, cluster, name)
	if err != nil || !current {
		return 0, false, err
	}

	return ready, true, nil
}

func machineListError(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}

	return fmt.Errorf("list workload machines: %w", err)
}

func machinesFresh(initial, again []unstructured.Unstructured) bool {
	versions := make(map[string]string, len(initial))
	for _, m := range initial {
		if m.GetResourceVersion() == "" {
			return false
		}

		versions[string(m.GetUID())] = m.GetResourceVersion()
	}

	for _, m := range again {
		if m.GetUID() == "" || versions[string(m.GetUID())] != m.GetResourceVersion() || m.GetDeletionTimestamp() != nil {
			return false
		}

		delete(versions, string(m.GetUID()))
	}

	return len(versions) == 0
}

func clusterStillCurrent(
	ctx context.Context,
	clusterResource dynamic.ResourceInterface,
	cluster *unstructured.Unstructured,
	name string,
) (bool, error) {
	current, err := clusterResource.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("re-read workload cluster %s: %w", name, err)
	}

	if current.GetUID() != cluster.GetUID() ||
		current.GetResourceVersion() != cluster.GetResourceVersion() ||
		current.GetDeletionTimestamp() != nil {
		return false, nil
	}

	return true, nil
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

type nodeMatchState struct {
	client      kubernetes.Interface
	cluster     string
	now         time.Time
	providers   map[string]bool
	names       map[string]bool
	uids        map[string]bool
	machineUIDs map[string]bool
}

type machineObservation struct {
	provider     string
	nodeName     string
	refUID       string
	hasUID       bool
	controlPlane bool
}

func matchingNodes(
	ctx context.Context,
	client kubernetes.Interface,
	machines []unstructured.Unstructured,
	cluster string,
	expected int,
) (int, bool) {
	ready, known, _ := matchingNodesChecked(ctx, client, machines, cluster, expected)

	return ready, known
}

func matchingNodesChecked(
	ctx context.Context,
	client kubernetes.Interface,
	machines []unstructured.Unstructured,
	cluster string,
	expected int,
) (readyCount int, knownResult bool, errResult error) {
	if expected <= 0 || len(machines) != expected {
		return 0, false, nil
	}

	state := &nodeMatchState{
		client:      client,
		cluster:     cluster,
		providers:   map[string]bool{},
		names:       map[string]bool{},
		uids:        map[string]bool{},
		machineUIDs: map[string]bool{},
	}
	ready := 0
	controlPlanes := 0

	state.now = time.Now()
	for _, m := range machines {
		n, obs, ok, err := state.matchMachine(ctx, m)
		if err != nil || !ok {
			return 0, false, err
		}

		ready += n

		if obs.controlPlane {
			controlPlanes++
		}
	}

	if controlPlanes != 1 {
		return 0, false, nil
	}

	return ready, true, nil
}

func (s *nodeMatchState) matchMachine(
	ctx context.Context,
	m unstructured.Unstructured,
) (readyCount int, observed machineObservation, okResult bool, errResult error) {
	obs, ok := observeMachine(m, s.cluster, s.providers, s.names, s.machineUIDs)
	if !ok {
		return 0, machineObservation{}, false, nil
	}

	node, err := s.client.CoreV1().Nodes().Get(ctx, obs.nodeName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return 0, machineObservation{}, false, nil
		}

		return 0, machineObservation{}, false, fmt.Errorf("read workload node %s: %w", obs.nodeName, err)
	}

	if !s.acceptNode(node, obs) {
		return 0, machineObservation{}, false, nil
	}

	ready, ok := nodeReadyCount(node, s.now)
	if !ok {
		return 0, machineObservation{}, false, nil
	}

	current, err := nodeStillCurrent(ctx, s.client, obs.nodeName, node)
	if err != nil || !current {
		return 0, machineObservation{}, false, err
	}

	return ready, obs, true, nil
}

func observeMachine(
	m unstructured.Unstructured,
	cluster string,
	providers, names, machineUIDs map[string]bool,
) (machineObservation, bool) {
	owner, ok, _ := unstructured.NestedString(m.Object, specKey, fieldClusterName)
	provider, hasProvider, _ := unstructured.NestedString(m.Object, specKey, providerIDKey)
	nodeName, hasNode, _ := unstructured.NestedString(m.Object, commandStatus, nodeRefKey, nameKey)

	refUID, hasUID, uidErr := unstructured.NestedString(m.Object, commandStatus, nodeRefKey, uidKey)
	if uidErr != nil || (hasUID && refUID == "") {
		return machineObservation{}, false
	}

	_, controlPlane := m.GetLabels()["cluster.x-k8s.io/control-plane"]

	if !validMachineOwnership(owner, ok, cluster, provider, hasProvider, nodeName, hasNode) {
		return machineObservation{}, false
	}

	if !uniqueLiveMachine(m, provider, nodeName, providers, names, machineUIDs) {
		return machineObservation{}, false
	}

	uid := string(m.GetUID())
	providers[provider] = true
	names[nodeName] = true
	machineUIDs[uid] = true

	return machineObservation{
		provider:     provider,
		nodeName:     nodeName,
		refUID:       refUID,
		hasUID:       hasUID,
		controlPlane: controlPlane,
	}, true
}

func validMachineOwnership(
	owner string,
	ownerOK bool,
	cluster, provider string,
	hasProvider bool,
	nodeName string,
	hasNode bool,
) bool {
	prefix := "hypervisor://" + cluster + "/"

	return ownerOK && owner == cluster && hasProvider && validProviderReference(provider, prefix) &&
		hasNode && nodeName != ""
}

func validProviderReference(provider, prefix string) bool {
	if !strings.HasPrefix(provider, prefix) || len(provider) == len(prefix) {
		return false
	}

	return !strings.Contains(strings.TrimPrefix(provider, prefix), "/")
}

func uniqueLiveMachine(
	m unstructured.Unstructured,
	provider, nodeName string,
	providers, names, machineUIDs map[string]bool,
) bool {
	uid := string(m.GetUID())

	return uid != "" && m.GetDeletionTimestamp() == nil &&
		!providers[provider] && !names[nodeName] && !machineUIDs[uid]
}

func (s *nodeMatchState) acceptNode(node *corev1.Node, obs machineObservation) bool {
	if node.UID == "" || node.DeletionTimestamp != nil || node.Spec.ProviderID != obs.provider ||
		s.uids[string(node.UID)] {
		return false
	}

	if obs.hasUID && string(node.UID) != obs.refUID {
		return false
	}

	if !controlPlaneLabelsMatch(obs.controlPlane, node.Labels) {
		return false
	}

	s.uids[string(node.UID)] = true

	return true
}

func controlPlaneLabelsMatch(machineControl bool, labels map[string]string) bool {
	_, nodeControl := labels["node-role.kubernetes.io/control-plane"]
	_, legacyControl := labels["node-role.kubernetes.io/master"]

	if machineControl != nodeControl {
		return false
	}

	return !legacyControl || nodeControl
}

func nodeReadyCount(node *corev1.Node, now time.Time) (int, bool) {
	ready := 0
	found := false

	for _, condition := range node.Status.Conditions {
		if condition.Type != "Ready" {
			continue
		}

		if found || !validReadyHeartbeat(condition.LastHeartbeatTime, now) ||
			!validReadyStatus(condition.Status) {
			return 0, false
		}

		found = true

		if condition.Status == conditionTrue {
			ready++
		}
	}

	if !found || node.ResourceVersion == "" {
		return 0, false
	}

	return ready, true
}

func validReadyHeartbeat(stamp metav1.Time, now time.Time) bool {
	if stamp.IsZero() {
		return false
	}

	heartbeat := stamp.Time
	if heartbeat.Before(now.Add(-5*time.Minute)) || heartbeat.After(now.Add(30*time.Second)) {
		return false
	}

	return true
}

func validReadyStatus(status corev1.ConditionStatus) bool {
	return status == conditionTrue || status == "False"
}

func nodeStillCurrent(
	ctx context.Context,
	client kubernetes.Interface,
	nodeName string,
	node *corev1.Node,
) (bool, error) {
	current, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("re-read workload node %s: %w", nodeName, err)
	}

	if current.UID != node.UID || current.ResourceVersion != node.ResourceVersion ||
		current.DeletionTimestamp != nil {
		return false, nil
	}

	return true, nil
}
