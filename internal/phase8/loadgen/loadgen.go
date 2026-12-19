// Package loadgen runs bounded open- or closed-loop HTTP measurements.
package loadgen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Config struct {
	URL, Mode, Mix            string
	Rate                      float64
	Concurrency               int
	Duration, Warmup, Timeout time.Duration
}
type Latency struct {
	Min  float64 `json:"min"`
	P50  float64 `json:"p50"`
	P90  float64 `json:"p90"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p999"`
	Max  float64 `json:"max"`
	Mean float64 `json:"mean"`
}
type Report struct {
	Mode                 string  `json:"mode"`
	Mix                  string  `json:"mix"`
	URL                  string  `json:"url"`
	OfferedRateRPS       float64 `json:"offered_rate_rps"`
	Concurrency          int     `json:"concurrency"`
	DurationSecs         float64 `json:"duration_secs"`
	WarmupSecs           float64 `json:"warmup_secs"`
	Completed            int     `json:"completed"`
	Errors               int     `json:"errors"`
	CompletedAfterWindow int     `json:"completed_after_window"`
	ErrorsAfterWindow    int     `json:"errors_after_window"`
	ErrorRatio           float64 `json:"error_ratio"`
	AchievedRateRPS      float64 `json:"achieved_rate_rps"`
	LatencyMS            Latency `json:"latency_ms"`
	MaxScheduleSlipMS    float64 `json:"max_schedule_slip_ms"`
	ScheduleLagRatio     float64 `json:"schedule_lag_ratio"`
	Valid                bool    `json:"valid"`
	InvalidReason        *string `json:"invalid_reason"`
}
type outcome struct {
	latency  float64
	ok       bool
	slip     float64
	started  time.Time
	finished time.Time
}

// inWindow requires both the request start and completion to fall in the
// half-open interval [start, end). Late outcomes started there remain visible.
func inWindow(o outcome, start, end time.Time) (measured, late bool) {
	if o.started.Before(start) || !o.started.Before(end) {
		return false, false
	}

	return o.finished.Before(end), !o.finished.Before(end)
}

func (c Config) Validate() error {
	u, e := url.Parse(c.URL)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" {
		return errors.New("invalid target URL")
	}

	return validateLoadMode(c)
}

func validateLoadMode(c Config) error {
	if c.Mode != openLabel && c.Mode != closedLabel {
		return errors.New("mode must be open or closed")
	}

	if err := validateWorkloadLimits(c); err != nil {
		return err
	}

	return nil
}

// Run counts only requests started and completed during the measured window.
// Requests started in that window but completed later are reported separately.
// Errors among those late requests invalidate the report. The supplied
// client must be safe for concurrent use; context cancellation aborts the run.
func Run(ctx context.Context, c Config, client *http.Client) (Report, error) {
	if err := validateRun(ctx, c, client); err != nil {
		return Report{}, err
	}

	if err := warmup(ctx, c, client); err != nil {
		return Report{}, err
	}

	start := time.Now()
	warmEnd := start.Add(c.Warmup)
	end := warmEnd.Add(c.Duration)
	runner := &loadRunner{
		c:       c,
		client:  client,
		start:   start,
		warmEnd: warmEnd,
		end:     end,
	}

	var wg sync.WaitGroup
	if c.Mode == closedLabel {
		runner.runClosed(ctx, &wg)
	} else if err := runner.runOpen(ctx, &wg); err != nil {
		return Report{}, err
	}

	wg.Wait()

	if err := ctx.Err(); err != nil {
		return Report{}, err
	}

	return runner.report(), nil
}

func validateRun(ctx context.Context, c Config, client *http.Client) error {
	if err := c.Validate(); err != nil {
		return err
	}

	if client == nil {
		return errors.New("HTTP client required")
	}

	return ctx.Err()
}

