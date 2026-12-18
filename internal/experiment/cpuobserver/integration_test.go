package cpuobserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestFakeKubernetesObserverSnapshotAndReplacement(t *testing.T) {
	root, p, want := podFixture(t)
	id := strings.Repeat("a", 64)
	qos := filepath.Join(root, "kubepods.slice", "kubepods-burstable.slice")
	pod := filepath.Join(qos, "kubepods-burstable-pod"+strings.ReplaceAll(testUID, "-", "_")+".slice")
	scope := filepath.Join(pod, "crio-"+id+".scope")
	dirs := []string{qos, pod, scope, filepath.Join(scope, "container")}
	files := map[string]string{"cpu.weight": "200\n", "cpu.max": "50000 100000\n", "cpu.stat": "usage_usec 1500000\nnr_periods 12\nnr_throttled 3\nthrottled_usec 250000\n", "cpu.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=2500000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=1000\n", "memory.current": "1024\n", "memory.peak": "2048\n", "cgroup.type": "domain\n", "cgroup.controllers": "cpu memory\n"}
	for _, dir := range dirs {
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	identity := SnapshotIdentity{RunID: want.RunID, BlockID: 1, CellID: want.CellID, Node: "worker-a", PodUID: want.UID}
	h := Handler{Root: root, Node: "worker-a", Inventory: func(ctx context.Context) (InventoryView, error) {
		return KubernetesView(ctx, clientFor(p), root, "cpu-limits", "worker-a", []ExpectedPod{want}, map[string]SnapshotIdentity{want.UID: identity})
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/snapshot?uid="+want.UID, http.NoBody))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"pod_uid":"`+want.UID+`"`) || !strings.Contains(w.Body.String(), `"usage_usec":1500000`) {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body.String())
	}
	p.UID = types.UID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/snapshot?uid="+want.UID, http.NoBody))
	if w.Code != 503 || strings.Contains(w.Body.String(), "usage_usec") {
		t.Fatal("replacement served stale evidence")
	}
}
