package main

import (
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBinaryUsageAndOperationalExitCodes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "k8labs")

	build := exec.Command("go", "build", "-o", bin, ".")
	if out, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, out)
	}

	help, err := exec.Command(bin, "--help").Output()
	if err != nil || !strings.Contains(string(help), "k8labs [flags]") || strings.Contains(string(help), "k8labs-go") {
		t.Fatalf("help: %s %v", help, err)
	}

	version, err := exec.Command(bin, "--version").Output()

	var manifest map[string]any
	if err != nil || json.Unmarshal(version, &manifest) != nil || manifest["release"] == nil {
		t.Fatalf("version: %s %v", version, err)
	}

	for _, tc := range []struct {
		args   []string
		code   int
		prefix string
	}{{
		[]string{},
		2,
		"Usage:",
	}, {
		[]string{"unknown"},
		2,
		"unknown command",
	}, {
		[]string{"cluster", "unknown"},
		2,
		"unknown command",
	}, {
		[]string{"--quiet", "--verbose", "validate"},
		2,
		"the argument '--quiet' cannot be used with '--verbose'",
	}, {
		[]string{"experiment", "list", "--invalid"},
		2,
		"unknown flag",
	}, {
		[]string{"experiment", "replay", "--plan", "missing", "--fixture", "missing"},
		1,
		"error:",
	}} {
		cmd := exec.Command(bin, tc.args...)
		out, e := cmd.CombinedOutput()
		exit := &exec.ExitError{}

		ok := errors.As(e, &exit)
		if !ok || exit.ExitCode() != tc.code || !strings.HasPrefix(string(out), tc.prefix) {
			t.Fatalf("%v: status=%v output=%q", tc.args, e, out)
		}
	}
}
