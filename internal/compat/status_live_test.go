package compat

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	liveStatusClusterName         = "k8labs"
	liveStatusProviderNS          = "hypervisor-system"
	liveStatusProviderDeployment  = "controller-manager"
	liveStatusControlLabel        = "cluster.x-k8s.io/control-plane"
	liveStatusMachineLabel        = "cluster.x-k8s.io/cluster-name"
	liveStatusClusterGroup        = "cluster.x-k8s.io"
	liveStatusInfrastructureGroup = "infrastructure.cluster.x-k8s.io"
	liveStatusClusterKind         = "Cluster"
	liveStatusMachineKind         = "Machine"
	liveStatusVersionBeta         = "v1beta2"
	liveStatusVersionAlpha        = "v1alpha1"
	liveStatusControlPlaneAPI     = "controlPlaneEndpoint"
	liveStatusClusterResource     = "clusters"
	liveStatusProviderBase        = "hypervisor://" + liveStatusClusterName + "/"
	liveStatusAPITimeout          = 60 * time.Second
	liveStatusWaitTimeout         = 10 * time.Second
	liveStatusPollInterval        = 100 * time.Millisecond
)

type liveStatusPlane struct {
	cfg    *rest.Config
	client *kubernetes.Clientset
	ext    *apiextensionsclient.Clientset
	dyn    dynamic.Interface
}

type liveStatusCRD struct {
	name    string
	group   string
	plural  string
	kind    string
	version string
}

func startLiveStatusPlane(t *testing.T, assets string) liveStatusPlane {
	t.Helper()

	existing := false
	env := &envtest.Environment{
		BinaryAssetsDirectory:    assets,
		UseExistingCluster:       &existing,
		ControlPlaneStartTimeout: 45 * time.Second,
		ControlPlaneStopTimeout:  15 * time.Second,
	}

	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stop envtest: %v", err)
		}
	})

	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	ext, err := apiextensionsclient.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return liveStatusPlane{cfg: cfg, client: client, ext: ext, dyn: dyn}
}

func writeLiveStatusKubeconfig(t *testing.T, dir, name, contextName string, cfg *rest.Config) string {
	t.Helper()

	raw := clientcmdapi.NewConfig()
	raw.Clusters["cluster"] = &clientcmdapi.Cluster{
		Server:                   cfg.Host,
		CertificateAuthorityData: cfg.CAData,
	}
	raw.AuthInfos["user"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
		Token:                 cfg.BearerToken,
		Username:              cfg.Username,
		Password:              cfg.Password,
	}
	raw.Contexts[contextName] = &clientcmdapi.Context{Cluster: "cluster", AuthInfo: "user"}
	raw.CurrentContext = contextName

	data, err := clientcmd.Write(*raw)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func ensureLiveStatusNamespace(t *testing.T, ctx context.Context, client kubernetes.Interface, name string) types.UID {
	t.Helper()

	ns, err := client.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		created, createErr := client.CoreV1().Namespaces().Create(
			ctx,
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}},
			metav1.CreateOptions{},
		)
		if createErr != nil {
			t.Fatal(createErr)
		}

		ns = created
	} else if err != nil {
		t.Fatal(err)
	}

	if ns.UID == "" {
		t.Fatalf("namespace %s has no UID", name)
	}

	return ns.UID
}

func liveBool(value bool) *bool {
	return &value
}

func createLiveStatusCRD(t *testing.T, ctx context.Context, ext apiextensionsclient.Interface, item liveStatusCRD) {
	t.Helper()

	crd := &apiextv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: item.name},
		Spec: apiextv1.CustomResourceDefinitionSpec{
			Group: item.group,
			Names: apiextv1.CustomResourceDefinitionNames{
				Plural: item.plural,
				Kind:   item.kind,
			},
			Scope: apiextv1.NamespaceScoped,
			Versions: []apiextv1.CustomResourceDefinitionVersion{
				{
					Name:    item.version,
					Served:  true,
					Storage: true,
					Schema: &apiextv1.CustomResourceValidation{
						OpenAPIV3Schema: &apiextv1.JSONSchemaProps{
							Type:                   "object",
							XPreserveUnknownFields: liveBool(true),
						},
					},
					Subresources: &apiextv1.CustomResourceSubresources{
						Status: &apiextv1.CustomResourceSubresourceStatus{},
					},
				},
			},
		},
	}

	if _, err := ext.ApiextensionsV1().
		CustomResourceDefinitions().
		Create(ctx, crd, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func waitLiveStatusCRD(t *testing.T, ctx context.Context, ext apiextensionsclient.Interface, name string) {
	t.Helper()

	deadline := time.Now().Add(liveStatusWaitTimeout)

	for {
		crd, err := ext.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			for _, condition := range crd.Status.Conditions {
				if condition.Type == apiextv1.Established && condition.Status == apiextv1.ConditionTrue {
					return
				}
			}
		}

		if time.Now().After(deadline) {
			t.Fatalf("CRD %s did not become Established: %v", name, err)
		}

		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(liveStatusPollInterval):
		}
	}
}

