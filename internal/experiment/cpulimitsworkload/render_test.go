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

	for _, w := range []string{workloadCpuBound, "io-bound", "memory-bound", modeHybrid} {
		for _, p := range []string{fitLabel, "best-effort", "request-low", "request-high", "guaranteed-low", workloadBurstableLow} {
			t.Run(w+"/"+p, func(t *testing.T) {
				out, err := Render(source, w, p, "worker-a", "run-17", oneCPU, quarterCPU)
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
					case fitLabel:
						wantLimit, wantRequest = oneCPU, oneCPU
					case "request-low":
						wantRequest = tenthCPU
					case "request-high":
						wantRequest = oneCPU
					case "guaranteed-low":
						wantLimit, wantRequest = quarterCPU, quarterCPU
					case workloadBurstableLow:
						wantLimit, wantRequest = quarterCPU, tenthCPU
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
		{"unknown workload", source, invalidInput, fitLabel, nodeLabel, valueRun, "1", "1"},
		{"unknown policy", source, modeHybrid, invalidInput, nodeLabel, valueRun, "1", "1"},
		{"node injection", source, modeHybrid, fitLabel, "node\n  malicious: true", valueRun, "1", "1"},
		{"label injection", source, modeHybrid, fitLabel, nodeLabel, "run\n  x: y", "1", "1"},
		{"invalid quantity", source, modeHybrid, fitLabel, nodeLabel, valueRun, "-1", "1"},
		{"low exceeds fit", source, modeHybrid, fitLabel, nodeLabel, valueRun, tenthCPU, quarterCPU},
		{"request exceeds limit", source, modeHybrid, workloadBurstableLow, nodeLabel, valueRun, oneCPU, "50m"},
		{
			"unknown placeholder",
			[]byte(strings.Replace(string(source), valueNODE, "__EVIL__", 1)),
			workloadCpuBound,
			fitLabel,
			nodeLabel,
			valueRun,
			"1",
			"1",
		},
		{
			"repeated placeholder",
			[]byte(strings.Replace(string(source), valueNODE, "__NODE__ # __NODE__", 1)),
			workloadCpuBound,
			fitLabel,
			nodeLabel,
			valueRun,
			"1",
			"1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Render(tt.source, tt.workload, tt.policy, tt.node, tt.run, tt.fit, tt.low); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}
