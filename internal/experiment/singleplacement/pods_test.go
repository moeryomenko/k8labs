package singleplacement

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/moeryomenko/k8labs/internal/experiment/fixture"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestCancellationCleansOnlyAttemptedPod(t *testing.T) {
	labels := map[string]string{fixture.RunLabel: valueRun, fixture.OwnerLabel: fieldOwner}
	expected := map[string]types.UID{controlLabel: "cp-uid", "w1": "uid-1", "w2": "uid-2", "w3": "uid-3"}
	objects := make([]runtime.Object, 1, 1+len(expected))
	objects[0] = &corev1.Namespace{Name: valueQualification, UID: namespaceUID, Labels: labels}
	boots := map[string]string{}

	for name, uid := range expected {
		node := &corev1.Node{
			Name: name,
			UID:  uid,
			Status: corev1.NodeStatus{
				NodeInfo:   corev1.NodeSystemInfo{BootID: bootLabel},
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		}
		if name == controlLabel {
			node.Labels = map[string]string{controlPlaneLabel: ""}
			node.Spec.Taints = []corev1.Taint{{Key: controlPlaneLabel, Effect: corev1.TaintEffectNoSchedule}}
		} else {
			boots[name] = bootLabel
		}

		objects = append(objects, node)
	}

	client := fake.NewClientset(objects...)
	leaseDir := t.TempDir()
	scopes := []ownership.Scope{{Level: ownership.Cluster, Name: "test-cluster"}}

	release, err := ownership.Acquire(context.Background(), leaseDir, scopes)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())

	client.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.PodList{ResourceVersion: "1"}, nil
	})
	client.PrependReactor("create", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		pod := action.(ktesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		pod.UID = "created-uid"

		pod.ResourceVersion = "1"
		if err := client.Tracker().Create(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, pod, valueQualification); err != nil {
			return true, nil, err
		}

		cancel()

		return true, pod, nil
	})

	var deletes int

	client.PrependReactor("delete", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		check, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer stop()

		if unlock, e := ownership.Acquire(check, leaseDir, scopes); e == nil {
			unlock()
			t.Error("run lease was not held during cleanup")
		}

		opts := action.(ktesting.DeleteAction).GetDeleteOptions()
		if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != "created-uid" ||
			opts.Preconditions.ResourceVersion == nil ||
			*opts.Preconditions.ResourceVersion != "1" {
			t.Error("delete missing UID/resourceVersion preconditions")
		}

		deletes++

		return false, nil, nil
	})

	dir := t.TempDir()
	run := podRun{
		Pods:          client.CoreV1().Pods(valueQualification),
		Namespaces:    client.CoreV1().Namespaces(),
		Nodes:         client.CoreV1().Nodes(),
		Namespace:     valueQualification,
		NamespaceUID:  namespaceUID,
		RunID:         valueRun,
		OwnerID:       fieldOwner,
		Scheduler:     LeastScheduler,
		Image:         PauseImage,
		Workers:       []string{"w1", "w2", "w3"},
		ExpectedNodes: expected,
		WorkerBootIDs: boots,
		ControlPlane:  controlLabel,
		CPUMillicores: 400,
		Directory:     dir,
	}

	_, err = run.runPods(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}

	if deletes != 1 {
		t.Fatalf("cleanup deletions %d", deletes)
	}

	if _, err = client.CoreV1().Pods(valueQualification).Get(context.Background(), "placement-01", metav1.GetOptions{}); err == nil {
		t.Fatal("pod left behind")
	}

	raw, err := os.ReadFile(filepath.Join(dir, "pods-journal.json"))
	if err != nil {
		t.Fatal(err)
	}

	var journal podJournal
	if err = json.Unmarshal(raw, &journal); err != nil || !journal.CleanupVerified || len(journal.Names) != 1 {
		t.Fatalf("cleanup not recorded: %+v %v", journal, err)
	}
}

func TestCleanupRefusesUnknownOrReplacedUID(t *testing.T) {
	labels := map[string]string{fixture.RunLabel: valueRun, fixture.OwnerLabel: fieldOwner}
	client := fake.NewClientset(
		&corev1.Namespace{Name: valueQualification, UID: namespaceUID, Labels: labels},
		&corev1.Pod{Name: "p", Namespace: valueQualification, UID: "replacement", ResourceVersion: "2", Labels: labels},
	)
	run := podRun{
		Pods:         client.CoreV1().Pods(valueQualification),
		Namespaces:   client.CoreV1().Namespaces(),
		Namespace:    valueQualification,
		NamespaceUID: namespaceUID,
		RunID:        valueRun,
		OwnerID:      fieldOwner,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	for _, uid := range []types.UID{"", "original"} {
		if err := run.cleanupPods(ctx, &podJournal{Names: []string{"p"}, Created: map[string]types.UID{"p": uid}}); err == nil {
			t.Fatal("unknown or replaced UID accepted")
		}
	}

	for _, action := range client.Actions() {
		if action.GetVerb() == "delete" {
			t.Fatal("unexpected delete")
		}
	}
}

func TestCleanupDoesNotTreatMissingUnacknowledgedCreateAsClean(t *testing.T) {
	labels := map[string]string{fixture.RunLabel: valueRun, fixture.OwnerLabel: fieldOwner}
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: valueQualification, UID: namespaceUID, Labels: labels}},
	)
	run := podRun{
		Pods:         client.CoreV1().Pods(valueQualification),
		Namespaces:   client.CoreV1().Namespaces(),
		Namespace:    valueQualification,
		NamespaceUID: namespaceUID,
		RunID:        valueRun,
		OwnerID:      fieldOwner,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := run.cleanupPods(ctx, &podJournal{Names: []string{"p"}, Created: map[string]types.UID{}}); err == nil {
		t.Fatal("unacknowledged create was marked clean")
	}

	for _, action := range client.Actions() {
		if action.GetVerb() == "delete" {
			t.Fatal("unexpected delete")
		}
	}
}

