// Package singleplacement contains the explicitly scoped qualification adapter.
// It is not registered with the normal experiment CLI.
package singleplacement

import (
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
)

const MemoryBytes int64 = 256 * 1024 * 1024

// SelectCPU requires each of three independently observed workers to admit
// exactly four 256-MiB pods and reject a fifth on CPU capacity alone.
func SelectCPU(slots []preflight.SlotEvidence) (int64, error) {
	if len(slots) != 3 {
		return 0, errors.New("exactly three workers required")
	}

	seen := make(map[string]bool)

	var smallest int64

	for _, slot := range slots {
		if invalidWorkerSlot(seen, slot) {
			return 0, fmt.Errorf("worker capacity insufficient: %s", slot.Worker)
		}

		seen[slot.Worker] = true
		if smallest == 0 || slot.CPUMillicores < smallest {
			smallest = slot.CPUMillicores
		}
	}

	request := smallest / 4
	for _, slot := range slots {
		if slot.CPUMillicores/request != 4 {
			return 0, fmt.Errorf("no common four-slot CPU request for %s", slot.Worker)
		}
	}

	return request, nil
}

func invalidWorkerSlot(seen map[string]bool, slot preflight.SlotEvidence) bool {
	return slot.Worker == "" || seen[slot.Worker] || slot.CPUMillicores < 4 || slot.MemoryBytes < 5*MemoryBytes ||
		slot.PodSlots < 5
}
