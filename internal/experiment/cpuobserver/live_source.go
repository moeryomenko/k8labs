package cpuobserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"k8s.io/client-go/kubernetes"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type LiveTarget struct {
	UID     string `json:"uid"`
	Name    string `json:"name"`
	CellID  string `json:"cell_id"`
	BlockID int    `json:"block_id"`
}
type LiveInventory struct {
	RunID     string       `json:"run_id"`
	Namespace string       `json:"namespace"`
	Node      string       `json:"node"`
	Targets   []LiveTarget `json:"targets"`
}

// LiveSource reads a runner-supplied inventory on every request and verifies it
// against a fresh Kubernetes list. It does not prove continuity or admission.
func LiveSource(client kubernetes.Interface, root, inventoryPath, namespace, node, runID string) InventorySource {
	return func(ctx context.Context) (InventoryView, error) {
		var zero InventoryView
		if invalidLiveSourceConfig(client, root, inventoryPath, namespace, node, runID) {
			return zero, errors.New("explicit live source configuration required")
		}

		raw, err := evidencefile.ReadJSON(inventoryPath, 4<<20)
		if err != nil {
			return zero, err
		}

		var input LiveInventory

		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()

		if err := decoder.Decode(&input); err != nil {
			return zero, err
		}

		if invalidLiveInventoryScope(&input, namespace, node, runID) {
			return zero, errors.New("inventory scope mismatch or empty")
		}

		expected := make([]ExpectedPod, 0, len(input.Targets))
		identities := map[string]SnapshotIdentity{}

		for _, p := range input.Targets {
			if p.BlockID < 1 {
				return zero, errors.New("invalid block")
			}

			if _, exists := identities[p.UID]; exists {
				return zero, errors.New("duplicate UID")
			}

			expected = append(expected, ExpectedPod{UID: p.UID, Name: p.Name, RunID: runID, CellID: p.CellID})
			identities[p.UID] = SnapshotIdentity{RunID: runID, BlockID: p.BlockID, CellID: p.CellID, Node: node, PodUID: p.UID}
		}

		return KubernetesView(ctx, client, root, namespace, node, expected, identities)
	}
}

func invalidLiveSourceConfig(client kubernetes.Interface, root, inventoryPath, namespace, node, runID string) bool {
	return client == nil || root == "" || inventoryPath == "" || namespace == "" || node == "" || runID == ""
}

func invalidLiveInventoryScope(input *LiveInventory, namespace, node, runID string) bool {
	return input.RunID != runID || input.Namespace != namespace || input.Node != node || len(input.Targets) == 0 ||
		len(input.Targets) > 256
}
