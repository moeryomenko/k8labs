package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
)

func TestOfflineMetrics(t *testing.T) {
	dir := t.TempDir()

	p := filepath.Join(dir, "raw")
	if err := os.WriteFile(p, []byte("tps = 2490.123456 (without initial connection time)\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--metric-command", "pgbench-tps", "--raw", p, "--duration-s", "180", "--json"}, &out); err != nil ||
		!strings.Contains(out.String(), "2490.123456") {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{"--metric-command", "unknown", "--raw", p, "--duration-s", "180"}, &out); err == nil {
		t.Fatal("unknown metric accepted")
	}
}

func TestLegacyMetricExamples(t *testing.T) {
	cases := []struct {
		source, text           string
		duration, warmup, want float64
	}{
		{"wrk2-p99-ms", " 99.000%    4.25ms\n", 180, 0, 4.25},
		{"pgbench-tps", "tps = 2490.123456 (without initial connection time)\n", 180, 0, 2490.123456},
		{"ffmpeg-fps", "frame=  120 fps= 30 q=28.0\nframe= 5400 fps= 30 q=28.0\n", 180, 0, 30},
		{"stress-ng-bogo", "stress-ng: info:  [1] cpu 79119 180.00 330.43 0.03 439.55 239.42\n", 180, 0, 439.55},
		// Historical Python returned 7932 by counting the 8.18s sample. Only
		// the 1.00s sample falls in the measured interval ending at 1.25s.
		{
			"ffmpeg-fps-window",
			"frame= 354 fps=0.0 elapsed=0:00:00.50 frame= 639 fps=639 elapsed=0:00:01.00 frame= 4320 fps=528 elapsed=0:00:08.18",
			.5,
			.75,
			570,
		},
	}
	for _, tc := range cases {
		got, err := collector.ParseMetric(tc.source, tc.text, tc.duration, tc.warmup)
		if err != nil || got.Value != tc.want {
			t.Errorf("%s: %v %v", tc.source, got, err)
		}
	}

	if got, err := collector.ParseReportedFPS("frame= 120 fps= 30 q=28.0\nframe= 5400 fps= 31 q=28.0\n"); err != nil ||
		got != 31 {
		t.Fatal(got, err)
	}

	for _, text := range []string{"frame= 354 elapsed=0:00:00.50 frame= 639 elapsed=0:00:01.00", "frame= 639 elapsed=0:00:01.00 frame= 4320 elapsed=0:00:08.18"} {
		if _, err := collector.ParseMetric("ffmpeg-fps-window", text, .5, .75); err == nil {
			t.Fatal("accepted incomplete boundary coverage")
		}
	}
}
