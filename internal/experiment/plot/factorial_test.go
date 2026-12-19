package plot

import (
	"bytes"
	"encoding/xml"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
)

func TestSyntheticPlotEscapesLabelsAndRejectsBadIntervals(t *testing.T) {
	r := analysis.FactorialResult{
		Verdicts: []analysis.FactorialVerdict{
			{
				Workload:  "<test>",
				Scheduler: "arm",
				Contrast:  "performance",
				Policy:    "unlimited",
				Ratio:     1,
				CILow:     .9,
				CIHigh:    1.1,
			},
		},
	}

	b, e := FactorialSVG(r)
	if e != nil || !bytes.Contains(b, []byte("&lt;test&gt;")) || !bytes.Contains(b, []byte("Synthetic paired ratios")) {
		t.Fatal("invalid SVG", e)
	}

	if !bytes.Contains(b, []byte("unlimited")) || !bytes.Contains(b, []byte(">1</text>")) {
		t.Fatal("policy or numeric reference missing")
	}

	var parsed struct{ XMLName xml.Name }
	if err := xml.Unmarshal(b, &parsed); err != nil || parsed.XMLName.Local != "svg" {
		t.Fatalf("invalid SVG XML: %v", err)
	}

	r.Verdicts[0].CILow = 0
	if _, e = FactorialSVG(r); e == nil {
		t.Fatal("zero interval accepted")
	}
}
