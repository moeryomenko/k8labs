package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestPlaneBindings(t *testing.T) {
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	mk := func(id types.UID) *corev1.Namespace {
		return &corev1.Namespace{Name: kubeSystemNamespace, UID: id}
	}
	a := fake.NewClientBuilder().WithScheme(s).WithObjects(mk("a")).Build()
	b := fake.NewClientBuilder().WithScheme(s).WithObjects(mk("b")).Build()

	ctx := context.Background()
	if _, err := BindManagement(ctx, a, a, Identity{SystemNamespaceUID: otherLabel}); err == nil {
		t.Fatal("wrong identity accepted")
	}

	m, err := BindManagement(ctx, a, a, Identity{SystemNamespaceUID: "a"})
	if err != nil {
		t.Fatal(err)
	}

	w, err := BindWorkload(ctx, b, b, Identity{SystemNamespaceUID: "b"})
	if err != nil {
		t.Fatal(err)
	}

	if err := Distinct(m, w); err != nil {
		t.Fatal(err)
	}

	w.Identity = m.Identity
	if err := Distinct(m, w); err == nil {
		t.Fatal("same plane accepted")
	}
}
