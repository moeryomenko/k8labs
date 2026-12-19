package cpuobserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerReadOnlyEndpoints(t *testing.T) {
	root, targets := fixture(t)
	calls := 0
	h := Handler{
		Root:      root,
		Node:      workerNameA,
		Inventory: func(context.Context) (InventoryView, error) { calls++; return InventoryView{Targets: targets}, nil },
	}

	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, http.NoBody))

		return w
	}
	if w := request("GET", "/healthz"); w.Code != 200 || calls != 0 {
		t.Fatal("health probe touched inventory")
	}

	if w := request("GET", "/cgroups?uid=../invalid"); w.Code != 400 || calls != 0 {
		t.Fatal("invalid UID queried inventory")
	}

	if w := request("POST", "/metrics"); w.Code != http.StatusMethodNotAllowed || calls != 0 {
		t.Fatal("mutation method accepted")
	}

	if w := request("GET", "/metrics"); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "container_cpu_usage_seconds_total{") {
		t.Fatalf("metrics: %d %s", w.Code, w.Body.String())
	}

	if w := request("GET", "/cgroups?uid=unknown-uid"); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"cgroups":[]`) {
		t.Fatalf("unknown UID: %d %s", w.Code, w.Body.String())
	}

	if w := request("GET", "/readyz"); w.Code != 200 ||
		w.Header().Get("X-K8labs-Readiness-Scope") != "inventory-and-rooted-reads" {
		t.Fatal("incorrect readiness")
	}
}

func TestHandlerFailsClosedOnInventoryError(t *testing.T) {
	h := Handler{
		Inventory: func(context.Context) (InventoryView, error) { return InventoryView{}, errors.New("private details") },
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", http.NoBody))

	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private details") {
		t.Fatal("inventory error leaked or accepted")
	}
}

func TestSnapshotEndpointUsesSourceIdentity(t *testing.T) {
	root, id, targets := snapshotFixture(t)
	h := Handler{Root: root, Node: id.Node, Inventory: func(context.Context) (InventoryView, error) {
		return InventoryView{Targets: targets, Snapshots: map[string]SnapshotIdentity{id.PodUID: id}}, nil
	}}

	request := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, http.NoBody))

		return w
	}
	if w := request("/snapshot?uid=" + id.PodUID); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"run_id":"run-1"`) {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body.String())
	}

	if w := request("/snapshot?uid=" + id.PodUID + "&run_id=forged"); w.Code != 400 {
		t.Fatal("caller-supplied identity accepted")
	}

	if w := request("/snapshot?uid=unknown"); w.Code != 404 {
		t.Fatal("unknown UID accepted")
	}
}
