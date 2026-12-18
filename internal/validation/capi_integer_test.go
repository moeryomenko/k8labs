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
	max := uint64(^uint(0) >> 1)
	tests := []struct {
		name  string
		input any
		want  int
		valid bool
	}{
		{"zero", int(0), 0, true}, {"positive", int(7), 7, true}, {"negative", int(-1), 0, false},
		{"unsigned zero", uint64(0), 0, true}, {"largest int", max, int(max), true},
		{"one beyond int", max + 1, 0, false}, {"maximum uint64", ^uint64(0), 0, false},
		{"fraction", float64(1.5), 0, false}, {"string", "1", 0, false}, {"missing", nil, 0, false},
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
	original, err := os.ReadFile("../../capi/cluster.yaml")
	if err != nil {
		t.Fatal(err)
	}
	overflow := fmt.Sprint(uint64(^uint(0)>>1) + 1)
	for _, tc := range []struct{ name, old, replacement string }{
		{"negative replicas", "replicas: 1", "replicas: -1"},
		{"overflow replicas", "replicas: 1", "replicas: " + overflow},
		{"negative CPU", "cpu: 2", "cpu: -1"},
		{"zero CPU", "cpu: 2", "cpu: 0"},
		{"overflow CPU", "cpu: 2", "cpu: " + overflow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := string(original)
			if !strings.Contains(src, tc.old) {
				t.Fatalf("fixture lacks %q", tc.old)
			}
			p := filepath.Join(t.TempDir(), "manifest.yaml")
			if err := os.WriteFile(p, []byte(strings.Replace(src, tc.old, tc.replacement, 1)), 0600); err != nil {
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
		{"negative cpu", "cpu: 2", "cpu: -1"},
		{"zero cpu", "cpu: 2", "cpu: 0"},
		{"overflow cpu", "cpu: 2", "cpu: 65536"},
		{"negative replicas", "replicas: 1", "replicas: -1"},
		{"zero replicas", "replicas: 1", "replicas: 0"},
		{"overflow replicas", "replicas: 1", "replicas: 4294967296"},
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
