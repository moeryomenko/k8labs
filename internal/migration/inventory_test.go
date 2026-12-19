package migration

import (
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cli"
)

func TestFrozenSourceDigests(t *testing.T) {
	for path, want := range map[string]string{
		"../../testdata/migration/proposed/acceptance-cases.json": "497f264045136c518349483f4f649fa1624392a71914d2acec69bd3782876750",
		"../../testdata/migration/migration-map.csv":              "4b75216b22aece52390595f5589732d248622b340b1f602b74226d2967274778",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		got := fmt.Sprintf("%x", sha256.Sum256(data))
		if got != want {
			t.Errorf("%s digest %s, expected supplied fixture %s", path, got, want)
		}
	}
}

// The frozen map is a target inventory, not evidence that a route is ported.
func TestFrozenInventory(t *testing.T) {
	root := filepath.Join("..", "..")

	f, err := os.Open(filepath.Join(root, "testdata", "migration", "migration-map.csv"))
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 114 {
		t.Fatalf("got %d entries, want 113", len(rows)-1)
	}

	seen := map[string]bool{}
	counts := map[string]int{}

	for _, row := range rows[1:] {
		if len(row) != 8 {
			t.Fatalf("malformed row: %v", row)
		}

		key := strings.Join(row[:3], "\x00")
		if seen[key] {
			t.Fatalf("duplicate %q", key)
		}

		seen[key] = true

		counts[row[0]]++
		for _, v := range row {
			if v == "" {
				t.Fatalf("empty field in %q", key)
			}
		}

		if row[0] == "Research" {
			b, err := os.ReadFile(filepath.Join(root, "research", row[1], "Taskfile.yml"))
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(b), "  "+row[2]+":") {
				t.Errorf("missing task %s/%s", row[1], row[2])
			}
		}
	}

	if counts["CLI"] != 28 || counts["Research"] != 85 {
		t.Fatalf("surface counts %v", counts)
	}

	if !seen["CLI\x00validate\x00validate"] {
		t.Error("missing bare validate")
	}
	// Compare both directions: the mapping must not conceal newly added commands.
	for _, family := range []string{"cpu-limits", "kube-sched", "linux-sched", "sched-core-modes", "sched-core-delta"} {
		data, err := os.ReadFile(filepath.Join(root, "research", family, "Taskfile.yml"))
		if err != nil {
			t.Fatal(err)
		}

		parts := strings.SplitN(string(data), "\ntasks:\n", 2)
		if len(parts) != 2 {
			t.Fatalf("missing tasks section in %s", family)
		}

		taskRE := regexp.MustCompile(`(?m)^ {2}([a-z0-9][a-z0-9-]*):\s*$`)
		for _, match := range taskRE.FindAllStringSubmatch(parts[1], -1) {
			if !seen["Research\x00"+family+"\x00"+match[1]] {
				t.Errorf("unmapped task %s/%s", family, match[1])
			}
		}
	}

	checkLegacyRoutes(t, seen)
}

// Frozen from the pre-cutover leaf and dispatch mappings at 5ac6e73. This
// independent list checks the migration map and the actual Go command tree.
func checkLegacyRoutes(t *testing.T, seen map[string]bool) {
	t.Helper()

	const leaves = `agent health
agent install
agent logs
agent start
agent status
cache populate
cache prune
cache verify
cluster adopt
cluster down
cluster kubeconfig
cluster list
cluster shutdown
cluster status
cluster up
image build
image list
image status
network setup
network status
network teardown
snapshot delete
snapshot list
snapshot prune
snapshot restore
snapshot verify
validate
validate manifests`

	root := cli.New(io.Discard, io.Discard)

	for _, entry := range strings.Split(leaves, "\n") {
		parts := strings.Fields(entry)
		if !seen["CLI\x00"+parts[0]+"\x00"+entry] {
			t.Errorf("unmapped historical leaf %s", entry)
		}

		cmd, rest, err := root.Find(parts)
		if err != nil || len(rest) != 0 || !cmd.Runnable() {
			t.Errorf("unregistered Go command %q: remaining=%v err=%v", entry, rest, err)
		}
	}
}
