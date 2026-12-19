// Package plot renders synthetic factorial summaries for offline inspection.
package plot

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"math"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
)

// FactorialSVG renders ratio estimates and paired-t intervals. It does not
// promote synthetic data to a confirmatory result.
func FactorialSVG(r analysis.FactorialResult) ([]byte, error) {
	if len(r.Verdicts) == 0 || len(r.Verdicts) > 1000 {
		return nil, errors.New("invalid plot size")
	}

	maxAbs := 0.05

	for verdictIndex := range r.Verdicts {
		v := &r.Verdicts[verdictIndex]
		if invalidRatioInterval(v) {
			return nil, errors.New("invalid ratio interval")
		}

		for _, x := range []float64{v.CILow, v.CIHigh} {
			if a := math.Abs(math.Log(x)); a > maxAbs {
				maxAbs = a
			}
		}
	}

	scale := func(x float64) float64 { return 700 + 200*math.Log(x)/maxAbs }
	height := 115 + len(r.Verdicts)*24

	var b bytes.Buffer
	fmt.Fprintf(
		&b,
		`<svg xmlns="http://www.w3.org/2000/svg" width="1040" height="%d" viewBox="0 0 1040 %d">`,
		height,
		height,
	)
	fmt.Fprintf(&b, `<defs><clipPath id="labels"><rect x="0" y="0" width="480" height="%d"/></clipPath></defs>`, height)
	b.WriteString(
		`<rect width="100%" height="100%" fill="white"/><text x="20" y="28" font-family="sans-serif" font-size="17">Synthetic paired ratios (95% paired-t intervals)</text><text x="20" y="49" font-family="sans-serif" font-size="12">Log scale; ratio 1 is the reference. No confirmatory verdict.</text>`,
	)

	tick := formatRatioTick
	for _, t := range []struct {
		x     int
		value float64
	}{{500, -maxAbs}, {700, 0}, {900, maxAbs}} {
		fmt.Fprintf(
			&b,
			`<text x="%d" y="71" text-anchor="middle" font-family="sans-serif" font-size="10">%s</text>`,
			t.x,
			html.EscapeString(tick(t.value)),
		)
	}

	fmt.Fprintf(
		&b,
		`<text x="1020" y="71" text-anchor="end" font-family="sans-serif" font-size="10">ratio</text><line x1="700" y1="78" x2="700" y2="%d" stroke="#888"/>`,
		height-20,
	)

	for i := range r.Verdicts {
		v := &r.Verdicts[i]
		y := 95 + i*24

		policy := v.Policy
		if policy == "" {
			policy = "interaction"
		}

		label := html.EscapeString(v.Workload + " / " + v.Scheduler + " / " + policy + " / " + v.Contrast + " / " + v.Metric)
		fmt.Fprintf(
			&b,
			`<g><title>%s</title><text x="20" y="%d" clip-path="url(#labels)" font-family="sans-serif" font-size="10">%s</text><line x1="%.2f" y1="%d" x2="%.2f" y2="%d" stroke="#3267a8" stroke-width="2"/><circle cx="%.2f" cy="%d" r="3" fill="#173f70"/><text x="1020" y="%d" text-anchor="end" font-family="sans-serif" font-size="10">%.3g</text></g>`,
			label,
			y+4,
			label,
			scale(v.CILow),
			y,
			scale(v.CIHigh),
			y,
			scale(v.Ratio),
			y,
			y+4,
			v.Ratio,
		)
	}

	b.WriteString(`</svg>`)

	return b.Bytes(), nil
}

func formatRatioTick(logValue float64) string {
	v := math.Exp(logValue)
	if math.IsInf(v, 0) || v == 0 {
		return fmt.Sprintf("exp(%.2f)", logValue)
	}

	return fmt.Sprintf("%.3g", v)
}

func invalidRatioInterval(v *analysis.FactorialVerdict) bool {
	return !positiveFinite(v.Ratio) || !positiveFinite(v.CILow) || !positiveFinite(v.CIHigh) || v.CILow > v.Ratio ||
		v.Ratio > v.CIHigh
}

func positiveFinite(v float64) bool {
	return v > 0 && !math.IsInf(v, 0)
}
