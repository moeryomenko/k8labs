package cpuplot

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

func latency(s Summary) []byte {
	title := "Raw latency sample distribution"
	groups := map[string][]float64{}
	maximumValue := 0.0

	for i := range s.Cells {
		c := &s.Cells[i]
		for _, v := range c.LatencySamples {
			groups[c.Workload] = append(groups[c.Workload], v)
			maximumValue = math.Max(maximumValue, v)
		}
	}

	if len(groups) == 0 {
		return empty(title, note(s))
	}

	if maximumValue == 0 {
		maximumValue = 1
	}

	var b strings.Builder
	b.WriteString(
		`<line x1="100" y1="430" x2="900" y2="430" stroke="black"/><line x1="100" y1="90" x2="100" y2="430" stroke="black"/><text x="500" y="475" text-anchor="middle">Latency (ms)</text><text x="25" y="260" transform="rotate(-90 25 260)" text-anchor="middle">Empirical fraction</text><text x="110" y="105" font-size="10">Cells without raw samples omitted</text>`,
	)

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}

	sort.Strings(names)

	colors := []string{"#287da1", "#e15759", "#59a14f", "#af7aa1"}

	for i, name := range names {
		values := groups[name]
		sort.Float64s(values)

		var pts strings.Builder
		for j, v := range values {
			fmt.Fprintf(&pts, "%.2f,%.2f ", 100+800*(v/maximumValue), 430-340*float64(j+1)/float64(len(values)))
		}

		fmt.Fprintf(
			&b,
			`<polyline fill="none" stroke="%s" stroke-width="2" points="%s"><title>%s</title></polyline><text x="%d" y="80" fill="%s" font-size="11">%s</text>`,
			colors[i%len(colors)],
			pts.String(),
			esc(name),
			120+i*180,
			colors[i%len(colors)],
			esc(short(name)),
		)
	}

	fmt.Fprintf(&b, `<text x="870" y="450" font-size="11">%.3g</text>`, maximumValue)

	return svg(title, note(s), 500, b.String())
}

func traces(s Summary) []Trace {
	if len(s.TraceRows) > 0 {
		return s.TraceRows
	}

	return s.Traces
}

func histogram(s Summary) []byte {
	title := "Run-queue delay histogram"

	var (
		values                 []uint64
		maximumValueValueValue uint64
	)

	for _, r := range traces(s) {
		if isRunqueueLatency(r) {
			values = append(values, *r.Latency)
			if *r.Latency > maximumValueValueValue {
				maximumValueValueValue = *r.Latency
			}
		}
	}

	if len(values) == 0 {
		return empty(title, note(s))
	}

	den := float64(maximumValueValueValue)
	if den == 0 {
		den = 1
	}

	var bins [10]int

	highest := 0

	for _, v := range values {
		i := int(float64(v) / den * 10)
		if i > 9 {
			i = 9
		}

		bins[i]++
		if bins[i] > highest {
			highest = bins[i]
		}
	}

	var b strings.Builder
	b.WriteString(
		`<text x="100" y="85" font-size="11">Bins across observed delays (nanoseconds); counts, not probability</text><line x1="100" y1="430" x2="900" y2="430" stroke="black"/>`,
	)

	for i, n := range bins {
		height := 300 * float64(n) / float64(highest)
		x := 110 + i*78
		fmt.Fprintf(
			&b,
			`<rect x="%d" y="%.2f" width="60" height="%.2f" fill="#59a14f"><title>%d events</title></rect><text x="%d" y="450" text-anchor="middle" font-size="10">%.3g</text>`,
			x,
			430-height,
			height,
			n,
			x+30,
			float64(maximumValueValueValue)*float64(i)/10,
		)
	}

	return svg(title, note(s), 500, b.String())
}

func isRunqueueLatency(r Trace) bool {
	return r.Event == "runqueue_delay" && r.Latency != nil
}

type timelineItem struct {
	key, event string
	ts         uint64
}

func timeline(s Summary) []byte {
	title := "Trace event timeline"
	rows, keysMap := collectTimelineItems(s)

	names := keys(keysMap)
	if len(names) == 0 {
		return empty(title, note(s))
	}

	if len(names) > 2 {
		names = names[:2]
	}

	selected := timelineSelector(names)
	minimum, maximum := timelineBounds(rows, selected)

	span := float64(maximum - minimum)
	if span == 0 {
		span = 1
	}

	var b strings.Builder
	b.WriteString(
		`<text x="25" y="80" font-size="11">Up to two identities shown. Blue: recorded event; red: throttle event. Relative nanosecond positions.</text>`,
	)

	for i, name := range names {
		renderTimelineIdentity(&b, name, i, rows, minimum, span)
	}

	return svg(title, note(s), 160+len(names)*110, b.String())
}

func collectTimelineItems(s Summary) (rows []timelineItem, keysMap map[string]bool) {
	keysMap = map[string]bool{}

	for _, r := range traces(s) {
		block := r.BlockID
		if block == "" {
			block = r.BlockIDAlt
		}

		if r.RunID == "" || block == "" || r.CellID == "" || r.Event == "" || r.Timestamp == nil {
			continue
		}

		key := r.RunID + " / " + block + " / " + r.CellID
		keysMap[key] = true
		rows = append(rows, timelineItem{key, r.Event, *r.Timestamp})
	}

	return rows, keysMap
}

