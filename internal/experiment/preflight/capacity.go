package preflight

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/kube"
)

type SlotEvidence struct {
	Worker            string `json:"worker"`
	CPUMillicores     int64  `json:"free_cpu_millicores"`
	MemoryBytes       int64  `json:"free_memory_bytes"`
	PodSlots          int64  `json:"free_pod_slots"`
	ConservativeSlots int64  `json:"conservative_slots"`
}

// FreeSlots uses current allocatable resources less requests of all active
// bound Pods. Restartable init containers are accounted for as sidecars. This read-only
// snapshot is not a reservation and does not prove scheduler feasibility.
func FreeSlots(ctx context.Context, w kube.Workload, workers []WorkerRef) ([]SlotEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := Preflight(ctx, w, workers); err != nil {
		return nil, err
	}
	var pods corev1.PodList
	if err := w.Reader.List(ctx, &pods); err != nil {
		return nil, err
	}
	type use struct{ cpu, mem, pods int64 }
	used := map[string]use{}
	eligible := map[string]bool{}
	for _, ref := range workers {
		eligible[ref.Name] = true
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if p.Spec.NodeName == "" {
			return nil, errors.New("unbound active pod competes for placement")
		}
		if !eligible[p.Spec.NodeName] {
			continue
		}
		cpu, mem, err := podRequests(p)
		if err != nil {
			return nil, err
		}
		u := used[p.Spec.NodeName]
		u.pods++
		u.cpu, err = addRequest(u.cpu, cpu)
		if err != nil {
			return nil, err
		}
		u.mem, err = addRequest(u.mem, mem)
		if err != nil {
			return nil, err
		}
		used[p.Spec.NodeName] = u
	}

	result := make([]SlotEvidence, 0, len(workers))
	for _, ref := range workers {
		var node corev1.Node
		if err := w.Reader.Get(ctx, client.ObjectKey{Name: ref.Name}, &node); err != nil {
			return nil, err
		}
		if node.UID != ref.UID {
			return nil, fmt.Errorf("worker %s identity changed", ref.Name)
		}
		u := used[ref.Name]
		cpu := node.Status.Allocatable.Cpu().MilliValue() - u.cpu
		mem := node.Status.Allocatable.Memory().Value() - u.mem
		podSlots := node.Status.Allocatable.Pods().Value() - u.pods
		if cpu < 0 || mem < 0 || podSlots < 0 {
			return nil, fmt.Errorf("worker %s overcommitted", ref.Name)
		}
		slots := cpu / 500
		if m := mem / (256 * 1024 * 1024); m < slots {
			slots = m
		}
		if podSlots < slots {
			slots = podSlots
		}
		result = append(
			result,
			SlotEvidence{Worker: ref.Name, CPUMillicores: cpu, MemoryBytes: mem, PodSlots: podSlots, ConservativeSlots: slots},
		)
	}
	return result, nil
}

func addRequest(total, amount int64) (int64, error) {
	if amount < 0 || total > math.MaxInt64-amount {
		return 0, errors.New("invalid resource request")
	}
	return total + amount, nil
}

func podRequests(p *corev1.Pod) (resultCPU, resultMemory int64, resultErr error) {
	if err := validatePodResourceState(p); err != nil {
		return 0, 0, err
	}
	regularCPU, regularMem := int64(0), int64(0)
	for i := range p.Spec.Containers {
		c := &p.Spec.Containers[i]
		var err error
		regularCPU, err = addRequest(regularCPU, c.Resources.Requests.Cpu().MilliValue())
		if err != nil {
			return 0, 0, err
		}
		regularMem, err = addRequest(regularMem, c.Resources.Requests.Memory().Value())
		if err != nil {
			return 0, 0, err
		}
	}
	sideCPU, sideMem, peakCPU, peakMem := int64(0), int64(0), int64(0), int64(0)
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		if c.RestartPolicy != nil && *c.RestartPolicy != corev1.ContainerRestartPolicyAlways {
			return 0, 0, errors.New("unsupported init restart policy")
		}
		cpu, mem := c.Resources.Requests.Cpu().MilliValue(), c.Resources.Requests.Memory().Value()
		var err error
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			sideCPU, err = addRequest(sideCPU, cpu)
			if err != nil {
				return 0, 0, err
			}
			sideMem, err = addRequest(sideMem, mem)
			if err != nil {
				return 0, 0, err
			}
			cpu, mem = sideCPU, sideMem
		} else {
			cpu, err = addRequest(sideCPU, cpu)
			if err != nil {
				return 0, 0, err
			}
			mem, err = addRequest(sideMem, mem)
			if err != nil {
				return 0, 0, err
			}
		}
		if cpu > peakCPU {
			peakCPU = cpu
		}
		if mem > peakMem {
			peakMem = mem
		}
	}
	cpu, err := addRequest(regularCPU, sideCPU)
	if err != nil {
		return 0, 0, err
	}
	mem, err := addRequest(regularMem, sideMem)
	if err != nil {
		return 0, 0, err
	}
	if peakCPU > cpu {
		cpu = peakCPU
	}
	if peakMem > mem {
		mem = peakMem
	}
	cpu, err = addRequest(cpu, p.Spec.Overhead.Cpu().MilliValue())
	if err != nil {
		return 0, 0, err
	}
	mem, err = addRequest(mem, p.Spec.Overhead.Memory().Value())
	if err != nil {
		return 0, 0, err
	}
	return cpu, mem, nil
}

func validatePodResourceState(p *corev1.Pod) error {
	for _, condition := range p.Status.Conditions {
		if (condition.Type == corev1.PodResizePending || condition.Type == corev1.PodResizeInProgress) &&
			condition.Status == corev1.ConditionTrue {
			return errors.New("pod resize is unresolved")
		}
	}
	if p.Spec.Resources != nil {
		return errors.New("pod-level resource requests require explicit qualification")
	}
	return nil
}
