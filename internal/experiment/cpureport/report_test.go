package cpureport

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReportCompletenessAndSafeEvidence(t *testing.T) {
	text, err := Render(ReportSummary{}, ReportOptions{})
	if err != nil || !strings.Contains(text, "NOT MEASURED") || !strings.Contains(text, "GATES.md") {
		t.Fatalf("empty: %s %v", text, err)
	}
	x := 1.1
	ns := 3000.0
	s := ReportSummary{Phase: "pilot", Cells: []ReportCell{{BlockID: "b1"}}, Contrasts: []ReportContrast{{Family: "f|[x](url)<script>", Workload: "cpu", Metric: "throughput", Decision: "pilot descriptive", Estimate: &x, Low: &x, High: &x, Paired: []string{"b1"}}}, Traces: []ReportTrace{{CellID: "x", Event: "runqueue_delay", Latency: &ns}}}
	o := ReportOptions{SummaryText: "<img src=x> [bad](url)", Environment: map[string]json.RawMessage{"host": json.RawMessage(`"machine"`)}, Figures: []string{"fig.svg"}}
	s.Cells[0].Workload, s.Cells[0].Policy, s.Cells[0].Condition = "cpu-bound", "fit", "solo"
	s.Cells[0].CPUUsage = &x
	s.Cells[0].Metrics = map[string]json.RawMessage{"bogo_ops_per_second": json.RawMessage(`12.5`)}
	text, err = Render(s, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"UNQUALIFIED", `f\|\[x\](url)&lt;script&gt;`, "&lt;img src=x&gt;", "1.100000", "0.003 / 0.003 ms", "## Environment", "## Figures", "## Limitations", "## CPU use and throttling", "## Application outcomes", "12.500000"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "<img") {
		t.Fatal("raw HTML rendered")
	}
	s.Contrasts[0].Decision = "improvement"
	if _, err := Render(s, o); err == nil {
		t.Fatal("pilot decision accepted")
	}
}
