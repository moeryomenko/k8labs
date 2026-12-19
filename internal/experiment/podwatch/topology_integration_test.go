package podwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

// expiredReader injects the watch-expired signal, but both initial list and
// UID relist use the real isolated API server.
type expiredReader struct {
	pods  coreclient.PodInterface
	lists int
}

func (r *expiredReader) List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error) {
	r.lists++
	return r.pods.List(ctx, opts)
}

func (r *expiredReader) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	stream := watch.NewRaceFreeFake()
	go stream.Error(&metav1.Status{Code: 410, Reason: metav1.StatusReasonExpired})

	return stream, nil
}

func TestIsolatedTopologyAndExpiry(t *testing.T) {
	requireIsolatedSchedulerTest(t)

	assets, output := os.Getenv("K8LABS_ENVTEST_ASSETS"), os.Getenv("K8LABS_QUALIFICATION_OUT")
	if !filepath.IsAbs(assets) || !filepath.IsAbs(output) {
		t.Fatal("absolute assets and evidence paths required")
	}

	existing := false

	environment := &envtest.Environment{
		BinaryAssetsDirectory:    assets,
		UseExistingCluster:       &existing,
		ControlPlaneStartTimeout: 45 * time.Second,
		ControlPlaneStopTimeout:  15 * time.Second,
	}

	cfg, err := environment.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := environment.Stop(); e != nil {
			t.Error(e)
		}
	}()

	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if err = os.MkdirAll(output, 0o700); err != nil {
		t.Fatal(err)
	}

	dir, err := os.MkdirTemp(output, "topology-")
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("evidence: %s", dir)

	domains := []string{"zone-a", "zone-b", "zone-c"}
	for i, domain := range domains {
		_, err = client.CoreV1().
			Nodes().
			Create(ctx, &corev1.Node{Name: fmt.Sprintf("worker-%d", i), Labels: map[string]string{"topology.kubernetes.io/zone": domain}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}

	pods := client.CoreV1().Pods("default")
	expected := make(map[string]types.UID)

	for i := range 4 {
		name := fmt.Sprintf("topology-%d", i)
		pod := &corev1.Pod{
			Name:   name,
			Labels: map[string]string{"qualification": "topology"},
			Spec: corev1.PodSpec{
				NodeName:   fmt.Sprintf("worker-%d", i/2),
				Containers: []corev1.Container{{Name: "test", Image: "example.invalid/no-kubelet"}},
			},
		}

		created, e := pods.Create(ctx, pod, metav1.CreateOptions{})
		if e != nil {
			t.Fatal(e)
		}

		expected[name] = created.UID
	}

	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}

	list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "qualification=topology"})
	if err != nil {
		t.Fatal(err)
	}

	workers := make(map[string]string)
	for _, node := range nodes.Items {
		workers[node.Name] = node.Labels["topology.kubernetes.io/zone"]
	}

	counts := map[string]int{"zone-a": 0, "zone-b": 0, "zone-c": 0}

	for _, pod := range list.Items {
		domain, ok := workers[pod.Spec.NodeName]
		if !ok {
			t.Fatal("unknown worker")
		}

		counts[domain]++
	}

	if counts["zone-a"] != 2 || counts["zone-b"] != 2 || counts["zone-c"] != 0 {
		t.Fatal(counts)
	}

	if placement.CheckTopology(domains, counts, 1) == nil {
		t.Fatal("empty domain not counted")
	}

	data, err := json.MarshalIndent(
		map[string]any{"counts": counts, "nodes": nodes, "pods": list, "max_skew": 1, "contract_met": false},
		"",
		"  ",
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "topology.json"), append(data, 10), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := &expiredReader{pods: pods}

	err = Observe(ctx, reader, expected, func(Event) error { return nil })
	if !errors.Is(err, ErrContinuity) || reader.lists != 2 {
		t.Fatalf("expiry did not relist and invalidate timing: lists=%d err=%v", reader.lists, err)
	}

	data, err = json.Marshal(
		map[string]any{
			"watch_expiry":  "injected 410",
			"relist":        "real isolated API",
			"list_count":    reader.lists,
			"timing_valid":  false,
			"expected_uids": expected,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "expiry.json"), append(data, 10), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, uid := range expected {
		id := uid

		zero := int64(0)
		if err = pods.Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &id}}); err != nil {
			t.Fatal(err)
		}
	}

	remaining, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "qualification=topology"})
	if err != nil || len(remaining.Items) != 0 {
		t.Fatalf("cleanup incomplete: %v", err)
	}
}
