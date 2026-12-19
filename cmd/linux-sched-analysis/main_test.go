package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pilot = "block_id,scheduler,workload,metric,value,direction\nb1,eevdf,http,throughput_rps,100,higher-is-better\nb2,eevdf,http,throughput_rps,101,higher-is-better\nb3,eevdf,http,throughput_rps,99,higher-is-better\nb1,scx_lavd,http,throughput_rps,120,higher-is-better\nb2,scx_lavd,http,throughput_rps,118,higher-is-better\nb3,scx_lavd,http,throughput_rps,123,higher-is-better\n"

func TestHistoricalGolden(t *testing.T) {
	g, err := parse([]byte(pilot))
	if err != nil {
		t.Fatal(err)
	}

	v, s, err := analyze(g, nil)
	if err != nil || len(s) != 0 || len(v) != 1 {
		t.Fatal(v, s, err)
	}

	x := v[0]
	if x.Ratio != 1.203198 || *x.Low != 1.117084 || *x.High != 1.295952 || *x.BootLow != 1.168317 ||
		*x.BootHigh != 1.242424 ||
		x.Decision != "inconclusive" {
		t.Fatalf("%+v", x)
	}

	v, _, err = analyze(g, map[[2]string]int{{httpWorkload, throughputRPSField}: 12})
	if err != nil || v[0].Decision != "incomplete" || v[0].Low != nil {
		t.Fatal(v, err)
	}
}

func TestDirectionsAndSafety(t *testing.T) {
	for _, tc := range []struct {
		metric, workload string
		value            int
		want             string
	}{{throughputRPSField, httpWorkload, 120, improvementLabel}, {fieldLatencyP99Ms, httpWorkload, 75, improvementLabel}, {throughputRPSField, httpWorkload, 80, "regression"}, {fieldLatencyP99Ms, "mixed-http-ffmpeg", 40, "descriptive"}} {
		var b strings.Builder
		b.WriteString("block_id,scheduler,workload,metric,value\n")

		for i := 1; i <= 3; i++ {
			fmt.Fprintf(
				&b,
				"b%d,eevdf,%s,%s,100\nb%d,lavd,%s,%s,%d\n",
				i,
				tc.workload,
				tc.metric,
				i,
				tc.workload,
				tc.metric,
				tc.value,
			)
		}

		g, err := parse([]byte(b.String()))
		if err != nil {
			t.Fatal(err)
		}

		v, _, err := analyze(g, nil)
		if err != nil || len(v) != 1 || v[0].Decision != tc.want {
			t.Fatal(v, err)
		}
	}

	if _, err := parse([]byte(pilot + "b1,eevdf,http,throughput_rps,100,higher-is-better\n")); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestCLI(t *testing.T) {
	d := t.TempDir()

	in := filepath.Join(d, "blocks.csv")
	if err := os.WriteFile(in, []byte(pilot), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--blocks", in, "--output-dir", filepath.Join(d, "out")}, &out); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"summary.csv", "summary.json"} {
		data, err := os.ReadFile(filepath.Join(d, "out", p))
		if err != nil || !strings.Contains(string(data), "historical-unverified") {
			t.Fatal(p, err)
		}
	}
}

func TestFrozenCounts(t *testing.T) {
	good := `{"schema_version":1,"scenarios":[{"scenario":"http","metric":"m","confirmatory_blocks":12},{"scenario":"mixed","metric":"m","descriptive":true,"confirmatory_blocks":null}]}`

	r, err := requiredCounts([]byte(good))
	if err != nil || r[[2]string{httpWorkload, "m"}] != 12 {
		t.Fatal(r, err)
	}

	for _, bad := range []string{`{}`, `{"schema_version":1,"scenarios":[{"scenario":"http","metric":"m","confirmatory_blocks":null}]}`, `{"schema_version":1,"scenarios":[{"scenario":"http","metric":"m","confirmatory_blocks":-1}]}`} {
		if _, err := requiredCounts([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestSkipHolmAndDirection(t *testing.T) {
	for _, tc := range []struct {
		data, reason string
		shared       int
	}{
		{"block_id,scheduler,workload,metric,value\nb1,lavd,http,m,1\nb2,lavd,http,m,1\nb3,lavd,http,m,1\n", "no control arm", 0},
		{"block_id,scheduler,workload,metric,value\nb1,eevdf,http,m,1\nb2,eevdf,http,m,1\nb1,lavd,http,m,1\nb2,lavd,http,m,1\n", "fewer than 3 paired blocks", 2},
	} {
		g, err := parse([]byte(tc.data))
		if err != nil {
			t.Fatal(err)
		}

		v, s, err := analyze(g, nil)
		if err != nil || len(v) != 0 || len(s) != 1 || s[0]["reason"] != tc.reason {
			t.Fatal(v, s, err)
		}

		if tc.shared > 0 && s[0]["shared_blocks"] != tc.shared {
			t.Fatal(s)
		}
	}

	weak := "block_id,scheduler,workload,metric,value\nb1,eevdf,w1,m,100\nb2,eevdf,w1,m,100\nb3,eevdf,w1,m,100\nb1,bpfland,w1,m,106\nb2,bpfland,w1,m,107.2\nb3,bpfland,w1,m,104.7\n"

	g, err := parse([]byte(weak))
	if err != nil {
		t.Fatal(err)
	}

	v, _, err := analyze(g, nil)
	if err != nil || v[0].Decision != "inconclusive" {
		t.Fatal(v, err)
	}

	if _, err = parse([]byte(strings.Replace(pilot, ",100,", ",0,", 1))); err == nil {
		t.Fatal("accepted zero")
	}

	if _, err = parse([]byte(strings.ReplaceAll(pilot, "higher-is-better", "sideways"))); err == nil {
		t.Fatal("accepted invalid direction")
	}
}

func TestHistoricalLatencyGolden(t *testing.T) {
	var b strings.Builder
	b.WriteString("block_id,scheduler,workload,metric,value,direction\n")

	for arm, values := range map[string][]int{"eevdf": {100, 97, 103, 101, 98, 102}, "scx_lavd": {70, 75, 72, 76, 71, 74}, "scx_bpfland": {95, 98, 102, 97, 100, 99}} {
		for i, v := range values {
			fmt.Fprintf(&b, "b%d,%s,postgres,latency_p99_ms,%d,lower-is-better\n", i+1, arm, v)
		}
	}

	g, err := parse([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}

	v, _, err := analyze(g, nil)
	if err != nil || len(v) != 2 {
		t.Fatal(v, err)
	}

	if v[0].Ratio != 1.016951 || *v[0].Low != .986992 || *v[0].High != 1.04782 || *v[0].BootLow != .995041 ||
		*v[0].BootHigh != 1.037869 ||
		v[0].Decision != "equivalent" {
		t.Fatal(v[0])
	}

	if v[1].Ratio != 1.37244 || *v[1].Low != 1.316291 || *v[1].High != 1.430985 || *v[1].BootLow != 1.333098 ||
		*v[1].BootHigh != 1.412443 ||
		v[1].Decision != improvementLabel {
		t.Fatal(v[1])
	}
}
