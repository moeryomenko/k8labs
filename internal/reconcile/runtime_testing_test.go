package reconcile

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	r "reconciler.io/runtime/reconcilers"
	rt "reconciler.io/runtime/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// R04: the live API contains a foreign owner even while cached state appears
// owned. Only a fresh API read can authorize an effect.
func TestR04RuntimeTestingLiveOwner(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cached := &corev1.ConfigMap{Name: fixtureLabel, Namespace: defaultLabel, Labels: map[string]string{"owner": "ours"}}
	live := cached.DeepCopy()
	live.Labels["owner"] = "foreign"
	tc := rt.SubReconcilerTestCase[*corev1.ConfigMap]{
		Resource:        &corev1.ConfigMap{Name: requestLabel, Namespace: defaultLabel},
		GivenObjects:    []client.Object{cached},
		APIGivenObjects: []client.Object{live},
		ShouldErr:       true,
	}
	tc.Run(
		t,
		scheme,
		func(t *testing.T, _ *rt.SubReconcilerTestCase[*corev1.ConfigMap], c r.Config) r.SubReconciler[*corev1.ConfigMap] {
			return &r.SyncReconciler[*corev1.ConfigMap]{
				Name: "owner-check",
				Sync: func(ctx context.Context, _ *corev1.ConfigMap) error {
					var obj corev1.ConfigMap
					if err := c.APIReader.Get(ctx, types.NamespacedName{Name: fixtureLabel, Namespace: defaultLabel}, &obj); err != nil {
						return err
					}

					if obj.Labels["owner"] != "ours" {
						return errors.New("foreign owner")
					}

					t.Error("unexpected write path")

					return nil
				},
			}
		},
	)
}

// R08: only the explicitly selected workload client receives a fixture write.
func TestR08RuntimeTestingSeparateClients(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	fixture := &corev1.ConfigMap{Name: fixtureLabel, Namespace: defaultLabel}
	workload := &rt.ExpectConfig{Scheme: scheme, ExpectCreates: []client.Object{fixture}}
	workloadConfig := workload.Config()
	tc := rt.SubReconcilerTestCase[*corev1.ConfigMap]{
		Resource: &corev1.ConfigMap{Name: requestLabel, Namespace: defaultLabel},
	}
	tc.Run(
		t,
		scheme,
		func(t *testing.T, _ *rt.SubReconcilerTestCase[*corev1.ConfigMap], _ r.Config) r.SubReconciler[*corev1.ConfigMap] {
			return &r.SyncReconciler[*corev1.ConfigMap]{
				Name: fixtureLabel,
				Sync: func(ctx context.Context, _ *corev1.ConfigMap) error {
					ctx = r.StashAdditionalConfigs(ctx, map[string]r.Config{"workload": workloadConfig})
					return r.RetrieveAdditionalConfigs(ctx)["workload"].Create(ctx, fixture.DeepCopy())
				},
			}
		},
	)
	workload.AssertExpectations(t)
}

func TestRuntimeTestingReactorFailure(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	tc := rt.SubReconcilerTestCase[*corev1.ConfigMap]{
		Resource:      &corev1.ConfigMap{Name: requestLabel, Namespace: defaultLabel},
		WithReactors:  []rt.ReactionFunc{rt.InduceFailure("create", "ConfigMap")},
		ExpectCreates: []client.Object{&corev1.ConfigMap{Name: "blocked", Namespace: defaultLabel}},
		ShouldErr:     true,
	}
	tc.Run(
		t,
		scheme,
		func(t *testing.T, _ *rt.SubReconcilerTestCase[*corev1.ConfigMap], c r.Config) r.SubReconciler[*corev1.ConfigMap] {
			return &r.SyncReconciler[*corev1.ConfigMap]{
				Name: "write",
				Sync: func(ctx context.Context, _ *corev1.ConfigMap) error {
					return c.Create(ctx, &corev1.ConfigMap{Name: "blocked", Namespace: defaultLabel})
				},
			}
		},
	)
}
