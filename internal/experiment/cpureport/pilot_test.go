package cpureport

import (
	"strings"
	"testing"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

func TestPilotReportTruthAndEscaping(t *testing.T) {
	p := Pilot{Status: statusUNQUALIFIED, Phase: modePilot}

	text, err := RenderPilot(p)
	if err != nil || !strings.Contains(text, "NOT MEASURED") {
		t.Fatalf("empty: %q %v", text, err)
	}

	p.Cells = []analysis.Cell{{BlockID: "b1", Phase: modePilot}}
	v := 1.1
	p.Contrasts = []analysis.Contrast{
		{
			Family:       "x|[link](https://bad)<script>",
			Workload:     "cpu",
			Metric:       "throughput",
			Decision:     "pilot descriptive",
			Estimate:     &v,
			CILow:        &v,
			CIHigh:       &v,
			PairedBlocks: []string{"b1"},
		},
	}

	text, err = RenderPilot(p)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{statusUNQUALIFIED, `x\|\[link\](https://bad)&lt;script&gt;`, "1.100000", "not confirmatory"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}

	p.Contrasts[0].Decision = "improvement"
	if _, err := RenderPilot(p); err == nil {
		t.Fatal("accepted confirmatory decision")
	}

	p.Contrasts = nil

	p.Admissible = true
	if _, err := RenderPilot(p); err == nil {
		t.Fatal("accepted admission claim")
	}
}
