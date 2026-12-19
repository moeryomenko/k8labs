package cpuobserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveSourceFreshScopeAndHTTP(t *testing.T) {
	root, p, _ := podFixture(t)
	id := strings.Repeat("a", 64)
	q := filepath.Join(root, "kubepods.slice", "kubepods-burstable.slice")
	pod := filepath.Join(q, "kubepods-burstable-pod"+strings.ReplaceAll(testUID, "-", "_")+".slice")
	scope := filepath.Join(pod, "crio-"+id+".scope")
	leaf := filepath.Join(scope, "container")

	files := map[string]string{
		valueCpuWeight:         "100\n",
		valueCpuMax:            snapshotCPUMax,
		valueCpuStat:           snapshotCPUStat,
		valueCpuPressure:       "some avg10=0 avg60=0 avg300=0 total=1\nfull avg10=0 avg60=0 avg300=0 total=1\n",
		valueMemoryCurrent:     snapshotMemoryCurrent,
		valueMemoryPeak:        snapshotMemoryPeak,
		valueCgroupType:        snapshotCgroupType,
		valueCgroupControllers: snapshotControllers,
	}
	for _, dir := range []string{q, pod, scope, leaf} {
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	inv := filepath.Join(t.TempDir(), "expected.json")

	content := fmt.Sprintf(
		`{"run_id":"run-1","namespace":"cpu-limits","node":"worker-a","targets":[{"uid":%q,"name":"workload","cell_id":"cell-1","block_id":1}]}`,
		testUID,
	)
	if err := os.WriteFile(inv, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	source := LiveSource(clientFor(p), root, inv, cpuLimitsLabel, workerNameA, valueRun1)
	if v, err := source(context.Background()); err != nil || len(v.Targets) != 4 {
		t.Fatalf("view=%+v err=%v", v, err)
	}

	h := Handler{Root: root, Node: workerNameA, Inventory: source}

	for _, path := range []string{"/readyz", "/metrics", "/snapshot?uid=" + testUID} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, http.NoBody))

		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}

	if err := os.WriteFile(inv, []byte(strings.Replace(content, `"run-1"`, `"other"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))

	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("wrong run accepted")
	}

	if err := os.WriteFile(inv, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	p.Name = "replacement"
	h.Inventory = LiveSource(clientFor(p), root, inv, cpuLimitsLabel, workerNameA, valueRun1)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))

	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("replacement accepted")
	}
}
