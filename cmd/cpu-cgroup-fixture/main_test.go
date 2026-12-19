package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
)

func TestFixtureCaptureAndDeltas(t *testing.T) {
	root := t.TempDir()
	dirs := []string{"qos", "qos/pod", "qos/pod/app.scope"}
	files := map[string]string{
		"cpu.weight":         "100\n",
		"cpu.max":            "50000 100000\n",
		"cpu.stat":           "usage_usec 10\nnr_periods 5\nnr_throttled 2\nthrottled_usec 1\n",
		"cpu.pressure":       "some avg10=0 avg60=0 avg300=0 total=1\nfull avg10=0 avg60=0 avg300=0 total=1\n",
		"memory.current":     "1024\n",
		"memory.peak":        "2048\n",
		"cgroup.type":        "domain\n",
		"cgroup.controllers": "cpu memory\n",
	}

	for _, dir := range dirs {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}

		for name, data := range files {
			if err := os.WriteFile(filepath.Join(p, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	inv := filepath.Join(root, "inventory.json")

	raw := `{"pods":[{"uid":"uid","namespace":"ns","pod":"pod","qos":"Burstable","cell_id":"cell","containers":[{"name":"","cgroups":{"qos_slice":"qos","pod_slice":"qos/pod"}},{"name":"app","cgroups":{"container_scope":"qos/pod/app.scope"}}]}]}`
	if err := os.WriteFile(inv, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	args := make([]string, 0, 18)
	args = append(
		args,
		"--root",
		root,
		"--inventory",
		inv,
		"--pod-uid",
		"uid",
		"--run-id",
		"run",
		"--block-id",
		"1",
		"--cell-id",
		"cell",
		"--node",
		"node",
		"--captured-at",
		"2026-01-01T00:00:00Z",
	)

	var out bytes.Buffer
	if err := run(args, &out); err != nil {
		t.Fatal(err)
	}

	var first struct {
		Qualification string               `json:"qualification"`
		Snapshot      cpuobserver.Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(out.Bytes(), &first); err != nil || first.Qualification != "fixture-only" ||
		len(first.Snapshot.Levels) != 3 {
		t.Fatalf("capture: %s %v", out.String(), err)
	}

	old := append([]byte(nil), out.Bytes()...)

	var err error

	prior := filepath.Join(root, "before.json")
	if err = os.WriteFile(prior, old, 0o600); err != nil {
		t.Fatal(err)
	}

	args[len(args)-1] = "2026-01-01T00:00:01Z"
	args = append(args, "--before", prior)

	out.Reset()

	if err = run(args, &out); err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(out.Bytes(), []byte(`"usage_usec":0`)) {
		t.Fatalf("missing delta: %s", out.String())
	}

	if err := os.WriteFile(prior, bytes.Replace(old, []byte(`"fixture-only"`), []byte(`"qualified"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := run(args, &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted wrong qualification")
	}

	if err := os.WriteFile(prior, old, 0o600); err != nil {
		t.Fatal(err)
	}

	args[len(args)-3] = "2026-01-01T00:00:00Z"

	out.Reset()

	if err = run(args, &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted non-forward snapshot")
	}
}
