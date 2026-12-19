package kube

import (
	"context"
	"errors"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

type NodeObservation struct {
	Name  string
	UID   types.UID
	Ready bool
}

// ObserveNodes reads directly through the explicitly bound workload reader.
// A missing UID is an unknown identity, not an eligible worker.
func ObserveNodes(ctx context.Context, w Workload) ([]NodeObservation, error) {
	if w.Reader == nil {
		return nil, errors.New("unbound workload client")
	}

	if err := verify(ctx, w.Reader, w.Identity); err != nil {
		return nil, err
	}

	var list corev1.NodeList
	if err := w.Reader.List(ctx, &list); err != nil {
		return nil, err
	}

	out := make([]NodeObservation, 0, len(list.Items))
	for i := range list.Items {
		node := &list.Items[i]
		if node.Name == "" || node.UID == "" {
			return nil, errors.New("unknown node identity")
		}

		ready := false

		for _, c := range node.Status.Conditions {
			if c.Type == corev1.NodeReady {
				ready = c.Status == corev1.ConditionTrue
				break
			}
		}

		out = append(out, NodeObservation{Name: node.Name, UID: node.UID, Ready: ready})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}