func timelineSelector(names []string) map[string]bool {
	selected := map[string]bool{}
	for _, n := range names {
		selected[n] = true
	}

	return selected
}

func timelineBounds(rows []timelineItem, selected map[string]bool) (minimum, maximum uint64) {
	first := true

	for _, r := range rows {
		if !selected[r.key] {
			continue
		}

		if first || r.ts < minimum {
			minimum = r.ts
		}

		if first || r.ts > maximum {
			maximum = r.ts
		}

		first = false
	}

	return minimum, maximum
}

func renderTimelineIdentity(
	b *strings.Builder,
	name string,
	index int,
	rows []timelineItem,
	minimum uint64,
	span float64,
) {
	y := 150 + index*110
	fmt.Fprintf(b, `<text x="25" y="%d" font-size="11"><title>%s</title>%s</text>`, y, esc(name), esc(short(name)))

	for _, r := range rows {
		if r.key != name {
			continue
		}

		x := 380 + 500*float64(r.ts-minimum)/span

		color := "#287da1"
		if strings.Contains(strings.ToLower(r.event), "throttle") {
			color = "#d62728"
		}

		fmt.Fprintf(
			b,
			`<line x1="%.2f" y1="%d" x2="%.2f" y2="%d" stroke="%s" stroke-width="3"><title>%s at %d ns</title></line>`,
			x,
			y-25,
			x,
			y+25,
			color,
			esc(r.event),
			r.ts,
		)
	}
}

func parameterMap(s Summary) []byte {
	title := "Cgroup parameter map"

	type entry struct{ label, key, value string }

	var entries []entry

	for cellIndex := range s.Cells {
		c := &s.Cells[cellIndex]

		keys := make([]string, 0, len(c.Params))
		for k := range c.Params {
			if k != "synthetic" {
				keys = append(keys, k)
			}
		}

		sort.Strings(keys)

		for _, k := range keys {
			entries = append(entries, entry{c.BlockID + " / " + c.CellID, k, text(c.Params[k])})
		}
	}

	if len(entries) == 0 {
		return empty(title, note(s))
	}

	var b strings.Builder

	for i, e := range entries {
		y := 90 + i*24
		fmt.Fprintf(
			&b,
			`<text x="25" y="%d" font-family="monospace" font-size="11"><title>%s: %s = %s</title>%s: %s = %s</text>`,
			y,
			esc(e.label),
			esc(e.key),
			esc(e.value),
			esc(short(e.label)),
			esc(short(e.key)),
			esc(short(e.value)),
		)
	}

	return svg(title, note(s), 120+len(entries)*24, b.String())
}

func optional(title string, s Summary, rows []OptionalRow) []byte {
	hasValues := false
	maximumValueValue := 0.0

	for _, r := range rows {
		if r.Value != nil {
			hasValues = true
			maximumValueValue = math.Max(maximumValueValue, *r.Value)
		}
	}

	if !hasValues {
		return empty(title, note(s))
	}

	if maximumValueValue == 0 {
		maximumValueValue = 1
	}

	var b strings.Builder

	for i, r := range rows {
		label := r.Label
		if label == "" {
			label = r.Mode
		}

		if label == "" {
			label = r.Scheduler
		}

		if label == "" {
			label = fmt.Sprint(i + 1)
		}

		y := 90 + i*45
		if r.Value == nil {
			fmt.Fprintf(
				&b,
				`<text x="25" y="%d" font-size="11"><title>%s</title>%s</text><text x="350" y="%d" font-size="11">NOT MEASURED</text>`,
				y+15,
				esc(label),
				esc(short(label)),
				y+15,
			)

			continue
		}

		fmt.Fprintf(
			&b,
			`<text x="25" y="%d" font-size="11"><title>%s</title>%s</text><rect x="350" y="%d" width="%.2f" height="20" fill="#af7aa1"/><text x="870" y="%d" font-size="11">%.4g</text>`,
			y+15,
			esc(label),
			esc(short(label)),
			y,
			500*(*r.Value/maximumValueValue),
			y+15,
			*r.Value,
		)
	}

	return svg(title, note(s), 120+len(rows)*45, b.String())
}

// Figures renders deterministic descriptive figures. It does not qualify input.
func Figures(raw []byte) (map[string][]byte, error) {
	s, err := parse(raw)
	if err != nil {
		return nil, err
	}

	figures := map[string][]byte{
		"performance-heatmap.svg":  heatmap(s),
		"cpu-quota-scatter.svg":    scatter(s),
		"throttling-bars.svg":      throttling(s),
		"latency-cdf.svg":          latency(s),
		"runqueue-histogram.svg":   histogram(s),
		"timeline.svg":             timeline(s),
		"cgroup-parameter-map.svg": parameterMap(s),
	}
	if len(s.CgroupMode) > 0 {
		figures["cgroup-mode.svg"] = optional("Cgroup mode", s, s.CgroupMode)
	}

	if len(s.BaseSlice) > 0 {
		figures["base-slice.svg"] = optional("Base slice", s, s.BaseSlice)
	}

	if len(s.SchedExt) > 0 {
		figures["sched-ext-quota.svg"] = optional("sched_ext quota", s, s.SchedExt)
	}

	return figures, nil
}
