package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlan(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--workload", "phase5-nginx"}, &out); err != nil ||
		!strings.Contains(out.String(), "nginx-heavy-throttle") {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{"--workload", "invalid"}, &out); err == nil {
		t.Fatal("accepted invalid plan")
	}
}

func TestPhase6LaunchersNeverInvokeKubectl(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	marker := filepath.Join(dir, "called")

	fake := filepath.Join(dir, "kubectl")
	if err = os.WriteFile(fake, []byte("#!/bin/sh\nprintf called > \"$K8LABS_FAKE_MARKER\"\nexit 99\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"run-nginx-latency-test.sh", "run-nginx-latency-test-containerized.sh", "check-wrk.sh"} {
		t.Run(name, func(t *testing.T) {
			script := filepath.Join(root, "research", "cpu-limits", "phase6", "6.1-latency-testing", name)
			cmd := exec.Command("bash", script)

			cmd.Env = append(
				os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"K8LABS_FAKE_MARKER="+marker,
			)

			data, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v", data, err)
			}

			if name == "check-wrk.sh" {
				if !strings.Contains(string(data), "Go available:") {
					t.Fatalf("unexpected check output: %s", data)
				}
			} else if !strings.Contains(string(data), `"name": "nginx-moderate"`) || !strings.Contains(string(data), `"cpu_limit": "2000m"`) {
				t.Fatalf("unexpected plan: %s", data)
			}

			if _, err = os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("launcher invoked kubectl")
			}
		})
	}
}
