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

	used, err := accumulatePodUsage(pods.Items, workers)
	if err != nil {
		return nil, err
	}

	return buildSlotEvidence(ctx, w, workers, used)
}

type resourceUsage struct {
	cpu  int64
	mem  int64
	pods int64
}

func accumulatePodUsage(pods []corev1.Pod, workers []WorkerRef) (map[string]resourceUsage, error) {
	eligible := map[string]bool{}
	for _, ref := range workers {
		eligible[ref.Name] = true
	}

	used := map[string]resourceUsage{}
	for i := range pods {
		if err := addPodUsage(used, &pods[i], eligible); err != nil {
			return nil, err
		}
	}

	return used, nil
}

func addPodUsage(used map[string]resourceUsage, p *corev1.Pod, eligible map[string]bool) error {
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return nil
	}

	if p.Spec.NodeName == "" {
		return errors.New("unbound active pod competes for placement")
	}

	if !eligible[p.Spec.NodeName] {
		return nil
	}

	cpu, mem, err := podRequests(p)
	if err != nil {
		return err
	}

	u := used[p.Spec.NodeName]
	u.pods++

	u.cpu, err = addRequest(u.cpu, cpu)
	if err != nil {
		return err
	}

	u.mem, err = addRequest(u.mem, mem)
	if err != nil {
		return err
	}

	used[p.Spec.NodeName] = u

	return nil
}

func buildSlotEvidence(
	ctx context.Context,
	w kube.Workload,
	workers []WorkerRef,
	used map[string]resourceUsage,
) ([]SlotEvidence, error) {
	result := make([]SlotEvidence, 0, len(workers))
	for _, ref := range workers {
		var node corev1.Node
		if err := w.Reader.Get(ctx, client.ObjectKey{Name: ref.Name}, &node); err != nil {
			return nil, err
		}

		if node.UID != ref.UID {
			return nil, fmt.Errorf("worker %s identity changed", ref.Name)
		}

		evidence, err := workerSlotEvidence(ref, &node, used[ref.Name])
		if err != nil {
			return nil, err
		}

		result = append(result, evidence)
	}

	return result, nil
}

func workerSlotEvidence(ref WorkerRef, node *corev1.Node, u resourceUsage) (SlotEvidence, error) {
	cpu := node.Status.Allocatable.Cpu().MilliValue() - u.cpu
	mem := node.Status.Allocatable.Memory().Value() - u.mem

	podSlots := node.Status.Allocatable.Pods().Value() - u.pods
	if cpu < 0 || mem < 0 || podSlots < 0 {
		return SlotEvidence{}, fmt.Errorf("worker %s overcommitted", ref.Name)
	}

	slots := cpu / 500
	if m := mem / (256 * 1024 * 1024); m < slots {
		slots = m
	}

	if podSlots < slots {
		slots = podSlots
	}

	return SlotEvidence{
		Worker:            ref.Name,
		CPUMillicores:     cpu,
		MemoryBytes:       mem,
		PodSlots:          podSlots,
		ConservativeSlots: slots,
	}, nil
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

	regularCPU, regularMemory, err := sumContainerRequests(p.Spec.Containers)
	if err != nil {
		return 0, 0, err
	}

	sideCPU, sideMemory, peakCPU, peakMemory, err := sumInitContainerRequests(p.Spec.InitContainers)
	if err != nil {
		return 0, 0, err
	}

	return combinePodRequests(p, regularCPU, regularMemory, sideCPU, sideMemory, peakCPU, peakMemory)
}

func sumContainerRequests(containers []corev1.Container) (cpu, memory int64, err error) {
	for i := range containers {
		c := &containers[i]

		cpu, err = addRequest(cpu, c.Resources.Requests.Cpu().MilliValue())
		if err != nil {
			return 0, 0, err
		}

		memory, err = addRequest(memory, c.Resources.Requests.Memory().Value())
		if err != nil {
			return 0, 0, err
		}
	}

	return cpu, memory, nil
}

type initResourceState struct {
	sideCPU, sideMemory int64
	peakCPU, peakMemory int64
}

func sumInitContainerRequests(containers []corev1.Container) (
	sideCPU, sideMemory, peakCPU, peakMemory int64,
	err error,
) {
	var state initResourceState
	for i := range containers {
		if e := addInitContainerRequests(&state, &containers[i]); e != nil {
			return 0, 0, 0, 0, e
		}
	}

	return state.sideCPU, state.sideMemory, state.peakCPU, state.peakMemory, nil
}

func addInitContainerRequests(state *initResourceState, c *corev1.Container) error {
	restartable, err := restartableInitContainer(c)
	if err != nil {
		return err
	}

	cpu := c.Resources.Requests.Cpu().MilliValue()
	mem := c.Resources.Requests.Memory().Value()

	cpu, mem, err = applyInitContainerRequest(state, restartable, cpu, mem)
	if err != nil {
		return err
	}

	if cpu > state.peakCPU {
		state.peakCPU = cpu
	}

	if mem > state.peakMemory {
		state.peakMemory = mem
	}

	return nil
}

func restartableInitContainer(c *corev1.Container) (bool, error) {
	if c.RestartPolicy == nil {
		return false, nil
	}

	if *c.RestartPolicy != corev1.ContainerRestartPolicyAlways {
		return false, errors.New("unsupported init restart policy")
	}

	return true, nil
}

func applyInitContainerRequest(
	state *initResourceState,
	restartable bool,
	cpu, mem int64,
) (resultCPU, resultMemory int64, resultErr error) {
	if restartable {
		var err error

		state.sideCPU, err = addRequest(state.sideCPU, cpu)
		if err != nil {
			return 0, 0, err
		}

		state.sideMemory, err = addRequest(state.sideMemory, mem)
		if err != nil {
			return 0, 0, err
		}

		return state.sideCPU, state.sideMemory, nil
	}

	cpu, err := addRequest(state.sideCPU, cpu)
	if err != nil {
		return 0, 0, err
	}

	mem, err = addRequest(state.sideMemory, mem)
	if err != nil {
		return 0, 0, err
	}

	return cpu, mem, nil
}

func combinePodRequests(
	p *corev1.Pod,
	regularCPU, regularMemory, sideCPU, sideMemory, peakCPU, peakMemory int64,
) (resultCPU, resultMemory int64, resultErr error) {
	cpu, err := addRequest(regularCPU, sideCPU)
	if err != nil {
		return 0, 0, err
	}

	memory, err := addRequest(regularMemory, sideMemory)
	if err != nil {
		return 0, 0, err
	}

	if peakCPU > cpu {
		cpu = peakCPU
	}

	if peakMemory > memory {
		memory = peakMemory
	}

	cpu, err = addRequest(cpu, p.Spec.Overhead.Cpu().MilliValue())
	if err != nil {
		return 0, 0, err
	}

	memory, err = addRequest(memory, p.Spec.Overhead.Memory().Value())
	if err != nil {
		return 0, 0, err
	}

	return cpu, memory, nil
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
