package cpulimitsworkload

import "testing"

func TestParseLoad(t *testing.T) {
	tests := []struct {
		name, source, text string
		want               map[string]Measurement
	}{
		{
			"named",
			workloadWrk2,
			"50% 1250us\n99% 4.5ms\nRequests/sec: 1234.56\n",
			map[string]Measurement{
				"requests_per_second": {1234.56, "requests/s"},
				"latency_p50_ms":      {1.25, "ms"},
				"latency_p99_ms":      {4.5, "ms"},
			},
		},
		{
			"histogram",
			workloadWrk2,
			"0.500 0.500000 500 2.00\n1.250 0.990000 990 100.00\nRequests/sec: 400.25\n",
			map[string]Measurement{
				"requests_per_second": {400.25, "requests/s"},
				"latency_p50_ms":      {.5, "ms"},
				"latency_p99_ms":      {1.25, "ms"},
			},
		},
		{
			"inline",
			workloadStressNg,
			"matrix: 1234.50 bogo ops/s",
			map[string]Measurement{"bogo_ops_per_second": {1234.5, "ops/s"}},
		},
		{
			"table",
			workloadStressNg,
			"stress-ng: info: [1] cpu 1938 8.00 7.47 0.00 242.20 259.44\n",
			map[string]Measurement{"bogo_ops_per_second": {242.2, "ops/s"}},
		},
		{
			"last fps",
			"ffmpeg",
			"frame=10 fps=20.0\nframe=20 fps=25.5\n",
			map[string]Measurement{"frames_per_second": {25.5, "frames/s"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseLoad(tt.source, tt.text)
			if err != nil {
				t.Fatal(err)
			}

			if len(got) != len(tt.want) {
				t.Fatalf("got %v", got)
			}

			for key, want := range tt.want {
				if got[key] != want {
					t.Fatalf("%s got %v want %v", key, got[key], want)
				}
			}
		})
	}

	for _, tt := range []struct{ source, text string }{{workloadWrk2, "Requests/sec: 10\n50% 1ms\n"}, {workloadWrk2, "0.5 0.5 10 2\nRequests/sec: 10\n"}, {workloadWrk2, "1.0 0.5 10 2\n0.5 0.99 20 100\nRequests/sec: 10\n"}, {workloadStressNg, "no values"}, {"ffmpeg", "fps=.."}, {invalidInput, ""}} {
		if _, err := ParseLoad(tt.source, tt.text); err == nil {
			t.Fatalf("accepted %q %q", tt.source, tt.text)
		}
	}
}
