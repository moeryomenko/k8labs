package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var inputs = []string{"packer/variables.pkr.hcl", "versions.lock.yaml", "extensions/manifest.yaml", "packer/scripts/01-configure-system.sh", "research/linux-sched/GATES.md", "research/linux-sched/README.md"}

func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, p := range inputs {
		b, err := os.ReadFile(filepath.Join("../..", p))
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, p)
		if err = os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
func TestImageContract(t *testing.T) {
	if err := check("../.."); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, from, to string }{{"versions.lock.yaml", stock, "0.0.0"}, {"packer/scripts/01-configure-system.sh", "CUSTOM_KERNEL_REPO_URL", "MISSING_REPO"}, {"research/linux-sched/GATES.md", source, "badcommit"}} {
		t.Run(tc.path, func(t *testing.T) {
			dir := fixture(t)
			p := filepath.Join(dir, tc.path)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tc.from) {
				t.Fatal("fixture missing")
			}
			if err = os.WriteFile(p, []byte(strings.ReplaceAll(string(b), tc.from, tc.to)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err = check(dir); err == nil {
				t.Fatal("accepted drift")
			}
		})
	}
}
func TestPackerVariables(t *testing.T) {
	s := "variable \"kernel_version\" {\n default = \"7\"\n}"
	got, err := variable(s, "kernel_version")
	if err != nil || got != "7" {
		t.Fatal(got, err)
	}
	if _, err = variable(s+"\n"+s, "kernel_version"); err == nil {
		t.Fatal("duplicate accepted")
	}
}
