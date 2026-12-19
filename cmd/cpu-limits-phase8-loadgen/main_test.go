package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandWritesReportAndRefusesOverwrite(t *testing.T) {
	s := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
	)
	defer s.Close()

	output := filepath.Join(t.TempDir(), "report.json")
	args := []string{
		"--url",
		s.URL,
		"--mode",
		"open",
		"--rate",
		"10",
		"--duration-secs",
		"1",
		"--warmup-secs",
		"0",
		"--output",
		output,
	}

	var stdout, stderr bytes.Buffer
	if status := run(context.Background(), args, &stdout, &stderr); status != 0 {
		t.Fatalf("status %d: %s", status, stderr.String())
	}

	data, err := os.ReadFile(output)
	if err != nil || !strings.Contains(string(data), `"valid": true`) {
		t.Fatalf("%s %v", data, err)
	}

	var report map[string]json.RawMessage
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"completed", "errors", "achieved_rate_rps", "error_ratio", "completed_after_window", "errors_after_window"} {
		if _, ok := report[key]; !ok {
			t.Fatalf("missing report field %s", key)
		}
	}

	if status := run(context.Background(), args, &stdout, &stderr); status != 1 {
		t.Fatalf("overwrite status %d", status)
	}
}

func TestCompiledCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	binary := filepath.Join(t.TempDir(), "loadgen")

	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, output)
	}

	s := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
	)
	defer s.Close()

	cmd := exec.CommandContext(
		ctx,
		binary,
		"--url",
		s.URL,
		"--mode",
		"closed",
		"--duration-secs",
		"1",
		"--warmup-secs",
		"0",
		"--concurrency",
		"1",
	)

	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), `"mode": "closed"`) ||
		!strings.Contains(string(output), `"valid": true`) {
		t.Fatalf("command: %v: %s", err, output)
	}
}

func TestCommandRejectsBadArguments(t *testing.T) {
	for _, value := range []string{"-1", "0", "86401", "18446744074"} {
		var out, errout bytes.Buffer

		args := []string{"--url", "http://example.test", "--duration-secs", value}
		if status := run(context.Background(), args, &out, &errout); status != 2 ||
			!strings.Contains(errout.String(), "invalid flags or duration") {
			t.Fatalf("duration %s: status %d stderr %q", value, status, errout.String())
		}
	}
}
