package singleplacement

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	fakekube "k8s.io/client-go/kubernetes/fake"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/moeryomenko/k8labs/internal/experiment/fixture"
	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
	qual "github.com/moeryomenko/k8labs/internal/experiment/singleplacement"
	"github.com/moeryomenko/k8labs/internal/kube"
)

// Runs inside the real Ginkgo node, but all Kubernetes reads use fake clients.
// A nonexistent scheduler intentionally stops execution after successful preflight.
func exerciseFakePreflight(ctx context.Context) {
	_, hasDeadline := ctx.Deadline()
	Expect(hasDeadline).To(BeTrue())

	dir, err := os.MkdirTemp("", "qualification-fake-")
	Expect(err).NotTo(HaveOccurred())

	defer func() { _ = os.RemoveAll(dir) }()

	artifacts, leases := filepath.Join(dir, "artifacts"), filepath.Join(dir, "leases")
	Expect(os.Mkdir(artifacts, 0o700)).To(Succeed())
	Expect(os.Mkdir(leases, 0o700)).To(Succeed())

	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "k8labs-qualification-fake",
			UID:    "ns",
			Labels: map[string]string{fixture.RunLabel: "run", fixture.OwnerLabel: "owner"},
		},
	}
	system := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "cluster"}}
	cp := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "k8labs-single-control-plane",
			UID:    "cp",
			Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""},
		},
		Spec: corev1.NodeSpec{
			Taints: []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}},
		},
	}
	resources := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("2"),
		corev1.ResourceMemory: resource.MustParse("4Gi"),
		corev1.ResourcePods:   resource.MustParse("110"),
	}
	objects := make([]runtime.Object, 0, 7)
	objects = append(objects, namespace, system, cp)
	refs := make([]preflight.WorkerRef, 0, 3)

	for _, name := range []string{"k8labs-single-worker", "k8labs-single-worker2", "k8labs-single-worker3"} {
		uid := types.UID(name + "-uid")
		refs = append(refs, preflight.WorkerRef{Name: name, UID: uid})
		objects = append(
			objects,
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid},
				Status: corev1.NodeStatus{
					Capacity:    resources,
					Allocatable: resources,
					NodeInfo:    corev1.NodeSystemInfo{KernelVersion: "test", BootID: name + "-boot"},
					Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
				},
			},
		)
	}

	objects = append(
		objects,
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kube-scheduler",
				Namespace: "kube-system",
				UID:       "scheduler",
				Labels:    map[string]string{"component": "kube-scheduler"},
			},
			Spec: corev1.PodSpec{NodeName: cp.Name},
		},
	)
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	reader := crfake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()
	client := fakekube.NewClientset(objects...)
	session, err := qual.NewSession(
		qual.Settings{
			Client:          client,
			Workload:        kube.Workload{Reader: reader, Identity: kube.Identity{SystemNamespaceUID: "cluster"}},
			Workers:         refs,
			ControlPlane:    preflight.WorkerRef{Name: cp.Name, UID: cp.UID},
			Namespace:       namespace.Name,
			NamespaceUID:    namespace.UID,
			RunID:           "run",
			OwnerID:         "owner",
			Kubeconfig:      filepath.Join(dir, "absent-kubeconfig"),
			SchedulerBinary: filepath.Join(dir, "absent-scheduler"),
			Image:           qual.PauseImage,
			ArtifactDir:     artifacts,
			LeaseDir:        leases,
		},
	)
	Expect(err).NotTo(HaveOccurred())

	defer func() { _ = session.Close() }()

	_, err = session.Execute(ctx)
	Expect(err).To(HaveOccurred())
	data, err := os.ReadFile(filepath.Join(artifacts, "failure.json"))
	Expect(err).NotTo(HaveOccurred())

	var record struct {
		Stage string `json:"stage"`
	}
	Expect(json.Unmarshal(data, &record)).To(Succeed())
	Expect(record.Stage).To(Equal("scheduler-start"))

	for _, action := range client.Actions() {
		Expect(action.GetVerb()).To(Or(Equal("get"), Equal("list")))
	}
}

func TestRealGinkgoNodeReachesFakePreflight(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(self, "-test.run=^TestQualification$")

	cmd.Env = append(os.Environ(), "K8LABS_FAKE_GINKGO_PREFLIGHT=1")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fake Ginkgo preflight: %v\n%s", err, out)
	}
}
