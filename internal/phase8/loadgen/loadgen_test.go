package loadgen

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestModesAndRequestIdentity(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/work" || r.Header.Get("X-Workload-Mix") != "balanced" || r.Header.Get("X-Request-Id") == "" {
			http.Error(w, "bad", 400)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer s.Close()
	for _, mode := range []string{"open", "closed"} {
		t.Run(mode, func(t *testing.T) {
			c := Config{URL: s.URL, Mode: mode, Mix: "balanced", Rate: 100, Concurrency: 2, Duration: 200 * time.Millisecond, Warmup: 20 * time.Millisecond, Timeout: time.Second}
			report, err := Run(context.Background(), c, s.Client())
			if err != nil || !report.Valid || report.Completed == 0 || report.Errors != 0 || report.LatencyMS.Min < 1 {
				t.Fatalf("%+v %v", report, err)
			}
		})
	}
}
func TestFailedRequestsAndCancellation(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) }))
	defer s.Close()
	c := Config{URL: s.URL, Mode: "open", Mix: "cpu-heavy", Rate: 100, Concurrency: 2, Duration: 200 * time.Millisecond, Timeout: time.Second}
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
	c := Config{URL: "http://example.test", Mode: "open", Mix: "balanced", Rate: math.NaN(), Concurrency: 1, Duration: time.Second, Timeout: time.Second}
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
