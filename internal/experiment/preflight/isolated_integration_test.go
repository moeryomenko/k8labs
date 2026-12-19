package preflight

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/moeryomenko/k8labs/internal/kube"
)

type recordingTransport struct {
	base      http.RoundTripper
	mutations *atomic.Int64
}

func (r recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		r.mutations.Add(1)
	}

	return r.base.RoundTrip(req)
}

func TestP07IsolatedPreflightHasNoWrites(t *testing.T) {
	if os.Getenv("K8LABS_ISOLATED_SCHEDULER_TEST") != "1" {
		t.Skip("opt-in isolated qualification")
	}

	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		t.Fatal("isolated network required")
	}

	seen := map[string]bool{}
	for _, i := range interfaces {
		seen[i.Name] = true
	}

	if !seen["lo"] || !seen["isolated0"] {
		t.Fatal("isolated network required")
	}

	uidMap, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Contains(string(uidMap), "4294967295") {
		t.Fatal("isolated user namespace required")
	}

	assets := os.Getenv("K8LABS_ENVTEST_ASSETS")
	if !filepath.IsAbs(assets) {
		t.Fatal("absolute assets required")
	}

	existing := false

	e := &envtest.Environment{
		BinaryAssetsDirectory:    assets,
		UseExistingCluster:       &existing,
		ControlPlaneStartTimeout: 45 * time.Second,
		ControlPlaneStopTimeout:  15 * time.Second,
	}

	cfg, err := e.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := e.Stop(); e != nil {
			t.Error(e)
		}
	}()

	setup, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ns, err := setup.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	workers := make([]WorkerRef, 0, 2)

	for _, name := range []string{"worker-one", "worker-two"} {
		n, e := setup.CoreV1().
			Nodes().
			Create(ctx, &corev1.Node{Name: name, Labels: map[string]string{"qualification": "before"}}, metav1.CreateOptions{})
		if e != nil {
			t.Fatal(e)
		}

		n.Status.Capacity = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse("4Gi"),
		}
		n.Status.Allocatable = n.Status.Capacity.DeepCopy()
		n.Status.NodeInfo.KernelVersion = "synthetic-kernel"

		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
		if _, e = setup.CoreV1().Nodes().UpdateStatus(ctx, n, metav1.UpdateOptions{}); e != nil {
			t.Fatal(e)
		}

		n, e = setup.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if e != nil {
			t.Fatal(e)
		}

		n.Spec.Taints = nil

		n, e = setup.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{})
		if e != nil {
			t.Fatal(e)
		}

		workers = append(workers, WorkerRef{Name: n.Name, UID: n.UID})
	}

	_, err = setup.CoreV1().
		ConfigMaps("kube-system").
		Create(ctx, &corev1.ConfigMap{Name: "scheduler-config", Labels: map[string]string{"owner": "test"}, Data: map[string]string{"profile": "baseline"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	beforeNodes, err := setup.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	beforeConfig, err := setup.CoreV1().ConfigMaps("kube-system").Get(ctx, "scheduler-config", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var writes atomic.Int64

	monitored := rest.CopyConfig(cfg)
	monitored.WrapTransport = func(base http.RoundTripper) http.RoundTripper { return recordingTransport{base, &writes} }

	scheme := runtime.NewScheme()
	if err = corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	reader, err := client.New(monitored, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	bound := kube.Workload{Reader: reader, Identity: kube.Identity{SystemNamespaceUID: ns.UID}}
	if err = Preflight(ctx, bound, workers); err == nil {
		t.Fatal("two workers accepted")
	}
	// Even with three claimed identities, the missing third worker fails closed.
	claimed := append(append([]WorkerRef(nil), workers...), WorkerRef{Name: "missing", UID: types.UID("missing")})
	if err = Preflight(ctx, bound, claimed); err == nil {
		t.Fatal("missing worker accepted")
	}

	if writes.Load() != 0 {
		t.Fatalf("preflight made %d write requests", writes.Load())
	}

	afterNodes, err := setup.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	afterConfig, err := setup.CoreV1().ConfigMaps("kube-system").Get(ctx, "scheduler-config", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(beforeNodes.Items, afterNodes.Items) || !reflect.DeepEqual(beforeConfig, afterConfig) {
		t.Fatal("preflight changed nodes or scheduler config")
	}
}