func createLiveStatusProvider(t *testing.T, ctx context.Context, client kubernetes.Interface) {
	t.Helper()

	ensureLiveStatusNamespace(t, ctx, client, liveStatusProviderNS)

	replicas := int32(1)
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: liveStatusProviderDeployment, Namespace: liveStatusProviderNS},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"control-plane": liveStatusProviderDeployment}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"control-plane": liveStatusProviderDeployment}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "manager", Image: "example.invalid/manager:test"}},
				},
			},
		},
	}

	created, err := client.AppsV1().Deployments(liveStatusProviderNS).Create(ctx, deployment, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	created.Status.Conditions = []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
	}

	if _, err := client.AppsV1().Deployments(liveStatusProviderNS).UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func createLiveStatusCluster(
	t *testing.T,
	ctx context.Context,
	dyn dynamic.Interface,
	workloadServer string,
) *unstructured.Unstructured {
	t.Helper()

	parsed, err := url.Parse(workloadServer)
	if err != nil {
		t.Fatal(err)
	}

	port, err := strconv.ParseInt(parsed.Port(), 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	resource := dyn.Resource(schema.GroupVersionResource{
		Group: liveStatusClusterGroup, Version: liveStatusVersionBeta, Resource: liveStatusClusterResource,
	}).Namespace(statusTestNamespace)

	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": liveStatusClusterGroup + "/" + liveStatusVersionBeta,
		"kind":       liveStatusClusterKind,
		"metadata":   map[string]any{nameKey: liveStatusClusterName, "namespace": statusTestNamespace},
		"spec": map[string]any{
			liveStatusControlPlaneAPI: map[string]any{
				"host": parsed.Hostname(),
				"port": port,
			},
		},
	}}

	created, err := resource.Create(ctx, object, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	return created
}

type liveStatusNodeSpec struct {
	name         string
	controlPlane bool
}

