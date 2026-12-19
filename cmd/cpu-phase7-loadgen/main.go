// cpu-phase7-loadgen performs small, bounded loopback-only HTTP measurements.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type config struct {
	URL                         string
	Rate, Duration, Connections int
	Timeout                     time.Duration
	Keepalive                   bool
}
type sample struct {
	latency float64
	status  int
	err     string
}
type latency struct {
	Mean *float64 `json:"mean"`
	P50  *float64 `json:"p50"`
	P90  *float64 `json:"p90"`
	P99  *float64 `json:"p99"`
	P999 *float64 `json:"p99.9"`
	Max  *float64 `json:"max"`
}
type report struct {
	URL         string         `json:"url"`
	Rate        int            `json:"target_rate_rps"`
	Connections int            `json:"connections"`
	Keepalive   bool           `json:"keepalive"`
	Duration    float64        `json:"duration_sec"`
	Dispatched  int            `json:"dispatched"`
	Completed   int            `json:"completed"`
	Errors      int            `json:"errors"`
	Dropped     int            `json:"dropped"`
	ErrorKinds  []string       `json:"error_kinds"`
	Achieved    float64        `json:"achieved_rps"`
	Statuses    map[string]int `json:"status_counts"`
	Latency     latency        `json:"latency_ms"`
	Scope       string         `json:"scope"`
}

func validate(c config) error {
	u, e := url.Parse(c.URL)
	if e != nil || u.Scheme != "http" || u.User != nil || u.Host == "" || u.Fragment != "" {
		return errors.New("explicit loopback HTTP URL required")
	}

	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return errors.New("target must be a literal loopback address")
	}

	return validateLoadBounds(c)
}

func validateLoadBounds(c config) error {
	if c.Rate < 1 || c.Rate > 1000 || c.Duration < 1 || c.Duration > 30 || c.Connections < 1 || c.Connections > 128 ||
		c.Timeout <= 0 ||
		c.Timeout > 10*time.Second {
		return errors.New("rate, duration, connections or timeout outside local bounds")
	}

	return nil
}
func round(v, n float64) float64 { return math.RoundToEven(v*n) / n }
func performLoadRequest(ctx context.Context, c config, client *http.Client) sample {
	start := time.Now()
	reqCtx, cancelReq := context.WithTimeout(ctx, c.Timeout)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.URL, http.NoBody)
	if err != nil {
		cancelReq()
		return sample{err: "request"}
	}

	req.Close = !c.Keepalive

	resp, err := client.Do(req)
	if err != nil {
		cancelReq()
		return sample{err: "transport"}
	}

	n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, (1<<20)+1))
	closeErr := resp.Body.Close()

	cancelReq()

	if readErr != nil || closeErr != nil || n > 1<<20 {
		return sample{err: "response"}
	}

	return sample{latency: time.Since(start).Seconds() * 1000, status: resp.StatusCode}
}

func loadWorker(
	ctx context.Context,
	c config,
	client *http.Client,
	jobs <-chan struct{},
	results chan<- sample,
	wg *sync.WaitGroup,
) {
	defer wg.Done()

	for range jobs {
		results <- performLoadRequest(ctx, c, client)
	}
}

func waitForLoadDeadline(ctx context.Context, due time.Time) bool {
	delay := time.Until(due)
	if delay <= 0 {
		return true
	}

	timer := time.NewTimer(delay)
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		timer.Stop()
		return false
	}
}

func dispatchLoadJobs(
	ctx context.Context,
	c config,
	r *report,
	jobs chan struct{},
	start time.Time,
	wg *sync.WaitGroup,
) error {
	total := c.Rate * c.Duration
	for i := 0; i < total; i++ {
		due := start.Add(time.Duration(i) * time.Second / time.Duration(c.Rate))
		if !waitForLoadDeadline(ctx, due) {
			close(jobs)
			wg.Wait()

			return ctx.Err()
		}

		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()

			return ctx.Err()
		case jobs <- struct{}{}:
			r.Dispatched++
		default:
			r.Dropped++
		}
	}

	if !waitForLoadDeadline(ctx, start.Add(time.Duration(c.Duration)*time.Second)) {
		close(jobs)
		wg.Wait()

		return ctx.Err()
	}

	return nil
}

func measure(ctx context.Context, c config, client *http.Client) (report, error) {
	var r report
	if err := validate(c); err != nil {
		return r, err
	}

	if client == nil {
		return r, errors.New("HTTP client required")
	}

	if err := ctx.Err(); err != nil {
		return r, err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Duration)*time.Second+c.Timeout+time.Second)
	defer cancel()

	r = report{
		URL:         c.URL,
		Rate:        c.Rate,
		Connections: c.Connections,
		Keepalive:   c.Keepalive,
		Statuses:    map[string]int{},
		ErrorKinds:  []string{},
		Scope:       "bounded loopback measurement; not campaign evidence",
	}
	jobs := make(chan struct{}, c.Rate*2)
	results := make(chan sample, c.Rate*c.Duration)

	var wg sync.WaitGroup
	for i := 0; i < c.Connections; i++ {
		wg.Add(1)
		go loadWorker(ctx, c, client, jobs, results, &wg)
	}

	start := time.Now()
	if err := dispatchLoadJobs(ctx, c, &r, jobs, start, &wg); err != nil {
		return report{}, err
	}

	close(jobs)
	wg.Wait()

	r.Duration = round(time.Since(start).Seconds(), 3)

	close(results)

	return summarizeLoadSamples(ctx, r, results)
}

