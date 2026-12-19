package kernel

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestHistoricalQoSManifest(t *testing.T) {
	f, err := os.Open("../../../../research/sched-core-modes/workloads/k8s-qos.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	dec := yaml.NewYAMLOrJSONDecoder(f, 4096)
	jobs := map[string]batchv1.Job{}
	namespaces := 0

	for {
		var raw map[string]any
		if err = dec.Decode(&raw); errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if raw == nil {
			continue
		}

		kind, _ := raw["kind"].(string)

		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}

		switch kind {
		case "Namespace":
			namespaces++

			var ns corev1.Namespace
			if err = json.Unmarshal(data, &ns); err != nil {
				t.Fatal(err)
			}

			if ns.Name != "sched-core-modes" {
				t.Fatalf("unexpected namespace %q", ns.Name)
			}
		case "Job":
			var j batchv1.Job
			if err = json.Unmarshal(data, &j); err != nil {
				t.Fatal(err)
			}

			if _, exists := jobs[j.Name]; exists {
				t.Fatalf("duplicate Job %q", j.Name)
			}

			if j.Namespace != "sched-core-modes" {
				t.Fatalf("unexpected Job namespace %q", j.Namespace)
			}

			jobs[j.Name] = j
		default:
			t.Fatalf("unexpected kind %s", kind)
		}
	}

	if namespaces != 1 || len(jobs) != 4 {
		t.Fatalf("namespaces %d jobs %d", namespaces, len(jobs))
	}

	for name, cpu := range map[string]string{"qos-guaranteed": "2", qosBurstableLabel: "4", "qos-besteffort": "2", "qos-quota": "2"} {
		j, ok := jobs[name]
		if !ok {
			t.Fatalf("missing %s", name)
		}

		pod := j.Spec.Template.Spec
		if pod.NodeName != "__NODE_NAME__" || pod.RestartPolicy != corev1.RestartPolicyNever || len(pod.Containers) != 1 {
			t.Fatalf("invalid pod %s", name)
		}

		c := pod.Containers[0]
		if c.Image != "docker.io/alexeiled/stress-ng@sha256:91f1313a67e3c8c23f3c75855019d01c4a43e2f872b099f720047f03309d8ad4" ||
			len(c.Args) < 2 ||
			c.Args[0] != "--cpu" ||
			c.Args[1] != cpu {
			t.Fatalf("invalid workload %s", name)
		}

		if name == "qos-besteffort" {
			if len(c.Resources.Requests) != 0 || len(c.Resources.Limits) != 0 {
				t.Fatal("besteffort resources")
			}

			continue
		}

		wantReq, wantLimit := "250m", "500m"
		if name == "qos-guaranteed" {
			wantReq = "500m"
		}

		if name == qosBurstableLabel {
			wantLimit = "1"
		}

		if c.Resources.Requests.Cpu().String() != wantReq || c.Resources.Limits.Cpu().String() != wantLimit {
			t.Fatalf("resources %s: %+v", name, c.Resources)
		}
	}
}
