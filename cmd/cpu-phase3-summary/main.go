// cpu-phase3-summary reads historical bpftrace text without attaching probes.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

var histogram = regexp.MustCompile(`^\[([0-9]+),\s*([0-9]+)\)\s+([0-9]+)\s+\|@*\|(?:\s+([0-9]+))?\s*$`)

func summaryFieldKey(fields map[string]string, label string) (string, bool) {
	trimmed := strings.TrimSpace(label)
	if key, ok := fields[trimmed]; ok {
		return key, true
	}

	for _, prefix := range []string{"Voluntary switches", "Involuntary switches", "Switches in"} {
		if strings.HasPrefix(trimmed, prefix+" ") {
			return fields[prefix], true
		}
	}

	return "", false
}

func summaryFieldAllowed(kind, key string) bool {
	if kind == fieldSwitches && (key == "total_events" || key == "total_latency_us" || key == "avg_latency_us") {
		return false
	}

	if kind == histogramLabel && (key == "voluntary" || key == "involuntary" || key == "switches_in") {
		return false
	}

	return true
}

func parseSummaryLine(
	line, kind string,
	fields map[string]string,
	numbers, buckets map[string]uint64,
) error {
	trimmed := strings.TrimSpace(line)
	if m := histogram.FindStringSubmatch(trimmed); m != nil && kind == histogramLabel {
		return parseHistogramBucket(buckets, m)
	}

	label, value, ok := strings.Cut(trimmed, ":")
	if !ok {
		return nil
	}

	key, ok := summaryFieldKey(fields, label)
	if !ok {
		return nil
	}

	if !summaryFieldAllowed(kind, key) {
		return nil
	}

	return parseSummaryField(numbers, value, key)
}

func parse(kind, text string) (map[string]any, error) {
	fields := map[string]string{
		"Total scheduling events": "total_events",
		"Total latency":           "total_latency_us",
		"Average latency":         "avg_latency_us",
		"Voluntary switches":      "voluntary",
		"Involuntary switches":    "involuntary",
		"Switches in":             "switches_in",
	}

	if kind != histogramLabel && kind != fieldSwitches {
		return nil, errors.New("kind must be histogram or switches")
	}

	if len(text) > 16<<20 {
		return nil, errors.New("input too large")
	}

	numbers := map[string]uint64{}

	buckets := map[string]uint64{}
	for line := range strings.SplitSeq(text, "\n") {
		if err := parseSummaryLine(line, kind, fields, numbers, buckets); err != nil {
			return nil, err
		}
	}

	if len(numbers) == 0 && len(buckets) == 0 {
		return nil, errors.New("no recognized observations")
	}

	return map[string]any{
		"kind":          kind,
		"qualification": "historical text; source identity and loss unverified",
		"counters":      numbers,
		"buckets":       buckets,
	}, nil
}

func parseSummaryField(numbers map[string]uint64, value, key string) error {
	if _, exists := numbers[key]; exists {
		return errors.New("duplicate summary field")
	}

	v := strings.Fields(value)
	if len(v) < 1 || len(v) > 2 || (len(v) == 2 && v[1] != "us") {
		return errors.New("invalid summary field")
	}

	n, e := strconv.ParseUint(v[0], 10, 64)
	if e != nil {
		return e
	}

	numbers[key] = n

	return nil
}

func parseHistogramBucket(buckets map[string]uint64, m []string) error {
	lo, e := strconv.ParseUint(m[1], 10, 64)
	if e != nil {
		return e
	}

	hi, e := strconv.ParseUint(m[2], 10, 64)
	if e != nil || hi <= lo {
		return errors.New("invalid bucket range")
	}

	countText := m[3]
	if m[4] != "" {
		countText = m[4]
	}

	count, e := strconv.ParseUint(countText, 10, 64)
	if e != nil {
		return e
	}

	name := fmt.Sprintf("[%d-%d)", lo, hi)
	if _, ok := buckets[name]; ok {
		return errors.New("duplicate bucket")
	}

	buckets[name] = count

	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase3-summary", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	kind := f.String("kind", "", "")

	input := f.String("input", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *input == "" {
		return errors.New("provide --kind histogram|switches --input FILE")
	}

	raw, e := evidencefile.Read(*input, 16<<20)
	if e != nil {
		return e
	}

	v, e := parse(*kind, string(raw))
	if e != nil {
		return e
	}

	return json.NewEncoder(out).Encode(v)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase3-summary --kind histogram|switches --input FILE")
			return
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
