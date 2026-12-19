package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func containers(t *testing.T, data string) []map[string]any {
	t.Helper()

	dec := yaml.NewDecoder(strings.NewReader(data))

	var result []map[string]any

	for {
		var d map[string]any

		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if d["kind"] != "Pod" {
			continue
		}

		spec := d["spec"].(map[string]any)
		for _, c := range spec["containers"].([]any) {
			result = append(result, c.(map[string]any))
		}
	}

	return result
}

func TestRealWorkloads(t *testing.T) {
	for _, name := range []string{"nginx.yaml", "mixed-http-ffmpeg.yaml", "ffmpeg.yaml", "postgres.yaml", "stress-ng.yaml"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", "research", "linux-sched", "workloads", name))
			if err != nil {
				t.Fatal(err)
			}

			original := containers(t, string(data))
			for _, policy := range []string{modeLimited, "unlimited"} {
				out, err := render(string(data), policy, "750m")
				if err != nil {
					t.Fatal(err)
				}

				if strings.Contains(out, "__CPU_LIMIT__") {
					t.Fatal("placeholder remains")
				}

				got := containers(t, out)
				if len(got) != len(original) {
					t.Fatal("container count changed")
				}

				for i, c := range got {
					r := c["resources"].(map[string]any)

					old := original[i]["resources"].(map[string]any)
					if !reflect.DeepEqual(r["requests"], old["requests"]) {
						t.Fatal("requests changed")
					}

					limits := r["limits"].(map[string]any)

					cpu, ok := limits["cpu"]
					if policy == modeLimited && (!ok || cpu != "750m") {
						t.Fatalf("limit: %v", limits)
					}

					if policy == "unlimited" && ok {
						t.Fatalf("limit: %v", limits)
					}
				}
			}
		})
	}
}

func TestCLIAndInvalidTemplates(t *testing.T) {
	data, err := os.ReadFile("../../research/linux-sched/workloads/nginx.yaml")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()

	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err = os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = run([]string{"--manifest", in, "--policy", modeLimited, "--cpu-limit", "750m", "--output", out}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if _, err = os.Stat(out); err != nil {
		t.Fatal(err)
	}

	for _, v := range []string{"bad\nlimits: {}", "0", "-1"} {
		if _, err = render(string(data), modeLimited, v); err == nil {
			t.Fatalf("accepted %q", v)
		}
	}

	for _, bad := range []string{strings.Replace(string(data), "__CPU_LIMIT__", "1", 1), strings.Replace(string(data), "limits:", "broken:", 1), string(data) + "\n# __CPU_LIMIT__\n"} {
		if _, err = render(bad, modeLimited, "1"); err == nil {
			t.Fatal("accepted malformed template")
		}
	}
}
