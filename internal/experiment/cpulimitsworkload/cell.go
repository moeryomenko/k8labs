package cpulimitsworkload

import (
	"encoding/json"
	"errors"
	"fmt"

	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func frozenCell(id string) (cpulimits.Cell, error) {
	for _, c := range cpulimits.Cells() {
		if c.ID == id {
			return c, nil
		}
	}

	return cpulimits.Cell{}, errors.New("unknown frozen cell")
}

// RenderCell renders a frozen target and adds its exact cell identity label.
// Output is a manifest only; callers must independently authorize its use.
func RenderCell(source []byte, cellID, node, runID, fit, low string) ([]byte, error) {
	cell, err := frozenCell(cellID)
	if err != nil {
		return nil, err
	}

	raw, err := Render(source, cell.Workload, cell.Policy, node, runID, fit, low)
	if err != nil {
		return nil, err
	}

	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}

	meta, ok := doc["metadata"].(map[string]any)
	if !ok {
		return nil, errors.New("missing Pod metadata")
	}

	labels, ok := meta["labels"].(map[string]any)
	if !ok || labels["cpu-limits.k8labs.io/run-id"] != runID {
		return nil, errors.New("missing or changed run label")
	}

	if existing, found := labels["cpu-limits.k8labs.io/cell-id"]; found && existing != cellID {
		return nil, errors.New("conflicting cell label")
	}

	labels["cpu-limits.k8labs.io/cell-id"] = cellID

	return yaml.Marshal(doc)
}

// NoisePod returns the fixed support Pod for a contention cell. It contains no
// ownership metadata; the dispatching adapter must add and verify ownership.
func NoisePod(cellID, node, runID string) (*corev1.Pod, error) {
	cell, err := frozenCell(cellID)
	if err != nil {
		return nil, err
	}

	if cell.Condition != "contention" {
		return nil, errors.New("noise Pod requires a contention cell")
	}

	if len(validation.IsDNS1123Subdomain(node)) != 0 || runID == "" || len(validation.IsValidLabelValue(runID)) != 0 {
		return nil, errors.New("invalid node or run ID")
	}

	name := podName("noise", cell.ID, runID)
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, fmt.Errorf("invalid generated name")
	}

	return &corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"app.kubernetes.io/name":       "cpu-limits-support",
				"cpu-limits.k8labs.io/run-id":  runID,
				"cpu-limits.k8labs.io/cell-id": cell.ID,
			},
		},
		Spec: corev1.PodSpec{
			NodeName:      node,
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{
				{
					Name:  workloadStressNg,
					Image: "polinux/stress-ng@sha256:aa26e8ffd2c0a1192de691a22401a5fd008a940bb8f30dc2a4ddfe72e0dfdc10",
					Args:  []string{"--cpu", "1", "--cpu-method", "matrixprod", "--timeout", "25s"},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(oneCPU)},
					},
				},
			},
		},
	}, nil
}

// NoiseManifest serializes the support Pod in JSON, which is valid YAML.
func NoiseManifest(cellID, node, runID string) ([]byte, error) {
	pod, err := NoisePod(cellID, node, runID)
	if err != nil {
		return nil, err
	}

	return json.Marshal(pod)
}
