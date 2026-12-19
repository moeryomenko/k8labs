// Command cpu-limits-phase8-campaign writes an offline budgeted preview.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
	"github.com/moeryomenko/k8labs/internal/phase8/campaign"
)

func factorsFrom(r io.Reader) ([]campaign.Factor, error) {
	dec := json.NewDecoder(io.LimitReader(r, 1<<20))
	dec.UseNumber()
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("factors must be a JSON object")
	}
	seen := map[string]bool{}
	var factors []campaign.Factor
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return nil, errors.New("duplicate or invalid factor name")
		}
		seen[name] = true
		var levels []any
		if err := dec.Decode(&levels); err != nil {
			return nil, err
		}
		factors = append(factors, campaign.Factor{Name: name, Levels: levels})
	}
	if _, err = dec.Token(); err != nil {
		return nil, err
	}
	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	return factors, nil
}

func run(args []string, out, errout io.Writer) int {
	flags := flag.NewFlagSet("cpu-limits-phase8-campaign", flag.ContinueOnError)
	flags.SetOutput(errout)
	input := flags.String("factors", "", "JSON factor object")
	output := flags.String("output", "", "new output file")
	reps := flags.Int("repetitions", 1, "repetitions")
	seed := flags.Int64("seed", 1, "seed")
	budget := flags.Int("budget-cap", 64, "trial cap")
	confirm := flags.Bool("confirm-over-budget", false, "confirm full design above cap")
	fractional := flags.Bool("fractional-on-over-budget", false, "use a fractional design")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *input == "" || *output == "" {
		_, _ = fmt.Fprintln(errout, "--factors and --output are required")
		return 2
	}
	fd, err := unix.Open(*input, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	f := os.NewFile(uintptr(fd), *input)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		_ = f.Close()
		_, _ = fmt.Fprintln(errout, "factor input must be a regular file within 1 MiB")
		return 1
	}
	factors, err := factorsFrom(f)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_, _ = fmt.Fprintln(errout, "invalid factors:", errors.Join(err, closeErr))
		return 2
	}
	plan, err := campaign.Compile(
		factors,
		phase8.Config{
			Repetitions:           *reps,
			Seed:                  *seed,
			BudgetCap:             *budget,
			Confirmed:             *confirm,
			AllowFractional:       *fractional,
			SecondsPerTrial:       600,
			CPUMillicoresPerTrial: 500,
		},
	)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 2
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	data = append(data, '\n')
	dst, err := os.OpenFile(*output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	_, writeErr := dst.Write(data)
	closeErr = dst.Close()
	if err = errors.Join(writeErr, closeErr); err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	if _, err := fmt.Fprintln(out, "offline preview written"); err != nil {
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
