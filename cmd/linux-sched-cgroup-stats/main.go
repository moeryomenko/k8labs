// linux-sched-cgroup-stats reduces two recorded cgroup v2 snapshots.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func read(path string) (map[string]uint64, error) {
	data, err := evidencefile.Read(path, 1<<20)
	if err != nil {
		return nil, err
	}

	return cgroupstats.Parse(bytes.NewReader(data))
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-cgroup-stats", flag.ContinueOnError)
	before := f.String("before", "", "before snapshot")
	after := f.String("after", "", "after snapshot")
	asJSON := f.Bool("json", false, "write JSON")

	precise := f.Bool("ratio-full", false, "write full precision ratio")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *before == "" || *after == "" || f.NArg() != 0 || (*asJSON && *precise) {
		return fmt.Errorf("before and after snapshots required")
	}

	return compareCgroupStats(out, *before, *after, *asJSON, *precise)
}

func compareCgroupStats(out io.Writer, before, after string, asJSON, precise bool) error {
	b, err := read(before)
	if err != nil {
		return err
	}

	a, err := read(after)
	if err != nil {
		return err
	}

	d, err := cgroupstats.Delta(b, a)
	if err != nil {
		return err
	}

	if asJSON {
		return json.NewEncoder(out).Encode(d)
	}

	if precise {
		_, err = fmt.Fprintln(out, d["throttled_period_ratio"])
		return err
	}

	_, err = fmt.Fprintf(out, "%.6f\n", d["throttled_period_ratio"])

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
