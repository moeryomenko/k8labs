package preflight

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/moeryomenko/k8labs/internal/kube"
)

func TestP07PreflightReadOnlyTwoWorkers(t *testing.T) {
	scheme := runtime.NewScheme()
	if e := corev1.AddToScheme(scheme); e != nil {
		t.Fatal(e)
	}

	ns := &corev1.Namespace{Name: "kube-system", UID: commandCluster}
	objects := make([]client.Object, 1, 4)
	objects[0] = ns
	refs := make([]WorkerRef, 0, 3)

	for _, name := range []string{"w1", "w2", "w3"} {
		uid := types.UID(name)
		refs = append(refs, WorkerRef{Name: name, UID: uid})
		objects = append(
			objects,
			&corev1.Node{
				Name: name,
				UID:  uid,
				Status: corev1.NodeStatus{
					NodeInfo: corev1.NodeSystemInfo{KernelVersion: "test-kernel"},
					Capacity: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
				},
			},
		)
	}

	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()

	workload := kube.Workload{Reader: reader, Identity: kube.Identity{SystemNamespaceUID: commandCluster}}
	if e := Preflight(context.Background(), workload, refs[:2]); e == nil {
		t.Fatal("two workers accepted")
	}

	if e := Preflight(context.Background(), workload, refs); e != nil {
		t.Fatal(e)
	}

	refs[0].UID = "other"
	if e := Preflight(context.Background(), workload, refs); e == nil {
		t.Fatal("stale UID accepted")
	}
}

func TestFreeSlotsAccountsForActivePods(t *testing.T) {
	scheme := runtime.NewScheme()
	if e := corev1.AddToScheme(scheme); e != nil {
		t.Fatal(e)
	}

	objects := make([]client.Object, 1, 5)
	objects[0] = &corev1.Namespace{Name: "kube-system", UID: commandCluster}

	refs := make([]WorkerRef, 0, 3)
	for _, name := range []string{"w1", "w2", "w3"} {
		refs = append(refs, WorkerRef{Name: name, UID: types.UID(name)})
		objects = append(
			objects,
			&corev1.Node{
				Name: name,
				UID:  types.UID(name),
				Status: corev1.NodeStatus{
					NodeInfo: corev1.NodeSystemInfo{KernelVersion: "same"},
					Capacity: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1800m"),
						corev1.ResourceMemory: resource.MustParse("3Gi"),
						corev1.ResourcePods:   resource.MustParse("110"),
					},
					Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
				},
			},
		)
	}

	objects = append(
		objects,
		&corev1.Pod{
			Name:      "active",
			Namespace: "default",
			Spec: corev1.PodSpec{
				NodeName: "w1",
				Containers: []corev1.Container{
					{
						Name: "main",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("256Mi"),
							},
						},
					},
				},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	workload := kube.Workload{Reader: reader, Identity: kube.Identity{SystemNamespaceUID: commandCluster}}

	slots, e := FreeSlots(context.Background(), workload, refs)
	if e != nil {
		t.Fatal(e)
	}

	if slots[0].ConservativeSlots != 2 || slots[1].ConservativeSlots != 3 || slots[0].PodSlots != 109 {
		t.Fatalf("unexpected slots: %+v", slots)
	}
}

func TestPodRequestsWithRestartableInit(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	req := func(cpu string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}}
	}
	pod := corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", Resources: req("500m")}},
			InitContainers: []corev1.Container{
				{Name: "sidecar", RestartPolicy: &always, Resources: req("100m")},
				{Name: "init", Resources: req("1000m")},
			},
			Overhead: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m")},
		},
	}

	cpu, _, e := podRequests(&pod)
	if e != nil || cpu != 1150 {
		t.Fatalf("cpu=%d err=%v", cpu, e)
	}
}
