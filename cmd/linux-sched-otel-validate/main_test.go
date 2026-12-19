package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, files []string) string {
	t.Helper()
	root := t.TempDir()

	for _, p := range files {
		b, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}

		out := filepath.Join(root, p)
		if err = os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

func TestRealAndNegativeArtifacts(t *testing.T) {
	files := []string{
		"research/linux-sched/otel/k8s/alloy-daemonset.yaml",
		"research/linux-sched/otel/k8s/alloy-config.alloy.tmpl",
		"research/linux-sched/otel/host/compose.yaml",
		"research/linux-sched/otel/profiles.sh",
		"research/linux-sched/otel/check.sh",
		"research/linux-sched/otel/k8s/alloy-configmap.yaml",
		"research/linux-sched/otel/host/provision-volume.sh",
		"research/linux-sched/Taskfile.yml",
	}

	if err := check("../.."); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ path, from, to string }{
		{files[0], "          securityContext:", "          securityContext:\n            privileged: true"},
		{files[0], "                - SYSLOG\n", ""},
		{files[1], `target_label  = "run_id"`, `target_label  = "run"`},
		{files[1], "__PYROSCOPE_URL__", "missing"},
		{files[2], "-retention-period=336h", "-retention-period=1h"},
		{files[4], "pyroscope_ebpf_pprofs_total", "missing_counter"},
		{files[5], "kind: ConfigMap", "kind: Other"},
	} {
		t.Run(tc.path+tc.from, func(t *testing.T) {
			root := fixture(t, files)
			p := filepath.Join(root, tc.path)

			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(b), tc.from) {
				t.Fatal("fixture missing marker")
			}

			if err = os.WriteFile(p, []byte(strings.ReplaceAll(string(b), tc.from, tc.to)), 0o600); err != nil {
				t.Fatal(err)
			}

			if err = check(root); err == nil {
				t.Fatal("accepted mutated artifact")
			}
		})
	}
}

func TestRejectInitPrivilegedAndMultipleDocs(t *testing.T) {
	b, err := os.ReadFile("../../research/linux-sched/otel/k8s/alloy-daemonset.yaml")
	if err != nil {
		t.Fatal(err)
	}

	s := string(b)

	bad := strings.Replace(
		s,
		"      containers:\n",
		"      initContainers:\n        - name: bad\n          image: example:latest\n          securityContext:\n            privileged: true\n      containers:\n",
		1,
	)
	if err = validateDaemonset(bad); err == nil {
		t.Fatal("accepted unsafe init")
	}

	if err = validateDaemonset(s + "\n---\nkind: ConfigMap\n"); err == nil {
		t.Fatal("accepted second document")
	}
}
