package cpuobserver

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// InventoryView binds targets and capture identities in one observation.
// The source must keep the returned data immutable while a request uses it.
type InventoryView struct {
	Targets   []Target
	Snapshots map[string]SnapshotIdentity
}

// InventorySource must obtain a fresh, runner-authorized view on each call.
// Returning fixture targets does not establish live ownership.
type InventorySource func(context.Context) (InventoryView, error)

// Handler exposes read-only observer endpoints. It never starts a listener.
// Readiness indicates inventory and rooted reads are available, not complete
// evidence, target ownership, collector coverage or uninterrupted observation.
type Handler struct {
	Root, Node string
	Inventory  InventorySource
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		return
	}

	if r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))

		return
	}

	if !knownObserverPath(r.URL.Path) {
		http.NotFound(w, r)
		return
	}

	uid, ok := observerRequestUID(r)
	if !ok {
		http.Error(w, "one valid UID is required", http.StatusBadRequest)
		return
	}

	view, ok := lookupObserverInventory(w, r, h.Inventory)
	if !ok {
		return
	}

	dispatchObserverPath(w, h, view, uid, r.URL.Path)
}

func knownObserverPath(p string) bool {
	return p == "/metrics" || p == cgroupsPath || p == valueSnapshot || p == "/readyz"
}

func observerRequestUID(r *http.Request) (string, bool) {
	if r.URL.Path != cgroupsPath && r.URL.Path != valueSnapshot {
		return "", true
	}

	query := r.URL.Query()

	uids := query["uid"]
	if len(query) != 1 || len(uids) != 1 || !uidPattern.MatchString(uids[0]) {
		return "", false
	}

	return uids[0], true
}

func lookupObserverInventory(
	w http.ResponseWriter,
	r *http.Request,
	inventory InventorySource,
) (InventoryView, bool) {
	if inventory == nil {
		http.Error(w, "inventory unavailable", http.StatusServiceUnavailable)
		return InventoryView{}, false
	}

	view, err := inventory(r.Context())
	if err != nil {
		http.Error(w, "inventory unavailable", http.StatusServiceUnavailable)
		return InventoryView{}, false
	}

	if r.Context().Err() != nil {
		http.Error(w, "request canceled", http.StatusServiceUnavailable)
		return InventoryView{}, false
	}

	return view, true
}

func dispatchObserverPath(w http.ResponseWriter, h Handler, view InventoryView, uid, requestPath string) {
	switch requestPath {
	case "/metrics":
		renderObserverMetrics(w, h, view)
	case "/readyz":
		renderObserverReadiness(w, h, view)
	case cgroupsPath:
		renderObserverCgroups(w, h, view, uid)
	case valueSnapshot:
		renderObserverSnapshot(w, h, view, uid)
	}
}

func renderObserverMetrics(w http.ResponseWriter, h Handler, view InventoryView) {
	text, err := Render(h.Root, view.Targets, h.Node)
	if err != nil {
		http.Error(w, "cgroup observation unavailable", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

func renderObserverReadiness(w http.ResponseWriter, h Handler, view InventoryView) {
	if _, err := Render(h.Root, view.Targets, h.Node); err != nil {
		http.Error(w, "observer unavailable", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-K8labs-Readiness-Scope", "inventory-and-rooted-reads")
	_, _ = w.Write([]byte("ok\n"))
}

func renderObserverCgroups(w http.ResponseWriter, h Handler, view InventoryView, uid string) {
	groups, err := CgroupsForUID(h.Root, uid, view.Targets)
	if err != nil {
		http.Error(w, "cgroup observation unavailable", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		UID     string   `json:"uid"`
		Cgroups []Cgroup `json:"cgroups"`
	}{uid, groups})
}

func renderObserverSnapshot(w http.ResponseWriter, h Handler, view InventoryView, uid string) {
	identity, ok := view.Snapshots[uid]
	if !ok || identity.PodUID != uid || identity.Node != h.Node {
		http.Error(w, "snapshot identity unavailable", http.StatusNotFound)
		return
	}

	identity.CapturedAt = time.Now().UTC()

	snapshot, err := Capture(h.Root, identity, view.Targets)
	if err != nil {
		http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(snapshot)
}