func warmup(ctx context.Context, c Config, client *http.Client) error {
	for i := range 4 {
		_ = runRequest(ctx, c, client, uint64(i), 0)
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	return nil
}

type loadRunner struct {
	c       Config
	client  *http.Client
	start   time.Time
	warmEnd time.Time
	end     time.Time

	mu                    sync.Mutex
	outcomes              []outcome
	lateCount, lateErrors int
	maxSlip               float64
	overflow              bool
	dropped               bool
	seq                   atomic.Uint64
}

func runRequest(ctx context.Context, c Config, client *http.Client, sequence uint64, slip float64) (o outcome) {
	started := time.Now()

	o.started, o.slip = started, slip
	defer func() {
		o.finished = time.Now()
		o.latency = math.Max(1, math.Round(o.finished.Sub(started).Seconds()*1000))
	}()

	reqCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(c.URL, "/")+"/work", http.NoBody)
	if err != nil {
		return o
	}

	req.Header.Set("X-Workload-Mix", c.Mix)
	req.Header.Set("X-Request-Id", strconv.FormatUint(sequence%1024, 10))
	resp, err := client.Do(req)

	ok := false
	if err == nil {
		ok = resp.StatusCode >= 200 && resp.StatusCode < 300
		_, copyErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		closeErr := resp.Body.Close()
		ok = ok && copyErr == nil && closeErr == nil
	}

	o.ok = ok

	return o
}

func (r *loadRunner) collect(o outcome) {
	measured, late := inWindow(o, r.warmEnd, r.end)
	if !measured && !late {
		return
	}

	r.mu.Lock()

	r.maxSlip = math.Max(r.maxSlip, o.slip)
	switch {
	case late:
		r.lateCount++
		if !o.ok {
			r.lateErrors++
		}
	case len(r.outcomes) < 1_000_000:
		r.outcomes = append(r.outcomes, o)
	default:
		r.overflow = true
	}
	r.mu.Unlock()
}

func (r *loadRunner) runClosed(ctx context.Context, wg *sync.WaitGroup) {
	for range r.c.Concurrency {
		wg.Add(1)
		go r.closedWorker(ctx, wg)
	}
}

func (r *loadRunner) closedWorker(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()

	for {
		now := time.Now()
		if !now.Before(r.end) || ctx.Err() != nil {
			return
		}

		r.collect(runRequest(ctx, r.c, r.client, r.seq.Add(1)-1, 0))
	}
}

func (r *loadRunner) runOpen(ctx context.Context, wg *sync.WaitGroup) error {
	limit := make(chan struct{}, 4096)

	total := int(math.Round(r.c.Rate * (r.c.Duration + r.c.Warmup).Seconds()))
	for i := range total {
		due := r.start.Add(time.Duration(float64(time.Second) * float64(i) / r.c.Rate))
		if delay := time.Until(due); delay > 0 {
			if err := r.waitUntil(ctx, wg, delay); err != nil {
				return err
			}
		}

		now := time.Now()
		if !now.Before(r.end) {
			r.dropped = true
			break
		}

		slip := math.Max(0, now.Sub(due).Seconds()*1000)
		if !r.tryDispatch(ctx, wg, limit, uint64(i), slip) {
			r.dropped = true
		}
	}

	return nil
}

func (r *loadRunner) waitUntil(ctx context.Context, wg *sync.WaitGroup, delay time.Duration) error {
	timer := time.NewTimer(delay)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		timer.Stop()
		wg.Wait()

		return ctx.Err()
	}
}

func (r *loadRunner) tryDispatch(
	ctx context.Context,
	wg *sync.WaitGroup,
	limit chan struct{},
	id uint64,
	slip float64,
) bool {
	select {
	case limit <- struct{}{}:
		wg.Add(1)
		go r.openWorker(ctx, wg, limit, id, slip)

		return true
	default:
		return false
	}
}

func (r *loadRunner) openWorker(
	ctx context.Context,
	wg *sync.WaitGroup,
	limit chan struct{},
	id uint64,
	slip float64,
) {
	defer wg.Done()
	defer func() { <-limit }()

	r.collect(runRequest(ctx, r.c, r.client, id, slip))
}

