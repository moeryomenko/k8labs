package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"os"
	"testing"
)

func TestMigrationMapRoutes(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/migration/migration-map.csv")
	if err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256(raw)
	if fmt.Sprintf("%x", digest) != "4b75216b22aece52390595f5589732d248622b340b1f602b74226d2967274778" {
		t.Fatal("frozen migration map changed")
	}

	source, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	if len(source) != 114 {
		t.Fatalf("expected 113 mapped entries, got %d", len(source)-1)
	}

	shared := map[string]int{
		"go test ./experiments/... ./internal/...":                             5,
		"k8labs experiment analyze linux-sched/quota-v3 --run <id>":            3,
		"k8labs experiment freeze linux-sched/quota-v3 --kind size --run <id>": 3,
		"k8labs experiment data prune linux-sched":                             2,
	}
	routes := map[string]int{}
	seen := map[[3]string]bool{}

	for _, a := range source[1:] {
		if len(a) != 8 {
			t.Fatalf("invalid mapping row: %v", a)
		}

		key := [3]string{a[0], a[1], a[2]}
		if key[0] == "" || key[1] == "" || key[2] == "" || seen[key] {
			t.Fatalf("duplicate %v", key)
		}

		seen[key] = true
		if a[3] == "" || a[4] == "" || a[5] == "" || a[6] == "" || a[7] == "" {
			t.Fatalf("incomplete mapping for %v", key)
		}

		routes[a[4]]++
	}

	for route, count := range routes {
		if count > 1 && shared[route] != count {
			t.Fatalf("unexpected shared route %q: %d", route, count)
		}
	}

	for route, count := range shared {
		if routes[route] != count {
			t.Fatalf("shared route %q: got %d, want %d", route, routes[route], count)
		}
	}
}
