package cpuplot

import (
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
)

func esc(s string) string { return html.EscapeString(s) }
func short(s string) string {
	r := []rune(s)
	if len(r) > 38 {
		return string(r[:17]) + "..." + string(r[len(r)-17:])
	}

	return s
}

func svg(title, note string, height int, body string) []byte {
	return []byte(
		fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1000" height="%d" viewBox="0 0 1000 %d" role="img"><title>%s</title><rect width="1000" height="%d" fill="white"/><text x="25" y="32" font-size="20">%s</text><text x="25" y="57" font-size="12">%s</text>%s</svg>`,
			height,
			height,
			esc(title),
			height,
			esc(title),
			esc(note),
			body,
		),
	)
}

func empty(title, note string) []byte {
	return svg(title, note, 150, `<text x="25" y="105">NOT MEASURED: no suitable observations</text>`)
}

type mean struct {
	n     int
	value float64
}

func (m *mean) add(v float64) { m.n++; m.value += (v - m.value) / float64(m.n) }
func heatmap(s Summary) []byte {
	title := "Policy and workload throughput"
	noteText := note(s)
	workloads, policies := map[string]bool{}, map[string]bool{}
	values := map[string]*mean{}

	for i := range s.Cells {
		c := &s.Cells[i]
		workloads[c.Workload] = true

		policies[c.Policy+" / "+c.Condition] = true
		if c.Throughput == nil {
			continue
		}

		key := c.Workload + "\x00" + c.Policy + " / " + c.Condition
		if values[key] == nil {
			values[key] = &mean{}
		}

		values[key].add(*c.Throughput)
	}

	return renderHeatmap(title, noteText, workloads, policies, values)
}

