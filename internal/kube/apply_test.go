package kube

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestApplyRejectsSecretsBeforeIntent(t *testing.T) {
	secret := &unstructured.Unstructured{}
	secret.SetGroupVersionKind(schema.GroupVersionKind{Version: "v1", Kind: "Secret"})

	for _, obj := range []client.Object{&corev1.Secret{}, secret} {
		path := filepath.Join(t.TempDir(), "journal")

		req := ApplyRequest{Desired: obj, Journal: ownership.Store{Path: path}}
		if err := (Management{}).ApplyExisting(context.Background(), req); err == nil {
			t.Fatal("secret accepted")
		}

		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected intent: %v", err)
		}
	}
}
