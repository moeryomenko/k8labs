package cpulimitsworkload

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestRenderAllPoliciesAndWorkloads(t *testing.T) {
	source, err := os.ReadFile("../../../research/cpu-limits/workloads/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"cpu-bound", "io-bound", "memory-bound", "hybrid"} {
		for _, p := range []string{"fit", "best-effort", "request-low", "request-high", "guaranteed-low", "burstable-low"} {
			t.Run(w+"/"+p, func(t *testing.T) {
				out, err := Render(source, w, p, "worker-a", "run-17", "1000m", "250m")
				if err != nil {
					t.Fatal(err)
				}
				var pod struct {
					Spec struct {
						Node       string `yaml:"nodeName"`
						Containers []struct {
							Resources map[string]map[string]string `yaml:"resources"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				}
				if err := yaml.Unmarshal(out, &pod); err != nil {
					t.Fatal(err)
				}
				if pod.Spec.Node != "worker-a" || len(pod.Spec.Containers) == 0 {
					t.Fatal("wrong pod")
				}
				for _, c := range pod.Spec.Containers {
					wantLimit, wantRequest := "", ""
					switch p {
					case "fit":
						wantLimit, wantRequest = "1000m", "1000m"
					case "request-low":
						wantRequest = "100m"
					case "request-high":
						wantRequest = "1000m"
					case "guaranteed-low":
						wantLimit, wantRequest = "250m", "250m"
					case "burstable-low":
						wantLimit, wantRequest = "250m", "100m"
					}
					if c.Resources["limits"]["cpu"] != wantLimit || c.Resources["requests"]["cpu"] != wantRequest {
						t.Fatalf("unexpected resources: %v", c.Resources)
					}
				}
			})
		}
	}
}
func TestRejectInvalidInputs(t *testing.T) {
	source, err := os.ReadFile("../../../research/cpu-limits/workloads/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                                  string
		source                                []byte
		workload, policy, node, run, fit, low string
	}{
		{"unknown workload", source, "bad", "fit", "node", "run", "1", "1"},
		{"unknown policy", source, "hybrid", "bad", "node", "run", "1", "1"},
		{"node injection", source, "hybrid", "fit", "node\n  malicious: true", "run", "1", "1"},
		{"label injection", source, "hybrid", "fit", "node", "run\n  x: y", "1", "1"},
		{"invalid quantity", source, "hybrid", "fit", "node", "run", "-1", "1"},
		{"low exceeds fit", source, "hybrid", "fit", "node", "run", "100m", "250m"},
		{"request exceeds limit", source, "hybrid", "burstable-low", "node", "run", "1000m", "50m"},
		{"unknown placeholder", []byte(strings.Replace(string(source), "__NODE__", "__EVIL__", 1)), "cpu-bound", "fit", "node", "run", "1", "1"},
		{"repeated placeholder", []byte(strings.Replace(string(source), "__NODE__", "__NODE__ # __NODE__", 1)), "cpu-bound", "fit", "node", "run", "1", "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Render(tt.source, tt.workload, tt.policy, tt.node, tt.run, tt.fit, tt.low); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}
