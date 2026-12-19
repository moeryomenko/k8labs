package cpulimitsworkload

import (
	"encoding/json"
	"os"
	"testing"

	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func TestRenderFrozenCellsAndNoise(t *testing.T) {
	source, err := os.ReadFile("../../../research/cpu-limits/workloads/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}

	for _, cell := range cpulimits.Cells() {
		t.Run(cell.ID, func(t *testing.T) {
			raw, err := RenderCell(source, cell.ID, "worker-a", "run-1", oneCPU, quarterCPU)
			if err != nil {
				t.Fatal(err)
			}

			var doc map[string]any
			if err = yaml.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}

			meta := doc["metadata"].(map[string]any)

			labels := meta["labels"].(map[string]any)
			if labels["cpu-limits.k8labs.io/cell-id"] != cell.ID || labels["cpu-limits.k8labs.io/run-id"] != "run-1" {
				t.Fatal("wrong labels")
			}

			noise, err := NoiseManifest(cell.ID, "worker-a", "run-1")
			if cell.Condition == "solo" {
				if err == nil {
					t.Fatal("noise accepted in solo")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			var pod corev1.Pod
			if err = json.Unmarshal(noise, &pod); err != nil {
				t.Fatal(err)
			}

			if pod.Labels["cpu-limits.k8labs.io/cell-id"] != cell.ID || pod.Spec.NodeName != "worker-a" ||
				len(pod.Spec.Containers) != 1 {
				t.Fatal("wrong support Pod")
			}

			cpu := pod.Spec.Containers[0].Resources.Requests.Cpu()
			if cpu == nil || cpu.MilliValue() != 1000 {
				t.Fatal("wrong noise request")
			}
		})
	}
}

func TestRenderCellRejectsUnknown(t *testing.T) {
	if _, err := RenderCell(nil, "unknown", "worker-a", valueRun, "1", "1"); err == nil {
		t.Fatal("unknown cell accepted")
	}

	if _, err := NoisePod("unknown", "worker-a", valueRun); err == nil {
		t.Fatal("unknown cell accepted")
	}
}
