package fixture

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/moeryomenko/k8labs/internal/kube"
)

type recordingClient struct {
	client.Client
	deletes int
}

func (r *recordingClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	o := (&client.DeleteOptions{}).ApplyOptions(opts)
	if o.Preconditions == nil || o.Preconditions.UID == nil || o.Preconditions.ResourceVersion == nil ||
		*o.Preconditions.UID != obj.GetUID() ||
		*o.Preconditions.ResourceVersion != obj.GetResourceVersion() {
		return errors.New("missing UID or version precondition")
	}

	r.deletes++

	return r.Client.Delete(ctx, obj, opts...)
}

func TestPodCleanupRequiresExactNamespaceAndUID(t *testing.T) {
	scheme := runtime.NewScheme()
	if e := corev1.AddToScheme(scheme); e != nil {
		t.Fatal(e)
	}

	labels := map[string]string{RunLabel: "run-1", OwnerLabel: "owner-1"}
	system := &corev1.Namespace{Name: "kube-system", UID: "cluster"}
	ns := &corev1.Namespace{Name: runNamespace, UID: "namespace", Labels: labels}
	first := &corev1.Pod{Name: "a", Namespace: runNamespace, UID: fixtureUID, ResourceVersion: "1", Labels: labels}
	second := &corev1.Pod{Name: "b", Namespace: runNamespace, UID: "uid-b", ResourceVersion: "1", Labels: labels}
	foreign := &corev1.Pod{
		Name:            otherLabel,
		Namespace:       runNamespace,
		UID:             foreignLabel,
		ResourceVersion: "1",
		Labels:          map[string]string{RunLabel: otherLabel, OwnerLabel: otherLabel},
	}
	inner := fake.NewClientBuilder().WithScheme(scheme).WithObjects(system, ns, first, second, foreign).Build()
	recorder := &recordingClient{Client: inner}

	cleaner := PodCleaner{
		Workload:     kube.Workload{Client: recorder, Reader: inner, Identity: kube.Identity{SystemNamespaceUID: "cluster"}},
		Namespace:    runNamespace,
		NamespaceUID: "namespace",
		RunID:        "run-1",
		OwnerUID:     "owner-1",
	}
	if e := cleaner.Cleanup(context.Background(), []PodRef{{Name: "a", UID: fixtureUID}, {Name: "b", UID: "wrong"}}); e == nil {
		t.Fatal("replacement UID accepted")
	}

	if recorder.deletes != 0 {
		t.Fatal("deleted before checking all UIDs")
	}

	if e := cleaner.Cleanup(context.Background(), []PodRef{{Name: "a", UID: fixtureUID}, {Name: "b", UID: "uid-b"}}); e != nil {
		t.Fatal(e)
	}

	if recorder.deletes != 2 {
		t.Fatal("expected owned deletes")
	}

	var kept corev1.Pod
	if e := inner.Get(context.Background(), client.ObjectKey{Namespace: runNamespace, Name: otherLabel}, &kept); e != nil {
		t.Fatal("foreign pod removed", e)
	}

	cleaner.NamespaceUID = "changed"
	if e := cleaner.Cleanup(context.Background(), []PodRef{{Name: otherLabel, UID: foreignLabel}}); e == nil {
		t.Fatal("changed namespace accepted")
	}
}
