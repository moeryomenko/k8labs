package kube

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type fakeDiscovery struct {
	list *metav1.APIResourceList
	err  error
}

func (f fakeDiscovery) ServerResourcesForGroupVersion(string) (*metav1.APIResourceList, error) {
	return f.list, f.err
}

func TestDiscoveryAndDeploymentReadiness(t *testing.T) {
	need := []RequiredResource{
		{
			Resource: schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "things"},
			Verbs:    []string{commandGet, "patch"},
		},
	}

	d := fakeDiscovery{
		list: &metav1.APIResourceList{APIResources: []metav1.APIResource{{Name: "things", Verbs: metav1.Verbs{commandGet}}}},
	}
	if ok, err := DiscoveryReady(d, need); err != nil || ok {
		t.Fatalf("missing verb: %v %v", ok, err)
	}

	d.list.APIResources[0].Verbs = append(d.list.APIResources[0].Verbs, "patch")
	if ok, err := DiscoveryReady(d, need); err != nil || !ok {
		t.Fatalf("ready: %v %v", ok, err)
	}

	d.err = errors.New("offline")
	if _, err := DiscoveryReady(d, need); err == nil {
		t.Fatal("discovery error ignored")
	}

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	replicas := int32(1)
	ns := &corev1.Namespace{Name: kubeSystemNamespace, UID: commandCluster}
	dep := &appsv1.Deployment{
		Name:       "provider",
		Namespace:  defaultLabel,
		UID:        "deployment",
		Generation: 2,
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
			Conditions:         []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
		},
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns, dep).Build()

	key := client.ObjectKeyFromObject(dep)
	if ready, err := DeploymentReady(context.Background(), reader, Identity{SystemNamespaceUID: commandCluster}, key); err != nil ||
		ready {
		t.Fatalf("stale readiness: %v %v", ready, err)
	}

	dep.Status.ObservedGeneration = 2

	reader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns, dep).Build()
	if ready, err := DeploymentReady(context.Background(), reader, Identity{SystemNamespaceUID: commandCluster}, key); err != nil ||
		!ready {
		t.Fatalf("ready: %v %v", ready, err)
	}

	if _, err := DeploymentReady(context.Background(), reader, Identity{SystemNamespaceUID: otherLabel}, key); err == nil {
		t.Fatal("wrong plane accepted")
	}
}