func TestUnacknowledgedCreateLeavesCleanupJournalUnverified(t *testing.T) {
	labels := map[string]string{fixture.RunLabel: valueRun, fixture.OwnerLabel: fieldOwner}
	identities := map[string]types.UID{controlLabel: "cp", "w1": "1", "w2": "2", "w3": "3"}
	objects := make([]runtime.Object, 1, 1+len(identities))
	objects[0] = &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: valueQualification, UID: namespaceUID, Labels: labels},
	}
	boots := map[string]string{}

	for name, uid := range identities {
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid},
			Status: corev1.NodeStatus{
				NodeInfo:   corev1.NodeSystemInfo{BootID: bootLabel},
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		}
		if name == controlLabel {
			node.Labels = map[string]string{controlPlaneLabel: ""}
			node.Spec.Taints = []corev1.Taint{{Key: controlPlaneLabel, Effect: corev1.TaintEffectNoSchedule}}
		} else {
			boots[name] = bootLabel
		}

		objects = append(objects, node)
	}

	client := fake.NewClientset(objects...)
	client.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: "1"}}, nil
	})
	client.PrependReactor(
		"create",
		"pods",
		func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, context.DeadlineExceeded },
	)

	dir := t.TempDir()
	run := podRun{
		Pods:          client.CoreV1().Pods(valueQualification),
		Namespaces:    client.CoreV1().Namespaces(),
		Nodes:         client.CoreV1().Nodes(),
		Namespace:     valueQualification,
		NamespaceUID:  namespaceUID,
		RunID:         valueRun,
		OwnerID:       fieldOwner,
		Scheduler:     LeastScheduler,
		Image:         PauseImage,
		Workers:       []string{"w1", "w2", "w3"},
		ExpectedNodes: identities,
		WorkerBootIDs: boots,
		ControlPlane:  controlLabel,
		CPUMillicores: 400,
		Directory:     dir,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := run.runPods(ctx); err == nil {
		t.Fatal("uncertain create accepted")
	}

	raw, err := os.ReadFile(filepath.Join(dir, "pods-journal.json"))
	if err != nil {
		t.Fatal(err)
	}

	var journal podJournal
	if err = json.Unmarshal(raw, &journal); err != nil || journal.CleanupVerified || len(journal.Names) != 1 ||
		journal.Created[journal.Names[0]] != "" {
		t.Fatalf("uncertainty not retained: %+v %v", journal, err)
	}
}

func TestReadyRequiresExpectedImageAndCondition(t *testing.T) {
	p := corev1.Pod{
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Image: PauseImage}}},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Ready: true, ImageID: "containerd://" + pauseID}},
		},
	}
	if !verifiedReady(p, PauseImage) {
		t.Fatal("valid ready pod rejected")
	}

	p.Status.ContainerStatuses[0].ImageID = "sha256:foreign"
	if verifiedReady(p, PauseImage) {
		t.Fatal("wrong image accepted")
	}
}

func TestCleanupPendingFirstAndRetryConflictWithSameUID(t *testing.T) {
	labels := map[string]string{fixture.RunLabel: valueRun, fixture.OwnerLabel: fieldOwner}
	client := fake.NewClientset(
		&corev1.Namespace{Name: valueQualification, UID: namespaceUID, Labels: labels},
		&corev1.Pod{
			Name:            statusBound,
			Namespace:       valueQualification,
			UID:             "uid-bound",
			ResourceVersion: "1",
			Labels:          labels,
			Spec:            corev1.PodSpec{NodeName: "worker"},
		},
		&corev1.Pod{
			Name:            valuePending,
			Namespace:       valueQualification,
			UID:             "uid-pending",
			ResourceVersion: "2",
			Labels:          labels,
		},
	)

	var names []string

	client.PrependReactor("delete", "pods", func(action ktesting.Action) (bool, runtime.Object, error) {
		name := action.(ktesting.DeleteAction).GetName()

		names = append(names, name)
		if len(names) == 1 {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, name, errors.New("status changed"))
		}

		return false, nil, nil
	})
	run := podRun{
		Pods:         client.CoreV1().Pods(valueQualification),
		Namespaces:   client.CoreV1().Namespaces(),
		Namespace:    valueQualification,
		NamespaceUID: namespaceUID,
		RunID:        valueRun,
		OwnerID:      fieldOwner,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := run.cleanupPods(ctx, &podJournal{Names: []string{statusBound, valuePending}, Created: map[string]types.UID{statusBound: "uid-bound", valuePending: "uid-pending"}}); err != nil {
		t.Fatal(err)
	}

	if len(names) != 3 || names[0] != valuePending || names[1] != valuePending || names[2] != statusBound {
		t.Fatalf("delete order %v", names)
	}
}