func (r *loadRunner) report() Report {
	out := Report{
		Mode:                 r.c.Mode,
		Mix:                  r.c.Mix,
		URL:                  r.c.URL,
		Concurrency:          r.c.Concurrency,
		DurationSecs:         r.c.Duration.Seconds(),
		WarmupSecs:           r.c.Warmup.Seconds(),
		Completed:            len(r.outcomes),
		CompletedAfterWindow: r.lateCount,
		ErrorsAfterWindow:    r.lateErrors,
		MaxScheduleSlipMS:    r.maxSlip,
		ScheduleLagRatio:     1,
	}
	if r.c.Mode == openLabel {
		out.OfferedRateRPS = r.c.Rate
	}

	values := make([]float64, 0, len(r.outcomes))
	for _, o := range r.outcomes {
		values = append(values, o.latency)
		if !o.ok {
			out.Errors++
		}

		out.MaxScheduleSlipMS = math.Max(out.MaxScheduleSlipMS, o.slip)
	}

	out.AchievedRateRPS = float64(out.Completed) / r.c.Duration.Seconds()

	out.ErrorRatio = 1
	if out.Completed > 0 {
		out.ErrorRatio = float64(out.Errors) / float64(out.Completed)
	}

	out.LatencyMS = summarize(values)
	r.finishReport(&out)

	return out
}

func (r *loadRunner) finishReport(out *Report) {
	reason := r.invalidReason(*out)
	if r.c.Mode == openLabel {
		out.ScheduleLagRatio = math.Min(1, out.AchievedRateRPS/r.c.Rate)
	}

	out.Valid = reason == ""
	if !out.Valid {
		out.InvalidReason = &reason
	}
}

func (r *loadRunner) invalidReason(out Report) string {
	switch {
	case out.Completed == 0:
		return "no requests completed in the measured window"
	case out.ErrorsAfterWindow > 0:
		return "requests started in the measured window failed after it ended"
	case r.overflow:
		return "measurement exceeds the sample limit"
	}

	if r.c.Mode != openLabel {
		return ""
	}

	return r.openInvalidReason(out)
}

func (r *loadRunner) openInvalidReason(out Report) string {
	switch {
	case r.dropped:
		return "generator could not sustain the offered load: scheduler capacity exceeded"
	case out.AchievedRateRPS/r.c.Rate < .9:
		return fmt.Sprintf(
			"generator could not sustain the offered load: offered %.2f rps, achieved %.2f rps (%.1f%% short)",
			r.c.Rate,
			out.AchievedRateRPS,
			(1-out.AchievedRateRPS/r.c.Rate)*100,
		)
	case out.ErrorRatio > .5:
		return fmt.Sprintf(
			"%d of %d requests failed; the load generator cannot characterise a failing target",
			out.Errors,
			out.Completed,
		)
	}

	return ""
}

func summarize(values []float64) Latency {
	if len(values) == 0 {
		return Latency{}
	}

	sort.Float64s(values)

	at := func(q float64) float64 { return values[max(0, int(math.Ceil(q*float64(len(values))))-1)] }

	sum := 0.0
	for _, v := range values {
		sum += v
	}

	return Latency{values[0], at(.5), at(.9), at(.99), at(.999), values[len(values)-1], sum / float64(len(values))}
}

func validateWorkloadLimits(c Config) error {
	if c.Mix != "read-heavy" && c.Mix != "write-heavy" && c.Mix != modeBalanced && c.Mix != "cpu-heavy" {
		return errors.New("invalid mix")
	}

	return validateLoadTiming(c)
}

func validateLoadTiming(c Config) error {
	if c.Duration <= 0 || c.Duration > 24*time.Hour || c.Warmup < 0 || c.Warmup > 24*time.Hour || c.Timeout <= 0 ||
		c.Timeout > 5*time.Minute {
		return errors.New("invalid duration or timeout")
	}

	return validateLoadConcurrency(c)
}

func validateLoadConcurrency(c Config) error {
	if c.Concurrency < 1 || c.Concurrency > 4096 {
		return errors.New("concurrency must be 1..4096")
	}

	if c.Mode == openLabel &&
		(math.IsNaN(c.Rate) || math.IsInf(c.Rate, 0) || c.Rate <= 0 || c.Rate > 10000 || c.Rate*(c.Duration+c.Warmup).Seconds() > 1_000_000) {
		return errors.New("invalid or excessive offered rate")
	}

	return nil
}
