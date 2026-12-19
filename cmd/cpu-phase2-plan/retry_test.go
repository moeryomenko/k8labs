package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRetrySelectsLatestFailedAndIncomplete(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		return p
	}
	a := write(
		"old.json",
		`{"experiment_id":"old","workload_name":"cpu-bound-guaranteed","end_time":"2026-01-01T00:00:00Z","workload_exit_code":0,"cgroup_samples":[{}]}`,
	)
	b := write(
		"new.json",
		`{"experiment_id":"new","workload_name":"cpu-bound-guaranteed","end_time":"2026-01-01T00:01:00Z","workload_exit_code":2,"cgroup_samples":[{}]}`,
	)
	c := write(
		"short.json",
		`{"experiment_id":"short","workload_name":"io-bound-guaranteed","end_time":"2026-01-01T00:00:00Z","workload_exit_code":0,"cgroup_samples":[]}`,
	)
	args := make([]string, 0, 10)
	args = append(
		args,
		manifestDirFlag,
		"../../research/cpu-limits/phase2/workloads",
		evidenceFlag,
		a,
		evidenceFlag,
		b,
		evidenceFlag,
		c,
	)

	var out bytes.Buffer
	if err := retry(args, &out); err != nil {
		t.Fatal(err)
	}

	var got struct {
		Choices   []retryChoice `json:"choices"`
		Workloads []workload    `json:"workloads"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Choices) != 2 ||
		got.Choices[0].EvidenceID != "new" ||
		got.Choices[0].Reason != "workload failed" ||
		got.Choices[1].Reason != "insufficient samples" ||
		len(got.Workloads) != 2 {
		t.Fatalf("retry: %+v %v", got, err)
	}

	out.Reset()

	if err := retry(append(args, evidenceFlag, b), &out); err == nil || out.Len() != 0 {
		t.Fatal("duplicate evidence accepted")
	}
}
