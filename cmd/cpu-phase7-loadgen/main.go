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
		go func() {
			defer wg.Done()
			for range jobs {
				start := time.Now()
				reqCtx, cancelReq := context.WithTimeout(ctx, c.Timeout)
				req, e := http.NewRequestWithContext(reqCtx, http.MethodGet, c.URL, http.NoBody)
				if e != nil {
					cancelReq()
					results <- sample{err: "request"}
					continue
				}
				req.Close = !c.Keepalive
				resp, e := client.Do(req)
				if e != nil {
					cancelReq()
					results <- sample{err: "transport"}
					continue
				}
				n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, (1<<20)+1))
				closeErr := resp.Body.Close()
				cancelReq()
				if readErr != nil || closeErr != nil || n > 1<<20 {
					results <- sample{err: "response"}
					continue
				}
				results <- sample{latency: time.Since(start).Seconds() * 1000, status: resp.StatusCode}
			}
		}()
	}
	start := time.Now()
	total := c.Rate * c.Duration
	for i := 0; i < total; i++ {
		due := start.Add(time.Duration(i) * time.Second / time.Duration(c.Rate))
		if delay := time.Until(due); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				close(jobs)
				wg.Wait()
				return report{}, ctx.Err()
			}
		}
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return report{}, ctx.Err()
		case jobs <- struct{}{}:
			r.Dispatched++
		default:
			r.Dropped++
		}
	}
	if delay := time.Until(start.Add(time.Duration(c.Duration) * time.Second)); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			close(jobs)
			wg.Wait()
			return report{}, ctx.Err()
		}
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

func run(ctx context.Context, args []string, out io.Writer, client *http.Client) (result error) {
	f := flag.NewFlagSet("cpu-phase7-loadgen", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var c config
	var timeout float64
	var output string
	noKeep := f.Bool("no-keepalive", false, "close each connection")
	f.StringVar(&c.URL, "url", "", "")
	f.IntVar(&c.Rate, "rate", 0, "")
	f.IntVar(&c.Duration, "duration", 30, "")
	f.IntVar(&c.Connections, "connections", 20, "")
	f.Float64Var(&timeout, "timeout", 5, "")
	f.StringVar(&output, "out", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || math.IsNaN(timeout) || math.IsInf(timeout, 0) || timeout <= 0 || timeout > 10 {
		return errors.New("invalid arguments")
	}
	c.Timeout = time.Duration(timeout * float64(time.Second))
	c.Keepalive = !*noKeep
	if err := validate(c); err != nil {
		return err
	}
	if client == nil {
		return errors.New("HTTP client required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var dst *os.File
	var opened os.FileInfo
	closed := false
	if output != "" {
		var err error
		dst, err = os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer func() {
			if !closed {
				result = errors.Join(result, dst.Close())
			}
			if result != nil {
				current, err2 := os.Lstat(output)
				if opened != nil && err2 == nil && os.SameFile(opened, current) {
					result = errors.Join(result, os.Remove(output))
				}
			}
		}()
		opened, err = dst.Stat()
		if err != nil {
			return err
		}
	}
	r, err := measure(ctx, c, client)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if dst != nil {
		if _, err = dst.Write(data); err != nil {
			return err
		}
		if err := dst.Sync(); err != nil {
			return err
		}
		if err = dst.Close(); err != nil {
			closed = true
			return err
		}
		closed = true
	}
	_, err = out.Write(data)
	return err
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
