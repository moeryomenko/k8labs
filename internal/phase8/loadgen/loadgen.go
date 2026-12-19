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
	if err := c.Validate(); err != nil {
		return Report{}, err
	}
	if client == nil {
		return Report{}, errors.New("HTTP client required")
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	request := func(sequence uint64, slip float64) (o outcome) {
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
	for i := range 4 {
		_ = request(uint64(i), 0)
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
	}
	start := time.Now()
	warmEnd := start.Add(c.Warmup)
	end := warmEnd.Add(c.Duration)
	var mu sync.Mutex
	var outcomes []outcome
	lateCount, lateErrors := 0, 0
	maxSlip := 0.0
	var wg sync.WaitGroup
	var seq atomic.Uint64
	dropped := false
	overflow := false
	collect := func(o outcome) {
		measured, late := inWindow(o, warmEnd, end)
		if measured || late {
			mu.Lock()
			maxSlip = math.Max(maxSlip, o.slip)
			switch {
			case late:
				lateCount++
				if !o.ok {
					lateErrors++
				}
			case len(outcomes) < 1_000_000:
				outcomes = append(outcomes, o)
			default:
				overflow = true
			}
			mu.Unlock()
		}
	}
	if c.Mode == closedLabel {
		for range c.Concurrency {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					now := time.Now()
					if !now.Before(end) || ctx.Err() != nil {
						return
					}
					collect(request(seq.Add(1)-1, 0))
				}
			}()
		}
	} else {
		limit := make(chan struct{}, 4096)
		total := int(math.Round(c.Rate * (c.Duration + c.Warmup).Seconds()))
		for i := range total {
			due := start.Add(time.Duration(float64(time.Second) * float64(i) / c.Rate))
			if delay := time.Until(due); delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					wg.Wait()
					return Report{}, ctx.Err()
				}
			}
			now := time.Now()
			if !now.Before(end) {
				dropped = true
				break
			}
			select {
			case limit <- struct{}{}:
				wg.Add(1)
				go func(id uint64, slip float64) {
					defer wg.Done()
					defer func() { <-limit }()
					collect(request(id, slip))
				}(uint64(i), math.Max(0, now.Sub(due).Seconds()*1000))
			default:
				dropped = true
			}
		}
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	r := Report{
		Mode:                 c.Mode,
		Mix:                  c.Mix,
		URL:                  c.URL,
		Concurrency:          c.Concurrency,
		DurationSecs:         c.Duration.Seconds(),
		WarmupSecs:           c.Warmup.Seconds(),
		Completed:            len(outcomes),
		CompletedAfterWindow: lateCount,
		ErrorsAfterWindow:    lateErrors,
		MaxScheduleSlipMS:    maxSlip,
		ScheduleLagRatio:     1,
	}
	if c.Mode == openLabel {
		r.OfferedRateRPS = c.Rate
	}
	values := make([]float64, 0, len(outcomes))
	for _, o := range outcomes {
		values = append(values, o.latency)
		if !o.ok {
			r.Errors++
		}
		r.MaxScheduleSlipMS = math.Max(r.MaxScheduleSlipMS, o.slip)
	}
	r.AchievedRateRPS = float64(r.Completed) / c.Duration.Seconds()
	r.ErrorRatio = 1
	if r.Completed > 0 {
		r.ErrorRatio = float64(r.Errors) / float64(r.Completed)
	}
	r.LatencyMS = summarize(values)
	var reason string
	switch {
	case r.Completed == 0:
		reason = "no requests completed in the measured window"
	case r.ErrorsAfterWindow > 0:
		reason = "requests started in the measured window failed after it ended"
	case overflow:
		reason = "measurement exceeds the sample limit"
	case c.Mode == openLabel && dropped:
		reason = "generator could not sustain the offered load: scheduler capacity exceeded"
	case c.Mode == openLabel && r.AchievedRateRPS/c.Rate < .9:
		reason = fmt.Sprintf(
			"generator could not sustain the offered load: offered %.2f rps, achieved %.2f rps (%.1f%% short)",
			c.Rate,
			r.AchievedRateRPS,
			(1-r.AchievedRateRPS/c.Rate)*100,
		)
	case c.Mode == openLabel && r.ErrorRatio > .5:
		reason = fmt.Sprintf(
			"%d of %d requests failed; the load generator cannot characterise a failing target",
			r.Errors,
			r.Completed,
		)
	}
	if c.Mode == openLabel {
		r.ScheduleLagRatio = math.Min(1, r.AchievedRateRPS/c.Rate)
	}
	r.Valid = reason == ""
	if !r.Valid {
		r.InvalidReason = &reason
	}
	return r, nil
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
