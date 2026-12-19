package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestObserveNodesFreshIdentityAndReadiness(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	ns := &corev1.Namespace{Name: kubeSystemNamespace, UID: "c"}
	node := &corev1.Node{
		Name:   "worker",
		UID:    "n",
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns, node).Build()

	w, err := BindWorkload(context.Background(), c, c, Identity{SystemNamespaceUID: "c"})
	if err != nil {
		t.Fatal(err)
	}

	nodes, err := ObserveNodes(context.Background(), w)
	if err != nil || len(nodes) != 1 || !nodes[0].Ready || nodes[0].UID != "n" {
		t.Fatalf("nodes=%v err=%v", nodes, err)
	}

	w.Identity.SystemNamespaceUID = "changed"
	if _, err := ObserveNodes(context.Background(), w); err == nil {
		t.Fatal("wrong cluster accepted")
	}
}