func summarizeLoadSamples(ctx context.Context, r report, results <-chan sample) (report, error) {
	if err := ctx.Err(); err != nil {
		return report{}, err
	}

	values := []float64{}
	kinds := map[string]bool{}

	for s := range results {
		if s.err != "" {
			r.Errors++
			kinds[s.err] = true

			continue
		}

		r.Completed++
		r.Statuses[strconv.Itoa(s.status)]++
		values = append(values, s.latency)
	}

	for k := range kinds {
		r.ErrorKinds = append(r.ErrorKinds, k)
	}

	sort.Strings(r.ErrorKinds)
	sort.Float64s(values)

	if len(values) > 0 {
		sum := 0.0
		for _, v := range values {
			sum += v
		}

		mean := round(sum/float64(len(values)), 3)
		maxValue := round(values[len(values)-1], 3)
		pct := func(p float64) *float64 {
			i := int(math.RoundToEven(p * float64(len(values)-1)))
			v := round(values[i], 3)

			return &v
		}
		r.Latency = latency{&mean, pct(.5), pct(.9), pct(.99), pct(.999), &maxValue}
	}

	if r.Duration > 0 {
		r.Achieved = round(float64(r.Completed)/r.Duration, 2)
	}

	return r, nil
}

type loadgen7Options struct {
	config config
	output string
}

func parseLoadgen7Args(args []string) (loadgen7Options, error) {
	f := flag.NewFlagSet("cpu-phase7-loadgen", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	var (
		c       config
		timeout float64
		output  string
	)

	noKeep := f.Bool("no-keepalive", false, "close each connection")
	f.StringVar(&c.URL, "url", "", "")
	f.IntVar(&c.Rate, "rate", 0, "")
	f.IntVar(&c.Duration, "duration", 30, "")
	f.IntVar(&c.Connections, "connections", 20, "")
	f.Float64Var(&timeout, "timeout", 5, "")
	f.StringVar(&output, "out", "", "")

	if err := f.Parse(args); err != nil {
		return loadgen7Options{}, err
	}

	if f.NArg() != 0 || math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout <= 0 || timeout > 10 {
		return loadgen7Options{}, errors.New("invalid arguments")
	}

	c.Timeout = time.Duration(timeout * float64(time.Second))

	c.Keepalive = !*noKeep
	if err := validate(c); err != nil {
		return loadgen7Options{}, err
	}

	return loadgen7Options{config: c, output: output}, nil
}

func openLoadgenOutput(path string) (*os.File, os.FileInfo, error) {
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, nil, err
	}

	opened, err := dst.Stat()
	if err != nil {
		return nil, nil, errors.Join(err, dst.Close())
	}

	return dst, opened, nil
}

func cleanupLoadgenOutput(dst *os.File, opened os.FileInfo, closed *bool, result error) error {
	if !*closed {
		result = errors.Join(result, dst.Close())
	}

	if result != nil {
		output := dst.Name()

		current, err := os.Lstat(output)
		if opened != nil && err == nil && os.SameFile(opened, current) {
			result = errors.Join(result, os.Remove(output))
		}
	}

	return result
}

func writeLoadgenOutput(dst *os.File, closed *bool, data []byte) error {
	if _, err := dst.Write(data); err != nil {
		return err
	}

	if err := dst.Sync(); err != nil {
		return err
	}

	if err := dst.Close(); err != nil {
		*closed = true
		return err
	}

	*closed = true

	return nil
}

func writeLoadgenReport(out io.Writer, dst *os.File, closed *bool, data []byte) error {
	if dst != nil {
		if err := writeLoadgenOutput(dst, closed, data); err != nil {
			return err
		}
	}

	_, err := out.Write(data)

	return err
}

func run(ctx context.Context, args []string, out io.Writer, client *http.Client) (result error) {
	opts, err := parseLoadgen7Args(args)
	if err != nil {
		return err
	}

	if client == nil {
		return errors.New("HTTP client required")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	var (
		dst    *os.File
		opened os.FileInfo
	)

	closed := false

	if opts.output != "" {
		dst, opened, err = openLoadgenOutput(opts.output)
		if err != nil {
			return err
		}
		defer func() { result = cleanupLoadgenOutput(dst, opened, &closed, result) }()
	}

	r, err := measure(ctx, opts.config, client)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	return writeLoadgenReport(out, dst, &closed, data)
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	transport := &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 128, MaxConnsPerHost: 128}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if err := run(ctx, os.Args[1:], os.Stdout, client); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println(
				"Usage: cpu-phase7-loadgen --url http://127.0.0.1:PORT/PATH --rate 1..1000 [--duration 1..30] [--connections 1..128] [--no-keepalive] [--out FILE]",
			)

			return 0
		}

		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}
