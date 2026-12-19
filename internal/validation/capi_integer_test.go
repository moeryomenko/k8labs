package validation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/config"
)

func TestIntegerRejectsOverflowAndNegative(t *testing.T) {
	maxValue := uint64(^uint(0) >> 1)

	tests := []struct {
		name  string
		input any
		want  int
		valid bool
	}{
		{"zero", int(0), 0, true},
		{"positive", int(7), 7, true},
		{"negative", int(-1), 0, false},
		{"unsigned zero", uint64(0), 0, true},
		{"largest int", maxValue, int(maxValue), true},
		{"one beyond int", maxValue + 1, 0, false},
		{"maximum uint64", ^uint64(0), 0, false},
		{"fraction", float64(1.5), 0, false},
		{"string", "1", 0, false},
		{"missing", nil, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := integer(tc.input)
			if got != tc.want || ok != tc.valid {
				t.Fatalf("integer(%v) = %d, %v", tc.input, got, ok)
			}
		})
	}
}

func TestSchemasRejectNegativeAndOverflowReplicasAndCPU(t *testing.T) {
	original, err := os.ReadFile(capiClusterYamlPath)
	if err != nil {
		t.Fatal(err)
	}

	overflow := fmt.Sprint(uint64(^uint(0)>>1) + 1)
	for _, tc := range []struct{ name, old, replacement string }{
		{"negative replicas", singleReplicaManifest, "replicas: -1"},
		{"overflow replicas", singleReplicaManifest, "replicas: " + overflow},
		{"negative CPU", twoCPUManifest, "cpu: -1"},
		{"zero CPU", twoCPUManifest, "cpu: 0"},
		{"overflow CPU", twoCPUManifest, "cpu: " + overflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := string(original)
			if !strings.Contains(src, tc.old) {
				t.Fatalf("fixture lacks %q", tc.old)
			}

			p := filepath.Join(t.TempDir(), "manifest.yaml")
			if err := os.WriteFile(p, []byte(strings.Replace(src, tc.old, tc.replacement, 1)), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := CheckSchemas([]string{p}); err == nil {
				t.Fatalf("accepted %s", tc.replacement)
			}
		})
	}
}

func TestConfigRejectsInvalidCPUAndReplicaNumbers(t *testing.T) {
	original, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, old, replacement string }{
		{"negative cpu", twoCPUManifest, "cpu: -1"},
		{"zero cpu", twoCPUManifest, "cpu: 0"},
		{"overflow cpu", twoCPUManifest, "cpu: 65536"},
		{"negative replicas", singleReplicaManifest, "replicas: -1"},
		{"zero replicas", singleReplicaManifest, "replicas: 0"},
		{"overflow replicas", singleReplicaManifest, "replicas: 4294967296"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Parse([]byte(strings.Replace(string(original), tc.old, tc.replacement, 1)))
			if err == nil {
				err = cfg.Validate()
			}

			if err == nil {
				t.Fatalf("accepted %s", tc.replacement)
			}
		})
	}
}
