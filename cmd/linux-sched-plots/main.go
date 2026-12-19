// linux-sched-plots renders offline study observations as SVG.
package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

var (
	safe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	hist = regexp.MustCompile(`^\s*([^:]+?)\s*:\s*(\d+)(?:\s|$)`)
)

type bucket struct {
	name  string
	count float64
}

func histogram(text string) ([]bucket, error) {
	out := []bucket{}
	for _, line := range strings.Split(text, "\n") {
		m := hist.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v, err := strconv.ParseFloat(m[2], 64)
		if err != nil || math.IsInf(v, 0) {
			return nil, fmt.Errorf("invalid histogram")
		}
		out = append(out, bucket{strings.TrimSpace(m[1]), v})
	}
	return out, nil
}

func svg(title, subtitle, ylabel string, categories []string, series map[string][]float64) ([]byte, error) {
	arms, top, armsErr := validatePlotSeries(categories, series)
	if armsErr != nil {
		return nil, armsErr
	}
	if top == 0 {
		top = 1
	}
	sort.Strings(arms)
	colors := []string{"#1f77b4", "#d62728", "#2ca02c", "#9467bd", "#ff7f0e", "#17becf"}
	var b bytes.Buffer
	fmt.Fprintf(
		&b,
		`<svg xmlns="http://www.w3.org/2000/svg" width="960" height="540" viewBox="0 0 960 540"><rect width="960" height="540" fill="#fff"/><text x="90" y="34">%s</text><text x="90" y="58">%s</text><text x="24" y="250">%s</text>`,
		html.EscapeString(title),
		html.EscapeString(subtitle),
		html.EscapeString(ylabel),
	)
	fmt.Fprint(
		&b,
		`<line x1="90" y1="90" x2="90" y2="420" stroke="#333"/><line x1="90" y1="420" x2="930" y2="420" stroke="#333"/>`,
	)
	for i := 0; i <= 5; i++ {
		frac := float64(i) / 5
		y := 420 - frac*330
		fmt.Fprintf(
			&b,
			`<line x1="90" y1="%.1f" x2="930" y2="%.1f" stroke="#e5e5e5"/><text x="82" y="%.1f" text-anchor="end">%.3g</text>`,
			y,
			y,
			y+4,
			frac*top,
		)
	}
	width := 840 / float64(len(categories))
	bar := math.Max(1, width*.8/float64(len(arms))-2)
	for i, category := range categories {
		for j, arm := range arms {
			v := series[arm][i]
			h := v / top * 330
			x := 90 + float64(i)*width + width*.1 + float64(j)*(bar+2)
			fmt.Fprintf(
				&b,
				`<rect x="%.2f" y="%.2f" width="%.2f" height="%.2f" fill="%s"/>`,
				x,
				420-h,
				bar,
				h,
				colors[j%len(colors)],
			)
		}
		fmt.Fprintf(
			&b,
			`<text x="%.2f" y="440" text-anchor="middle">%s</text>`,
			90+(float64(i)+.5)*width,
			html.EscapeString(category),
		)
	}
	for i, arm := range arms {
		fmt.Fprintf(&b, `<text x="%d" y="510" fill="%s">%s</text>`, 90+i*130, colors[i%len(colors)], html.EscapeString(arm))
	}
	b.WriteString("</svg>\n")
	return b.Bytes(), nil
}

func validatePlotSeries(
	categories []string,
	series map[string][]float64,
) (seriesNames []string, maximum float64, resultErr error) {
	if len(categories) == 0 || len(series) == 0 {
		return nil, 0, fmt.Errorf("empty plot")
	}
	arms := make([]string, 0, len(series))
	top := 0.0
	for arm, values := range series {
		if len(values) != len(categories) {
			return nil, 0, fmt.Errorf("histogram bucket mismatch")
		}
		arms = append(arms, arm)
		for _, v := range values {
			if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, 0, fmt.Errorf("invalid plot value")
			}
			if v > top {
				top = v
			}
		}
	}
	return arms, top, nil
}

type row struct {
	block                            int
	arm, workload, metric, direction string
	value                            float64
}

func readRows(data []byte) ([]row, error) {
	r := csv.NewReader(bytes.NewReader(data))
	head, err := r.Read()
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for i, k := range head {
		if _, ok := idx[k]; ok {
			return nil, fmt.Errorf("duplicate column")
		}
		idx[k] = i
	}
	for _, k := range []string{"block_id", "scheduler", "workload", "metric", "value"} {
		if _, ok := idx[k]; !ok {
			return nil, fmt.Errorf("missing column %s", k)
		}
	}
	rows := []row{}
	seen := map[string]bool{}
	for {
		a, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		get := func(k string) string {
			if i, ok := idx[k]; ok {
				return a[i]
			}
			return ""
		}
		arm, workload, metric := get("scheduler"), get("workload"), get("metric")
		block, e := strconv.Atoi(get("block_id"))
		value, err := strconv.ParseFloat(get("value"), 64)
		if e != nil || block < 1 || err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 ||
			!safe.MatchString(arm) ||
			!safe.MatchString(workload) ||
			!safe.MatchString(metric) {
			return nil, fmt.Errorf("invalid plot row")
		}
		id := fmt.Sprintf("%s/%s/%s/%d", workload, metric, arm, block)
		if seen[id] {
			return nil, fmt.Errorf("duplicate plot row")
		}
		seen[id] = true
		rows = append(rows, row{block, arm, workload, metric, get("direction"), value})
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("empty blocks CSV")
	}
	return rows, nil
}

