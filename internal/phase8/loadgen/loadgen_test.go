package loadgen

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestModesAndRequestIdentity(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/work" || r.Header.Get("X-Workload-Mix") != modeBalanced || r.Header.Get("X-Request-Id") == "" {
			http.Error(w, "bad", 400)
			return
		}

		_, _ = w.Write([]byte("ok"))
	}))
	defer s.Close()

	for _, mode := range []string{openLabel, closedLabel} {
		t.Run(mode, func(t *testing.T) {
			c := Config{
				URL:         s.URL,
				Mode:        mode,
				Mix:         modeBalanced,
				Rate:        100,
				Concurrency: 2,
				Duration:    200 * time.Millisecond,
				Warmup:      20 * time.Millisecond,
				Timeout:     time.Second,
			}

			report, err := Run(context.Background(), c, s.Client())
			if err != nil || !report.Valid || report.Completed == 0 || report.Errors != 0 || report.LatencyMS.Min < 1 {
				t.Fatalf("%+v %v", report, err)
			}
		})
	}
}

func TestMeasurementWindowBoundaries(t *testing.T) {
	start := time.Unix(100, 0)

	end := start.Add(time.Second)
	for _, tc := range []struct {
		name              string
		started, finished time.Time
		measured, late    bool
	}{
		{"before warmup end", start.Add(-time.Nanosecond), start.Add(time.Millisecond), false, false},
		{"start inclusive", start, start, true, false},
		{"last instant", end.Add(-time.Nanosecond), end.Add(-time.Nanosecond), true, false},
		{"end exclusive", start, end, false, true},
		{"start at end", end, end, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			measured, late := inWindow(outcome{started: tc.started, finished: tc.finished}, start, end)
			if measured != tc.measured || late != tc.late {
				t.Fatalf("got measured=%v late=%v", measured, late)
			}
		})
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLateOutcomesAreNotMeasured(t *testing.T) {
	for _, mode := range []string{openLabel, closedLabel} {
		for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
			t.Run(fmt.Sprintf("%s/%d", mode, status), func(t *testing.T) {
				var calls atomic.Int64

				started := make(chan struct{}, 10)
				release := make(chan struct{})
				client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
					if calls.Add(1) > 4 {
						started <- struct{}{}

						select {
						case <-release:
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					}

					return &http.Response{
						StatusCode: status,
						Body:       io.NopCloser(strings.NewReader("ok")),
						Header:     make(http.Header),
					}, nil
				})}
				c := Config{
					URL:         "http://fixture.invalid",
					Mode:        mode,
					Mix:         modeBalanced,
					Rate:        20,
					Concurrency: 1,
					Duration:    100 * time.Millisecond,
					Timeout:     time.Second,
				}

				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()

				type result struct {
					report Report
					err    error
				}

				done := make(chan result, 1)

				go func() { report, err := Run(ctx, c, client); done <- result{report, err} }()

				select {
				case <-started:
				case <-ctx.Done():
					close(release)
					t.Fatal("measurement never started")
				}
				// The signal arrives after start, so this delay guarantees release
				// after the full measured interval without relying on scheduling order.
				time.Sleep(2 * c.Duration)
				close(release)

				got := <-done
				if got.err != nil || got.report.Valid || got.report.Completed != 0 || got.report.AchievedRateRPS != 0 ||
					got.report.CompletedAfterWindow == 0 ||
					got.report.InvalidReason == nil {
					t.Fatalf("late-only result: %+v %v", got.report, got.err)
				}

				if status == http.StatusInternalServerError && got.report.ErrorsAfterWindow != got.report.CompletedAfterWindow {
					t.Fatalf("late errors lost: %+v", got.report)
				}

				if status == http.StatusOK && got.report.ErrorsAfterWindow != 0 {
					t.Fatalf("false late errors: %+v", got.report)
				}
			})
		}
	}
}

func TestLateFailuresInvalidateOtherwiseUsableWindow(t *testing.T) {
	for _, mode := range []string{openLabel, closedLabel} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64

			blocked := make(chan struct{}, 20)
			release := make(chan struct{})
			client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				status := http.StatusOK

				if n > 5 {
					blocked <- struct{}{}

					select {
					case <-release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}

					status = http.StatusInternalServerError
				}

				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader("ok")),
					Header:     make(http.Header),
				}, nil
			})}
			c := Config{
				URL:         "http://fixture.invalid",
				Mode:        mode,
				Mix:         modeBalanced,
				Rate:        20,
				Concurrency: 1,
				Duration:    300 * time.Millisecond,
				Timeout:     2 * time.Second,
			}

			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()

			type result struct {
				report Report
				err    error
			}

			done := make(chan result, 1)

			go func() { report, err := Run(ctx, c, client); done <- result{report, err} }()

			select {
			case <-blocked:
			case <-ctx.Done():
				close(release)
				t.Fatal("no late request")
			}

			time.Sleep(2 * c.Duration)
			close(release)

			got := <-done
			if got.err != nil || got.report.Completed == 0 || got.report.Errors != 0 || got.report.ErrorsAfterWindow == 0 ||
				got.report.Valid ||
				got.report.InvalidReason == nil {
				t.Fatalf("late failure lost: %+v %v", got.report, got.err)
			}
		})
	}
}

func TestFailedRequestsAndCancellation(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) }))
	defer s.Close()

	c := Config{
		URL:         s.URL,
		Mode:        openLabel,
		Mix:         "cpu-heavy",
		Rate:        100,
		Concurrency: 2,
		Duration:    200 * time.Millisecond,
		Timeout:     time.Second,
	}

	r, err := Run(context.Background(), c, s.Client())
	if err != nil || r.Valid || r.Errors != r.Completed || r.InvalidReason == nil {
		t.Fatalf("%+v %v", r, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err = Run(ctx, c, s.Client()); err == nil {
		t.Fatal("accepted cancellation")
	}
}

func TestInvalidConfigsAndQuantiles(t *testing.T) {
	c := Config{
		URL:         "http://example.test",
		Mode:        openLabel,
		Mix:         modeBalanced,
		Rate:        math.NaN(),
		Concurrency: 1,
		Duration:    time.Second,
		Timeout:     time.Second,
	}
	if c.Validate() == nil {
		t.Fatal("accepted NaN")
	}

	c.Rate = 1

	c.URL = "http://user:pass@example.test"
	if c.Validate() == nil {
		t.Fatal("accepted credentials")
	}

	l := summarize([]float64{10, 1, 100, 2})
	if l.Min != 1 || l.P50 != 2 || l.P99 != 100 || l.Max != 100 {
		t.Fatalf("%+v", l)
	}
}
