// Package collectorcli provides offline reducers for explicitly supplied files.
package collectorcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

func read(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("input path must be absolute")
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("input must be a regular file")
	}

	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(b)) > limit {
		return nil, errors.New("input too large")
	}

	return b, nil
}

func emit(c *cobra.Command, v any) error {
	enc := json.NewEncoder(c.OutOrStdout())
	enc.SetIndent("", "  ")

	return enc.Encode(v)
}

// Register adds offline collector reducers to an existing experiment parent.
func Register(experiment *cobra.Command) {
	group := &cobra.Command{Use: valueCollector, Short: "Reduce captured observations offline"}
	experiment.AddCommand(group)
	registerMetricAndProcCommands(group)

	var qb, qa string

	quota := &cobra.Command{Use: "quota", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		b, e := read(qb, 1<<20)
		if e != nil {
			return e
		}

		a, e := read(qa, 1<<20)
		if e != nil {
			return e
		}

		bv, e := tuning.ReadCPUStat(strings.NewReader(string(b)))
		if e != nil {
			return e
		}

		av, e := tuning.ReadCPUStat(strings.NewReader(string(a)))
		if e != nil {
			return e
		}

		d, e := collector.ReduceQuota(bv, av)
		if e != nil {
			return e
		}

		return emit(c, d)
	}}
	quota.Flags().StringVar(&qb, "before", "", "absolute before sample")
	quota.Flags().StringVar(&qa, "after", "", "absolute after sample")
	group.AddCommand(quota)
	registerTraceCommand(group)
}

func registerMetricAndProcCommands(group *cobra.Command) {
	var (
		source, raw      string
		duration, warmup float64
	)

	metric := &cobra.Command{Use: "metric", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		b, e := read(raw, 16<<20)
		if e != nil {
			return e
		}

		m, e := collector.ParseMetric(source, string(b), duration, warmup)
		if e != nil {
			return e
		}

		return emit(c, m)
	}}
	metric.Flags().StringVar(&source, "source", "", "metric source")
	metric.Flags().StringVar(&raw, "raw", "", "absolute captured artifact")
	metric.Flags().Float64Var(&duration, "duration", 0, "measurement seconds")
	metric.Flags().Float64Var(&warmup, "warmup", 0, "warmup seconds")
	group.AddCommand(metric)

	var before, after string

	proc := &cobra.Command{Use: "proc-stat", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		b, e := read(before, 1<<20)
		if e != nil {
			return e
		}

		a, e := read(after, 1<<20)
		if e != nil {
			return e
		}

		bv, e := collector.ParseProcStat(strings.NewReader(string(b)))
		if e != nil {
			return fmt.Errorf("before: %w", e)
		}

		av, e := collector.ParseProcStat(strings.NewReader(string(a)))
		if e != nil {
			return fmt.Errorf("after: %w", e)
		}

		d, e := collector.ReduceProcStat(bv, av)
		if e != nil {
			return e
		}

		return emit(c, d)
	}}
	proc.Flags().StringVar(&before, "before", "", "absolute before sample")
	proc.Flags().StringVar(&after, "after", "", "absolute after sample")
	group.AddCommand(proc)
}

func registerTraceCommand(group *cobra.Command) {
	var tracePath, qualityPath, pids string

	trace := &cobra.Command{Use: "trace", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		data, e := read(tracePath, 64<<20)
		if e != nil {
			return e
		}

		qdata, e := read(qualityPath, 1<<20)
		if e != nil {
			return e
		}

		var q collector.Quality

		decoder := json.NewDecoder(strings.NewReader(string(qdata)))
		decoder.DisallowUnknownFields()

		if e := decoder.Decode(&q); e != nil {
			return e
		}

		var extra any
		if e = decoder.Decode(&extra); !errors.Is(e, io.EOF) {
			return errors.New("extra quality data")
		}

		targets := map[uint64]bool{}

		for part := range strings.SplitSeq(pids, ",") {
			n, e := strconv.ParseUint(part, 10, 64)
			if e != nil || n == 0 || targets[n] {
				return errors.New("invalid target PIDs")
			}

			targets[n] = true
		}

		result, e := collector.ReduceTrace(strings.NewReader(string(data)), targets, q)
		if e != nil {
			return e
		}

		return emit(c, result)
	}}
	trace.Flags().StringVar(&tracePath, "raw", "", "absolute captured trace CSV")
	trace.Flags().StringVar(&qualityPath, "quality", "", "absolute captured quality JSON")
	trace.Flags().StringVar(&pids, "pids", "", "comma-separated verified workload PIDs")
	group.AddCommand(trace)
}