func publish(dir, name string, data []byte) error {
	if !safe.MatchString(name) {
		return fmt.Errorf("invalid plot filename")
	}
	return evidencefile.Publish(filepath.Join(dir, name), data, "")
}

func primary(rows []row, out string) ([]string, error) {
	type group struct{ workload, metric string }
	groups := map[group][]row{}
	for _, r := range rows {
		k := group{r.workload, r.metric}
		groups[k] = append(groups[k], r)
	}
	keys := make([]group, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].workload == keys[j].workload {
			return keys[i].metric < keys[j].metric
		}
		return keys[i].workload < keys[j].workload
	})
	written := []string{}
	for _, k := range keys {
		arms := map[string]bool{}
		blocks := map[int]map[string]float64{}
		for _, r := range groups[k] {
			arms[r.arm] = true
			if blocks[r.block] == nil {
				blocks[r.block] = map[string]float64{}
			}
			blocks[r.block][r.arm] = r.value
		}
		ids := []int{}
		for id, values := range blocks {
			if len(values) == len(arms) {
				ids = append(ids, id)
			}
		}
		sort.Ints(ids)
		if len(ids) == 0 {
			continue
		}
		cats := make([]string, 0, len(ids))
		series := map[string][]float64{}
		for _, id := range ids {
			cats = append(cats, fmt.Sprintf("block %d", id))
			for arm := range arms {
				series[arm] = append(series[arm], blocks[id][arm])
			}
		}
		img, err := svg(k.workload+": "+k.metric, "per paired block; only blocks with every arm", k.metric, cats, series)
		if err != nil {
			return nil, err
		}
		name := "primary-" + k.workload + "-" + k.metric + ".svg"
		if err := publish(out, name, img); err != nil {
			return nil, err
		}
		written = append(written, filepath.Join(out, name))
	}
	return written, nil
}

func runq(root, out string) ([]string, error) {
	scenarios, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	written := []string{}
	for _, sc := range scenarios {
		if !sc.IsDir() || !safe.MatchString(sc.Name()) {
			continue
		}
		blocks, err := os.ReadDir(filepath.Join(root, sc.Name()))
		if err != nil {
			return nil, err
		}
		for _, block := range blocks {
			if !block.IsDir() || !strings.HasPrefix(block.Name(), "block-") || !safe.MatchString(block.Name()) {
				continue
			}
			dir := filepath.Join(root, sc.Name(), block.Name())
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, queue := range []string{"runqlat", "runqlen"} {
				series := map[string][]float64{}
				var cats []string
				load := func(arm, path string) error {
					raw, err := evidencefile.Read(path, 16<<20)
					if os.IsNotExist(err) {
						return nil
					}
					if err != nil {
						return err
					}
					b, err := histogram(string(raw))
					if err != nil {
						return err
					}
					if len(b) == 0 {
						return nil
					}
					if cats == nil {
						for _, v := range b {
							cats = append(cats, v.name)
						}
					} else {
						if len(cats) != len(b) {
							return fmt.Errorf("histogram bucket mismatch")
						}
						for i, v := range b {
							if cats[i] != v.name {
								return fmt.Errorf("histogram bucket mismatch")
							}
						}
					}
					for _, v := range b {
						series[arm] = append(series[arm], v.count)
					}
					return nil
				}
				for _, e := range entries {
					if e.IsDir() && strings.HasPrefix(e.Name(), "observer-") {
						if err := load(strings.TrimPrefix(e.Name(), "observer-"), filepath.Join(dir, e.Name(), queue+".txt")); err != nil {
							return nil, err
						}
					}
				}
				if len(series) == 0 {
					if err := load("(arm not recorded)", filepath.Join(dir, queue+".txt")); err != nil {
						return nil, err
					}
				}
				if len(series) == 0 {
					continue
				}
				img, err := svg(sc.Name()+": "+queue, block.Name()+", counts per bucket, per scheduler arm", "events", cats, series)
				if err != nil {
					return nil, err
				}
				name := queue + "-" + sc.Name() + "-" + block.Name() + ".svg"
				if err := publish(out, name, img); err != nil {
					return nil, err
				}
				written = append(written, filepath.Join(out, name))
			}
		}
	}
	return written, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-plots", flag.ContinueOnError)
	root := f.String("data-root", "", "")
	output := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *root == "" || *output == "" || f.NArg() != 0 {
		return fmt.Errorf("data-root and output-dir required")
	}
	return renderPlots(out, *root, *output)
}

func renderPlots(out io.Writer, root, output string) error {
	raw, err := evidencefile.Read(filepath.Join(root, "blocks.csv"), 16<<20)
	if err != nil {
		return err
	}
	rows, err := readRows(raw)
	if err != nil {
		return err
	}
	dir := filepath.Join(output, "plots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	files, err := primary(rows, dir)
	if err != nil {
		return err
	}
	more, err := runq(root, dir)
	if err != nil {
		return err
	}
	files = append(files, more...)
	if len(files) == 0 {
		return fmt.Errorf("no plots produced")
	}
	for _, p := range files {
		if _, err = fmt.Fprintln(out, p); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