func createLiveStatusWorkload(
	t *testing.T,
	ctx context.Context,
	client kubernetes.Interface,
	dyn dynamic.Interface,
) {
	t.Helper()

	ensureLiveStatusNamespace(t, ctx, client, "kube-system")

	nodes := []liveStatusNodeSpec{
		{name: "k8labs-cp", controlPlane: true},
		{name: "k8labs-worker-0", controlPlane: false},
		{name: "k8labs-worker-1", controlPlane: false},
	}
	machines := dyn.Resource(schema.GroupVersionResource{
		Group: liveStatusClusterGroup, Version: liveStatusVersionBeta, Resource: "machines",
	}).Namespace(statusTestNamespace)

	for _, spec := range nodes {
		labels := map[string]string{liveStatusMachineLabel: liveStatusClusterName}
		machineLabels := map[string]string{liveStatusMachineLabel: liveStatusClusterName}

		if spec.controlPlane {
			labels["node-role.kubernetes.io/control-plane"] = ""
			machineLabels[liveStatusControlLabel] = ""
		}

		createdNode, err := client.CoreV1().Nodes().Create(ctx, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: spec.name, Labels: labels},
			Spec:       corev1.NodeSpec{ProviderID: liveStatusProviderBase + spec.name},
		}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}

		createdNode.Status.Conditions = []corev1.NodeCondition{{
			Type:               corev1.NodeReady,
			Status:             corev1.ConditionTrue,
			LastHeartbeatTime:  metav1.NewTime(time.Now()),
			LastTransitionTime: metav1.NewTime(time.Now()),
		}}

		createdNode, err = client.CoreV1().Nodes().UpdateStatus(ctx, createdNode, metav1.UpdateOptions{})
		if err != nil {
			t.Fatal(err)
		}

		machine := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": liveStatusClusterGroup + "/" + liveStatusVersionBeta,
			"kind":       liveStatusMachineKind,
			"metadata": map[string]any{
				nameKey:     spec.name,
				"namespace": statusTestNamespace,
				"labels":    machineLabels,
			},
			"spec": map[string]any{
				fieldClusterName: liveStatusClusterName,
				providerIDKey:    liveStatusProviderBase + spec.name,
			},
		}}

		created, err := machines.Create(ctx, machine, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}

		if err := unstructured.SetNestedMap(created.Object, map[string]any{
			nodeRefKey: map[string]any{nameKey: spec.name, uidKey: string(createdNode.UID)},
		}, "status"); err != nil {
			t.Fatal(err)
		}

		if _, err := machines.UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClusterStatusAgainstDisposableAPIs(t *testing.T) {
	if os.Getenv("K8LABS_ENVTEST") != "1" {
		t.Skip("set K8LABS_ENVTEST=1 with K8LABS_ENVTEST_ASSETS to run")
	}

	assets := os.Getenv("K8LABS_ENVTEST_ASSETS")
	if !filepath.IsAbs(assets) {
		t.Fatal("absolute K8LABS_ENVTEST_ASSETS required")
	}

	for _, name := range []string{"etcd", "kube-apiserver"} {
		if _, err := os.Stat(filepath.Join(assets, name)); err != nil {
			t.Fatal(err)
		}
	}

	management := startLiveStatusPlane(t, assets)
	workload := startLiveStatusPlane(t, assets)

	ctx, cancel := context.WithTimeout(context.Background(), liveStatusAPITimeout)
	defer cancel()

	managementUID := ensureLiveStatusNamespace(t, ctx, management.client, "kube-system")

	workloadUID := ensureLiveStatusNamespace(t, ctx, workload.client, "kube-system")
	if managementUID == workloadUID {
		t.Fatal("disposable planes reused the same kube-system identity")
	}

	crds := []liveStatusCRD{
		{
			"clusters.cluster.x-k8s.io",
			liveStatusClusterGroup,
			liveStatusClusterResource,
			liveStatusClusterKind,
			liveStatusVersionBeta,
		},
		{"machines.cluster.x-k8s.io", liveStatusClusterGroup, "machines", liveStatusMachineKind, liveStatusVersionBeta},
		{
			"hypervisorclusters.infrastructure.cluster.x-k8s.io",
			liveStatusInfrastructureGroup,
			"hypervisorclusters",
			"HypervisorCluster",
			liveStatusVersionAlpha,
		},
		{
			"hypervisorclustertemplates.infrastructure.cluster.x-k8s.io",
			liveStatusInfrastructureGroup,
			"hypervisorclustertemplates",
			"HypervisorClusterTemplate",
			liveStatusVersionAlpha,
		},
		{
			"hypervisormachines.infrastructure.cluster.x-k8s.io",
			liveStatusInfrastructureGroup,
			"hypervisormachines",
			"HypervisorMachine",
			liveStatusVersionAlpha,
		},
		{
			"hypervisormachinetemplates.infrastructure.cluster.x-k8s.io",
			liveStatusInfrastructureGroup,
			"hypervisormachinetemplates",
			"HypervisorMachineTemplate",
			liveStatusVersionAlpha,
		},
	}
	for _, item := range crds {
		createLiveStatusCRD(t, ctx, management.ext, item)
	}

	for _, item := range crds {
		waitLiveStatusCRD(t, ctx, management.ext, item.name)
	}

	createLiveStatusProvider(t, ctx, management.client)
	cluster := createLiveStatusCluster(t, ctx, management.dyn, workload.cfg.Host)
	createLiveStatusWorkload(t, ctx, workload.client, management.dyn)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	managementKubeconfig := writeLiveStatusKubeconfig(
		t,
		dir,
		"management.yaml",
		statusTestManagementContext,
		management.cfg,
	)
	workloadKubeconfig := writeLiveStatusKubeconfig(t, dir, "workload.yaml", statusTestWorkloadContext, workload.cfg)
	kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\n")
	store := filepath.Join(dir, statusTestStoreEnv)
	cfg := statusConfig(t, dir, kind, store)
	beforeVersion := cluster.GetResourceVersion()

	stdout, stderr, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
		"--management-kubeconfig",
		managementKubeconfig,
		"--workload-kubeconfig",
		workloadKubeconfig,
		"--nodes",
		outputFlagName,
		jsonFormat,
	)
	if err != nil || stderr != "" {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	report := parseStatusReport(t, stdout)

	wantFacts := statusTestFacts{
		Kind:       true,
		API:        true,
		CAPI:       true,
		Workload:   true,
		Ready:      3,
		Expected:   3,
		ReadyKnown: true,
	}
	if report.Cluster != liveStatusClusterName || report.State != statusComplete || report.Facts != wantFacts ||
		report.Nodes == nil || *report.Nodes != "3/3 Ready" {
		t.Fatalf("report=%+v nodes=%v", report, report.Nodes)
	}

	after, err := management.dyn.Resource(schema.GroupVersionResource{
		Group: liveStatusClusterGroup, Version: liveStatusVersionBeta, Resource: liveStatusClusterResource,
	}).Namespace(statusTestNamespace).Get(ctx, liveStatusClusterName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if after.GetResourceVersion() != beforeVersion {
		t.Fatalf("status changed Cluster resourceVersion: %q -> %q", beforeVersion, after.GetResourceVersion())
	}

	if _, err := os.Lstat(store); !os.IsNotExist(err) {
		t.Fatalf("status created snapshot store: %v", err)
	}
}
