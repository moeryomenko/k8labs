package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

func TestCapacityUsesAlreadyPlacedRequests(t *testing.T) {
	var n node

	n.Metadata.Name = "worker"
	n.Status.Allocatable = map[string]string{"cpu": "2", "memory": "2Gi"}

	var p pod

	p.Spec.Node = "worker"
	p.Spec.Containers = append(p.Spec.Containers, struct {
		Resources struct {
			Requests map[string]string `json:"requests"`
		} `json:"resources"`
	}{})
	p.Spec.Containers[0].Resources.Requests = map[string]string{"cpu": "500m", "memory": "256Mi"}

	got, err := fit([]node{n}, []pod{p})
	if err != nil || got != 3 {
		t.Fatalf("fit %d, %v", got, err)
	}

	if _, err = cpu("bogus"); err == nil {
		t.Fatal("bad cpu accepted")
	}
}

func TestInvalidProfileBeforeCalls(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "kubectl")

	script := "#!/bin/sh\ntouch " + filepath.Join(dir, "called") + "\n"
	if err := os.WriteFile(tool, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	err := run(context.Background(), cluster{tool, "/tmp/isolated"}, options{"spread", "zone", 1, 1, 0, 1}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unsupported placement profile") {
		t.Fatalf("unexpected result %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "called")); !os.IsNotExist(err) {
		t.Fatal("invalid profile called kubectl")
	}
}

func TestTwelveBoundThreeSustainedRejections(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/migration/reference/findings/placement.json")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Capacity struct {
			Observed []placement.Pod `json:"observed"`
		} `json:"capacity"`
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}

	created := map[string]string{}

	for i := range f.Capacity.Observed {
		p := &f.Capacity.Observed[i]

		created[p.Metadata.Name] = p.Metadata.UID
		if p.Spec.Node == "" {
			p.Status.Conditions[0].Message = "0/4 nodes are available: 3 Insufficient cpu, 1 node(s) didn't satisfy plugin(s) [NodeAffinity]."
		}
	}

	var events []placement.Observation
	for i := 0; i <= 10; i++ {
		events = append(events, placement.Observation{At: time.Duration(i) * time.Second, Pods: f.Capacity.Observed})
	}

	r, err := observe(created, []string{"w1", "w2", "w3"}, events, 12)
	if err != nil || r.Bound != 12 || r.Rejected != 3 {
		t.Fatalf("result %+v, %v", r, err)
	}

	input, err := json.Marshal(
		map[string]any{
			"mode":    "capacity",
			"created": created,
			"workers": []string{"w1", "w2", "w3"},
			"events":  events,
			"fit":     12,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	if err = replay(bytes.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}

	var replayed placement.Result
	if err = json.Unmarshal(output.Bytes(), &replayed); err != nil || replayed.Bound != 12 || replayed.Rejected != 3 ||
		!replayed.Simulated {
		t.Fatalf("replay %+v: %v", replayed, err)
	}

	if ready, err := candidate(created, []string{"w1", "w2", "w3"}, nil, f.Capacity.Observed[:14], 12, 1); err != nil ||
		ready {
		t.Fatalf("missing pod must not start stability window: %v, %v", ready, err)
	}

	if ready, err := candidate(created, []string{"w1", "w2", "w3"}, nil, f.Capacity.Observed, 12, 1); err != nil ||
		!ready {
		t.Fatalf("valid snapshot not accepted: %v, %v", ready, err)
	}

	created[f.Capacity.Observed[0].Metadata.Name] = "different"
	if _, err = observe(created, []string{"w1", "w2", "w3"}, events, 12); err == nil {
		t.Fatal("replaced UID accepted")
	}
}

func TestTopologyRequiresPrelabelledDomainsAndStableBalancedPlacement(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/migration/reference/findings/placement.json")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Capacity struct {
			Observed []placement.Pod `json:"observed"`
		} `json:"capacity"`
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}

	pods := f.Capacity.Observed[:12]

	created := map[string]string{}
	for _, p := range pods {
		created[p.Metadata.Name] = p.Metadata.UID
	}

	zones := map[string]string{"w1": "a", "w2": "b", "w3": "c"}

	var events []placement.Observation
	for i := 0; i <= 10; i++ {
		events = append(events, placement.Observation{At: time.Duration(i) * time.Second, Pods: pods})
	}

	if _, err = observeTopology(created, zones, events, 1); err != nil {
		t.Fatal(err)
	}

	if _, err = observeTopology(created, map[string]string{"w1": "a", "w2": "a", "w3": ""}, events, 1); err == nil {
		t.Fatal("missing domain accepted")
	}

	bad := append([]placement.Pod(nil), pods...)
	bad[0].Spec.Node = "w2"

	events[10].Pods = bad
	if _, err = observeTopology(created, zones, events, 1); err == nil {
		t.Fatal("unbalanced topology accepted")
	}
}
