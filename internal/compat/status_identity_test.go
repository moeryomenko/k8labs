package compat

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestBoundReadinessRejectsAmbiguousIdentity(t *testing.T) {
	machine := func() unstructured.Unstructured {
		return unstructured.Unstructured{
			Object: map[string]any{
				metadataLabel: map[string]any{
					nameKey:   "machine-1",
					uidKey:    "machine-uid",
					labelsKey: map[string]any{"cluster.x-k8s.io/control-plane": ""},
				},
				specKey:       map[string]any{fieldClusterName: labLabel, providerIDKey: "hypervisor://lab/hm-1"},
				commandStatus: map[string]any{nodeRefKey: map[string]any{nameKey: "node-1"}},
			},
		}
	}
	node := func() *corev1.Node {
		return &corev1.Node{
			Name:            "node-1",
			UID:             types.UID("node-uid"),
			ResourceVersion: "1",
			Labels:          map[string]string{"node-role.kubernetes.io/control-plane": ""},
			Spec:            corev1.NodeSpec{ProviderID: "hypervisor://lab/hm-1"},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.NewTime(time.Now())},
				},
			},
		}
	}

	cases := []struct {
		name  string
		alter func(*unstructured.Unstructured, *corev1.Node)
		known bool
		ready int
	}{
		{"bound", func(*unstructured.Unstructured, *corev1.Node) {}, true, 1},
		{"foreign cluster", func(m *unstructured.Unstructured, n *corev1.Node) {
			_ = unstructured.SetNestedField(m.Object, "other", specKey, fieldClusterName)
		}, false, 0},
		{
			"foreign provider",
			func(m *unstructured.Unstructured, n *corev1.Node) { n.Spec.ProviderID = "hypervisor://lab/replaced" },
			false,
			0,
		},
		{"mismatched reference uid", func(m *unstructured.Unstructured, n *corev1.Node) {
			_ = unstructured.SetNestedField(m.Object, "other", commandStatus, nodeRefKey, uidKey)
		}, false, 0},
		{"missing control plane machine", func(m *unstructured.Unstructured, n *corev1.Node) { m.SetLabels(nil) }, false, 0},
		{"wrong node role", func(m *unstructured.Unstructured, n *corev1.Node) { n.Labels = nil }, false, 0},
		{"stale heartbeat", func(m *unstructured.Unstructured, n *corev1.Node) {
			n.Status.Conditions[0].LastHeartbeatTime = metav1.NewTime(time.Now().Add(-6 * time.Minute))
		}, false, 0},
		{"future heartbeat", func(m *unstructured.Unstructured, n *corev1.Node) {
			n.Status.Conditions[0].LastHeartbeatTime = metav1.NewTime(time.Now().Add(time.Minute))
		}, false, 0},
		{"missing heartbeat", func(m *unstructured.Unstructured, n *corev1.Node) {
			n.Status.Conditions[0].LastHeartbeatTime = metav1.Time{}
		}, false, 0},
		{"empty reference uid", func(m *unstructured.Unstructured, n *corev1.Node) {
			_ = unstructured.SetNestedField(m.Object, "", commandStatus, nodeRefKey, uidKey)
		}, false, 0},
		{"duplicate readiness", func(m *unstructured.Unstructured, n *corev1.Node) {
			n.Status.Conditions = append(n.Status.Conditions, n.Status.Conditions[0])
		}, false, 0},
		{"missing node uid", func(m *unstructured.Unstructured, n *corev1.Node) { n.UID = "" }, false, 0},
		{"unknown readiness", func(m *unstructured.Unstructured, n *corev1.Node) { n.Status.Conditions = nil }, false, 0},
		{"not ready", func(m *unstructured.Unstructured, n *corev1.Node) {
			n.Status.Conditions[0].Status = corev1.ConditionFalse
		}, true, 0},
		{
			"terminating",
			func(m *unstructured.Unstructured, n *corev1.Node) { v := metav1.Now(); n.DeletionTimestamp = &v },
			false,
			0,
		},
		{"missing reference", func(m *unstructured.Unstructured, n *corev1.Node) {
			unstructured.RemoveNestedField(m.Object, commandStatus, nodeRefKey)
		}, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, n := machine(), node()
			tc.alter(&m, n)

			got, known := matchingNodes(
				context.Background(),
				fake.NewSimpleClientset(n),
				[]unstructured.Unstructured{m},
				labLabel,
				1,
			)
			if got != tc.ready || known != tc.known {
				t.Fatalf("got %d %v", got, known)
			}
		})
	}

	m, n := machine(), node()
	if _, ok := matchingNodes(context.Background(), fake.NewSimpleClientset(n), []unstructured.Unstructured{m, m}, labLabel, 2); ok {
		t.Fatal("duplicate identities accepted")
	}
}

