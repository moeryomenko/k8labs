package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
)

func TestSyntheticParity(t *testing.T) {
	raw := syntheticgen.LinuxRows(true, false)

	r := make([]analysis.FactorialRow, 0, len(raw))
	for _, v := range raw {
		r = append(
			r,
			analysis.FactorialRow{
				Block:     v["block_id"],
				Workload:  v[workloadLabel],
				Metric:    v[fieldMetric],
				Scheduler: v[schedulerLabel],
				Policy:    v["policy"],
				Direction: v["direction"],
				Value:     v["value"],
			},
		)
	}

	want, err := analysis.AnalyzeFactorial(r)
	if err != nil {
		t.Fatal(err)
	}

	got, err := analysis.AnalyzeHistoricalFactorial(r, nil)
	if err != nil {
		t.Fatal(err)
	}

	a, _ := json.Marshal(want)

	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		t.Fatal("historical and synthetic reducers differ")
	}

	got, err = analysis.AnalyzeHistoricalFactorial(r, map[[2]string]int{{"http", "throughput_ops"}: 12})
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range got.Verdicts {
		if v.Workload == "http" && v.Metric == "throughput_ops" && v.Decision != "incomplete" {
			t.Fatal(v)
		}
	}
}

func TestLegacySinglePolicy(t *testing.T) {
	var b strings.Builder
	b.WriteString("block_id,scheduler,workload,metric,value\n")

	for i := 1; i <= 3; i++ {
		fmt.Fprintf(&b, "b%d,eevdf,http,tps,100\nb%d,lavd,http,tps,120\n", i, i)
	}

	input, err := rows([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}

	result, err := analysis.AnalyzeHistoricalFactorial(input, nil)
	if err != nil || len(result.Verdicts) != 1 || result.Verdicts[0].Decision != "improvement" ||
		result.Verdicts[0].Policy != "" {
		t.Fatal(result, err)
	}

	result, err = analysis.AnalyzeHistoricalFactorial(input[:3], nil)
	if err != nil || len(result.Verdicts) != 0 || len(result.Skipped) != 1 {
		t.Fatal(result, err)
	}
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "blocks.csv")

	var b strings.Builder
	b.WriteString("block_id,scheduler,workload,metric,value,policy\n")

	for i := 1; i <= 3; i++ {
		fmt.Fprintf(&b, "b%d,eevdf,http,tps,100,unlimited\nb%d,scx_lavd,http,tps,120,unlimited\n", i, i)
	}

	if err := os.WriteFile(in, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--blocks", in, "--output-dir", filepath.Join(dir, "out")}, &out); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"summary.csv", "summary.json"} {
		data, err := os.ReadFile(filepath.Join(dir, "out", name))
		if err != nil || !strings.Contains(string(data), "historical-unverified") {
			t.Fatal(name, err)
		}
	}

	sample := filepath.Join(dir, "sample.json")
	if err := os.WriteFile(sample, []byte(`{"schema_version":1,"scenarios":[{"scenario":"http","metric":"tps","confirmatory_blocks":12}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"--blocks", in, "--output-dir", filepath.Join(dir, "out"), "--sample-size", sample}, &out); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "out", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var result struct {
		Verdicts []map[string]any `json:"verdicts"`
	}
	if err = json.Unmarshal(data, &result); err != nil || len(result.Verdicts) != 1 ||
		result.Verdicts[0]["decision"] != "incomplete" ||
		result.Verdicts[0]["ci_low"] != nil {
		t.Fatal(string(data), err)
	}
}

func TestHistoricalLimitedGolden(t *testing.T) {
	input := []byte(
		"block_id,scheduler,workload,metric,value,direction,policy\nb1,eevdf,http,throughput_rps,100,higher-is-better,limited\nb2,eevdf,http,throughput_rps,101,higher-is-better,limited\nb3,eevdf,http,throughput_rps,99,higher-is-better,limited\nb1,scx_lavd,http,throughput_rps,120,higher-is-better,limited\nb2,scx_lavd,http,throughput_rps,118,higher-is-better,limited\nb3,scx_lavd,http,throughput_rps,123,higher-is-better,limited\n",
	)

	r, err := rows(input)
	if err != nil {
		t.Fatal(err)
	}

	got, err := analysis.AnalyzeHistoricalFactorial(r, nil)
	if err != nil || len(got.Verdicts) != 1 {
		t.Fatal(got, err)
	}

	v := got.Verdicts[0]
	if r6(v.Ratio) != 1.203198 || r6(v.CILow) != 1.117084 || r6(v.CIHigh) != 1.295952 || r6(v.BootstrapLow) != 1.168317 ||
		r6(v.BootstrapHigh) != 1.242424 ||
		v.Decision != "inconclusive" ||
		v.Policy != "limited" ||
		v.Contrast != "performance" {
		t.Fatal(v)
	}
}
