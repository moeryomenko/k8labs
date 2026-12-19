package cpuobserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

const testUID = "12345678-1234-1234-1234-123456789abc"

func podFixture(t *testing.T) (string, corev1.Pod, ExpectedPod) {
	t.Helper()
	root := t.TempDir()
	id := strings.Repeat("a", 64)
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            valueWorkload,
			Namespace:       cpuLimitsLabel,
			UID:             types.UID(testUID),
			ResourceVersion: "7",
			Labels: map[string]string{
				"cpu-limits.k8labs.io/run-id":  valueRun1,
				"cpu-limits.k8labs.io/cell-id": firstCellID,
			},
		},
		Spec: corev1.PodSpec{NodeName: workerNameA, Containers: []corev1.Container{{Name: appLabel}}},
		Status: corev1.PodStatus{
			Phase:    corev1.PodRunning,
			QOSClass: corev1.PodQOSBurstable,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:        appLabel,
					Ready:       true,
					State:       corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					ContainerID: "cri-o://" + id,
				},
			},
		},
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}

	scope := filepath.Join(
		root,
		"kubepods.slice",
		"kubepods-burstable.slice",
		"kubepods-burstable-pod"+strings.ReplaceAll(testUID, "-", "_")+".slice",
		"crio-"+id+".scope",
		"container",
	)
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}

	return root, p, ExpectedPod{UID: testUID, Name: valueWorkload, RunID: valueRun1, CellID: firstCellID}
}

func clientFor(pods ...corev1.Pod) *fake.Clientset {
	client := fake.NewSimpleClientset()
	client.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: "5"}, Items: pods}, nil
	})

	return client
}

func TestKubernetesTargetsBindUIDAndContainer(t *testing.T) {
	root, p, want := podFixture(t)

	got, err := KubernetesTargets(
		context.Background(),
		clientFor(p),
		root,
		cpuLimitsLabel,
		workerNameA,
		[]ExpectedPod{want},
	)
	if err != nil {
		t.Fatal(err)
	}

	const expectedScope = "container_scope"
	if len(got) != 4 || got[0].UID != testUID || got[2].Container != appLabel || got[2].Level != expectedScope ||
		got[3].Level != "container_leaf" {
		t.Fatalf("unexpected targets: %+v", got)
	}
}

func TestKubernetesTargetsRejectsDrift(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*corev1.Pod)
	}{{"name", func(p *corev1.Pod) { p.Name = "replacement" }}, {"node", func(p *corev1.Pod) { p.Spec.NodeName = "worker-b" }}, {"cell", func(p *corev1.Pod) { p.Labels["cpu-limits.k8labs.io/cell-id"] = otherLabel }}, {"unready", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].Ready = false }}, {"runtime", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].ContainerID = "containerd://other" }}, {"unknown qos", func(p *corev1.Pod) { p.Status.QOSClass = "" }}, {"missing revision", func(p *corev1.Pod) { p.ResourceVersion = "" }}, {"deleted", func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now }}, {"missing readiness", func(p *corev1.Pod) { p.Status.Conditions = nil }}, {"ambiguous readiness", func(p *corev1.Pod) { p.Status.Conditions = append(p.Status.Conditions, p.Status.Conditions[0]) }}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, p, want := podFixture(t)
			tt.mutate(&p)

			if _, err := KubernetesTargets(context.Background(), clientFor(p), root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}); err == nil {
				t.Fatal("drift accepted")
			}
		})
	}

	root, p, want := podFixture(t)

	p.UID = types.UID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if _, err := KubernetesTargets(context.Background(), clientFor(p), root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}); err == nil {
		t.Fatal("replacement UID accepted")
	}
}

func TestKubernetesTargetsRejectsCanceledAndLinkedScope(t *testing.T) {
	root, p, want := podFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := KubernetesTargets(ctx, clientFor(p), root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}); err == nil {
		t.Fatal("canceled request accepted")
	}

	id := strings.Repeat("a", 64)
	base := filepath.Join(
		root,
		"kubepods.slice",
		"kubepods-burstable.slice",
		"kubepods-burstable-pod"+strings.ReplaceAll(testUID, "-", "_")+".slice",
	)
	scope := filepath.Join(base, "crio-"+id+".scope")

	renamed := filepath.Join(base, "other.scope")
	if err := os.Rename(scope, renamed); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(renamed, scope); err != nil {
		t.Fatal(err)
	}

	if _, err := KubernetesTargets(context.Background(), clientFor(p), root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}); err == nil {
		t.Fatal("linked scope accepted")
	}
}

func TestKubernetesTargetsRejectsPaginationRevisionChange(t *testing.T) {
	root, p, want := podFixture(t)
	client := fake.NewSimpleClientset()
	calls := 0

	client.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == 1 {
			return true, &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: "1", Continue: "next"}}, nil
		}

		return true, &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: "2"}, Items: []corev1.Pod{p}}, nil
	})

	if _, err := KubernetesTargets(context.Background(), client, root, cpuLimitsLabel, workerNameA, []ExpectedPod{want}); err == nil {
		t.Fatal("changed list revision accepted")
	}
}
