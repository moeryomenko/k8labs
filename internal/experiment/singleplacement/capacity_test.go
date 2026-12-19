package singleplacement

import (
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/preflight"
)

func TestSelectCPUExactFourSlots(t *testing.T) {
	slots := []preflight.SlotEvidence{
		{Worker: "a", CPUMillicores: 1900, MemoryBytes: 2 * 1024 * 1024 * 1024, PodSlots: 20},
		{Worker: "b", CPUMillicores: 1950, MemoryBytes: 2 * 1024 * 1024 * 1024, PodSlots: 20},
		{Worker: "c", CPUMillicores: 2000, MemoryBytes: 2 * 1024 * 1024 * 1024, PodSlots: 20},
	}

	request, err := SelectCPU(slots)
	if err != nil || request != 475 {
		t.Fatalf("request %d: %v", request, err)
	}

	slots[2].CPUMillicores = 2400
	if _, err = SelectCPU(slots); err == nil {
		t.Fatal("unequal capacity admitted")
	}

	slots[2].CPUMillicores = 2000

	slots[2].PodSlots = 3
	if _, err = SelectCPU(slots); err == nil {
		t.Fatal("pod limit admitted")
	}
}

func TestWorkerAffinityUsesOneNamePerAlternative(t *testing.T) {
	names := []string{"w1", "w2", "w3"}

	selector := workerAffinity(names).NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if len(selector.NodeSelectorTerms) != 3 {
		t.Fatal("expected three OR terms")
	}

	for i, term := range selector.NodeSelectorTerms {
		if len(term.MatchFields) != 1 || term.MatchFields[0].Key != "metadata.name" || len(term.MatchFields[0].Values) != 1 ||
			term.MatchFields[0].Values[0] != names[i] {
			t.Fatalf("invalid term %+v", term)
		}
	}
}