func renderHeatmap(title, noteText string, workloads, policies map[string]bool, values map[string]*mean) []byte {
	if len(values) == 0 {
		return empty(title, noteText)
	}

	ws, ps := keys(workloads), keys(policies)
	height := 150 + len(ps)*45
	width := 750 / float64(len(ws))
	maxima := map[string]float64{}

	for _, w := range ws {
		for _, p := range ps {
			if m := values[w+"\x00"+p]; m != nil {
				maxima[w] = math.Max(maxima[w], m.value)
			}
		}
	}

	var b strings.Builder
	b.WriteString(
		`<text x="25" y="80" font-size="11">Mean throughput; color scaled within each workload, not across workloads</text>`,
	)

	for i, w := range ws {
		fmt.Fprintf(
			&b,
			`<text x="%.2f" y="105" text-anchor="middle" font-size="11">%s</text>`,
			230+(float64(i)+.5)*width,
			esc(short(w)),
		)
	}

	for i, p := range ps {
		y := 120 + i*45
		fmt.Fprintf(
			&b,
			`<text x="220" y="%d" text-anchor="end" font-size="11"><title>%s</title>%s</text>`,
			y+25,
			esc(p),
			esc(short(p)),
		)

		for j, w := range ws {
			m := values[w+"\x00"+p]
			color, label := "#dddddd", "unavailable"

			if m != nil {
				level := 0
				if maxima[w] > 0 {
					level = int(math.Round(180 * (m.value / maxima[w])))
				}

				color = fmt.Sprintf("rgb(%d,%d,255)", 255-level, 255-level/2)
				label = fmt.Sprintf("%.3g", m.value)
			}

			x := 230 + float64(j)*width
			fmt.Fprintf(
				&b,
				`<rect x="%.2f" y="%d" width="%.2f" height="40" fill="%s" stroke="#555"/><text x="%.2f" y="%d" text-anchor="middle" font-size="11">%s</text>`,
				x,
				y,
				width-3,
				color,
				x+width/2,
				y+25,
				esc(label),
			)
		}
	}

	return svg(title, noteText, height, b.String())
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

func scale(v, lo, hi, start, size float64) float64 {
	if hi <= lo {
		return start + size/2
	}

	return start + ((v-lo)/(hi-lo))*size
}

func scatter(s Summary) []byte {
	title := "CPU usage versus quota"

	type point struct {
		label        string
		quota, usage float64
	}

	var points []point

	for i := range s.Cells {
		c := &s.Cells[i]
		if c.CPUUsage == nil || c.Params == nil {
			continue
		}

		q, ok := number(c.Params["cpu.max.quota"])
		if !ok || q <= 0 {
			continue
		}

		points = append(points, point{c.BlockID + " / " + c.CellID, q, *c.CPUUsage})
	}

	if len(points) == 0 {
		return empty(title, note(s))
	}

	minX, maxX, minY, maxY := points[0].quota, points[0].quota, points[0].usage, points[0].usage
	for _, p := range points {
		minX = math.Min(minX, p.quota)
		maxX = math.Max(maxX, p.quota)
		minY = math.Min(minY, p.usage)
		maxY = math.Max(maxY, p.usage)
	}

	var b strings.Builder
	b.WriteString(
		`<line x1="100" y1="430" x2="920" y2="430" stroke="black"/><line x1="100" y1="90" x2="100" y2="430" stroke="black"/><text x="500" y="475" text-anchor="middle">CPU quota (microseconds)</text><text x="25" y="260" transform="rotate(-90 25 260)" text-anchor="middle">CPU usage (seconds)</text>`,
	)
	fmt.Fprintf(
		&b,
		`<text x="120" y="80" font-size="11">%d cells without both values omitted</text>`,
		len(s.Cells)-len(points),
	)

	for _, p := range points {
		x := scale(p.quota, minX, maxX, 115, 780)
		y := 430 - scale(p.usage, minY, maxY, 15, 320)
		fmt.Fprintf(
			&b,
			`<circle cx="%.2f" cy="%.2f" r="5" fill="#287da1"><title>%s: quota %.3g us, CPU %.3g s</title></circle>`,
			x,
			y,
			esc(p.label),
			p.quota,
			p.usage,
		)
	}

	fmt.Fprintf(
		&b,
		`<text x="105" y="450" font-size="11">%.3g</text><text x="865" y="450" font-size="11">%.3g</text><text x="40" y="430" font-size="11">%.3g</text><text x="40" y="100" font-size="11">%.3g</text>`,
		minX,
		maxX,
		minY,
		maxY,
	)

	return svg(title, note(s), 500, b.String())
}

func throttling(s Summary) []byte {
	title := "Throttled periods and time"
	cells := s.Cells
	hasValues := false
	maxTime := 0.0

	for i := range s.Cells {
		c := &s.Cells[i]
		if c.ThrottleRatio != nil || c.ThrottleSeconds != nil {
			hasValues = true

			if c.ThrottleSeconds != nil {
				maxTime = math.Max(maxTime, *c.ThrottleSeconds)
			}
		}
	}

	if !hasValues {
		return empty(title, note(s))
	}

	if maxTime == 0 {
		maxTime = 1
	}

	height := 135 + len(cells)*48

	var b strings.Builder
	b.WriteString(
		`<text x="25" y="82" font-size="11">Blue: period fraction (0–1); orange: seconds (separate scale)</text>`,
	)

	for i := range cells {
		c := &cells[i]
		y := 110 + i*48
		label := c.BlockID + " / " + c.CellID
		fmt.Fprintf(&b, `<text x="25" y="%d" font-size="11"><title>%s</title>%s</text>`, y+15, esc(label), esc(short(label)))

		if c.ThrottleRatio == nil {
			fmt.Fprintf(&b, `<text x="380" y="%d" font-size="11">ratio unavailable</text>`, y+10)
		} else {
			fmt.Fprintf(&b, `<rect x="380" y="%d" width="%.2f" height="10" fill="#287da1"/><text x="790" y="%d" font-size="10">%.3f</text>`, y, 400**c.ThrottleRatio, y+10, *c.ThrottleRatio)
		}

		if c.ThrottleSeconds == nil {
			fmt.Fprintf(&b, `<text x="380" y="%d" font-size="11">time unavailable</text>`, y+27)
		} else {
			fmt.Fprintf(&b, `<rect x="380" y="%d" width="%.2f" height="10" fill="#ef8a32"/><text x="790" y="%d" font-size="10">%.3g s</text>`, y+17, 400*(*c.ThrottleSeconds/maxTime), y+27, *c.ThrottleSeconds)
		}
	}

	return svg(title, note(s), height, b.String())
}
