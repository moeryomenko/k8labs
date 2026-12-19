// Package preflight inspects bound workload identities without mutation.
package preflight

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/kube"
)

type WorkerRef struct {
	Name string
	UID  types.UID
}

// Preflight reads only the explicitly bound workload API and performs no writes.
// This is an identity/capacity gate, not a scheduler restart or live runner.
func Preflight(ctx context.Context, workload kube.Workload, workers []WorkerRef) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if err := validateWorkloadCluster(ctx, workload, workers); err != nil {
		return err
	}

	kernel := ""
	names := map[string]bool{}

	ids := map[types.UID]bool{}
	for _, ref := range workers {
		if invalidWorkerReference(names, ids, ref) {
			return errors.New("invalid worker identity")
		}

		names[ref.Name] = true
		ids[ref.UID] = true

		var n corev1.Node
		if err := workload.Reader.Get(ctx, client.ObjectKey{Name: ref.Name}, &n); err != nil {
			return err
		}

		if err := validateWorkerIdentity(ref, &n); err != nil {
			return err
		}

		if kernel == "" {
			kernel = n.Status.NodeInfo.KernelVersion
		} else if kernel != n.Status.NodeInfo.KernelVersion {
			return errors.New("heterogeneous worker kernels")
		}

		if err := validateWorkerTaints(ref, &n); err != nil {
			return err
		}

		if err := validateWorkerCapacity(ref, &n); err != nil {
			return err
		}
	}

	return nil
}

func validateWorkerTaints(ref WorkerRef, n *corev1.Node) error {
	for _, taint := range n.Spec.Taints {
		if taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute {
			return fmt.Errorf("worker %s has an unsupported taint", ref.Name)
		}
	}

	return nil
}

func invalidWorkerReference(names map[string]bool, ids map[types.UID]bool, ref WorkerRef) bool {
	return ref.Name == "" || ref.UID == "" || names[ref.Name] || ids[ref.UID]
}

func validateWorkerIdentity(ref WorkerRef, n *corev1.Node) error {
	if _, ok := n.Labels["node-role.kubernetes.io/control-plane"]; ok {
		return fmt.Errorf("worker %s is a control-plane node", ref.Name)
	}

	if n.UID != ref.UID || n.Spec.Unschedulable {
		return fmt.Errorf("worker %s changed or is unschedulable", ref.Name)
	}

	if n.Status.NodeInfo.KernelVersion == "" {
		return fmt.Errorf("worker %s kernel unknown", ref.Name)
	}

	return nil
}

func validateWorkloadCluster(ctx context.Context, workload kube.Workload, workers []WorkerRef) error {
	if workload.Reader == nil || workload.Identity.SystemNamespaceUID == "" || len(workers) != 3 {
		return errors.New("three bound workers and workload identity are required")
	}

	var ns corev1.Namespace
	if err := workload.Reader.Get(ctx, client.ObjectKey{Name: "kube-system"}, &ns); err != nil {
		return err
	}

	if ns.UID != workload.Identity.SystemNamespaceUID {
		return errors.New("workload cluster identity changed")
	}

	return nil
}

func validateWorkerCapacity(ref WorkerRef, n *corev1.Node) error {
	ready := false

	for _, condition := range n.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			ready = true
		}
	}

	if !ready || n.Status.Capacity.Cpu().MilliValue() < 2000 || n.Status.Capacity.Memory().Value() < 4*1024*1024*1024 ||
		n.Status.Allocatable.Cpu().MilliValue() <= 0 ||
		n.Status.Allocatable.Memory().Value() <= 0 {
		return fmt.Errorf("worker %s is not eligible", ref.Name)
	}

	return nil
}