func TestEndpointRequiresExactHostAndPort(t *testing.T) {
	c := &unstructured.Unstructured{
		Object: map[string]any{
			specKey: map[string]any{"controlPlaneEndpoint": map[string]any{"host": "api.example", "port": int64(6443)}},
		},
	}
	for _, tc := range []struct {
		server string
		want   bool
	}{{"https://api.example:6443", true}, {"https://api.example:443", false}, {"https://other.example:6443", false}} {
		if got := endpointMatches(c, tc.server); got != tc.want {
			t.Errorf("%s: %v", tc.server, got)
		}
	}
}

func TestBoundReadinessRejectsNodeReplacementDuringObservation(t *testing.T) {
	m := unstructured.Unstructured{
		Object: map[string]any{
			metadataLabel: map[string]any{
				nameKey:   "m",
				uidKey:    "machine",
				labelsKey: map[string]any{"cluster.x-k8s.io/control-plane": ""},
			},
			specKey:       map[string]any{fieldClusterName: labLabel, providerIDKey: "hypervisor://lab/hm"},
			commandStatus: map[string]any{nodeRefKey: map[string]any{nameKey: "node"}},
		},
	}
	n := &corev1.Node{
		Name:            "node",
		UID:             "first",
		ResourceVersion: "1",
		Labels:          map[string]string{"node-role.kubernetes.io/control-plane": ""},
		Spec:            corev1.NodeSpec{ProviderID: "hypervisor://lab/hm"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.NewTime(time.Now())},
			},
		},
	}
	client := fake.NewSimpleClientset(n)
	calls := 0

	client.PrependReactor("get", "nodes", func(_ ktesting.Action) (bool, runtime.Object, error) {
		calls++

		replacement := n.DeepCopy()
		if calls > 1 {
			replacement.UID = "replacement"
			replacement.ResourceVersion = "2"
		}

		return true, replacement, nil
	})

	if _, known := matchingNodes(context.Background(), client, []unstructured.Unstructured{m}, labLabel, 1); known ||
		calls != 2 {
		t.Fatalf("replacement counted as ready or not observed: known=%v calls=%d", known, calls)
	}
}

func TestBoundReadinessRequiresOneControlPlaneAndExactWorkers(t *testing.T) {
	machine := func(name string, control bool) unstructured.Unstructured {
		labels := map[string]any{}
		if control {
			labels["cluster.x-k8s.io/control-plane"] = ""
		}

		return unstructured.Unstructured{
			Object: map[string]any{
				metadataLabel: map[string]any{nameKey: name, uidKey: "m-" + name, labelsKey: labels},
				specKey:       map[string]any{fieldClusterName: labLabel, providerIDKey: "hypervisor://lab/" + name},
				commandStatus: map[string]any{nodeRefKey: map[string]any{nameKey: name, uidKey: "n-" + name}},
			},
		}
	}

	node := func(name string, control bool) *corev1.Node {
		labels := map[string]string{}
		if control {
			labels["node-role.kubernetes.io/control-plane"] = ""
		}

		return &corev1.Node{
			Name:            name,
			UID:             types.UID("n-" + name),
			ResourceVersion: "1",
			Labels:          labels,
			Spec:            corev1.NodeSpec{ProviderID: "hypervisor://lab/" + name},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.Now()},
				},
			},
		}
	}
	for _, tc := range []struct {
		name       string
		cp, worker bool
		expected   int
		valid      bool
	}{{"one of each", true, false, 2, true}, {"two control planes", true, true, 2, false}, {"no control plane", false, false, 2, false}, {"missing worker", true, false, 3, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ms := []unstructured.Unstructured{machine("a", tc.cp), machine("b", tc.worker)}
			client := fake.NewSimpleClientset(node("a", tc.cp), node("b", tc.worker))

			ready, ok := matchingNodes(context.Background(), client, ms, labLabel, tc.expected)
			if ok != tc.valid || (ok && ready != 2) {
				t.Fatalf("ready=%d known=%v", ready, ok)
			}
		})
	}
}
