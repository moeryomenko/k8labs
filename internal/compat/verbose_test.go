package compat

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func debugTestCommand(t *testing.T, args ...string) (*cobra.Command, *bytes.Buffer) {
	t.Helper()

	var stderr bytes.Buffer

	cmd := &cobra.Command{Use: labName}
	cmd.SetErr(&stderr)
	cmd.Flags().Bool("quiet", false, "")
	cmd.Flags().CountP("verbose", "v", "")
	cmd.Flags().Bool(jsonFormat, false, "")

	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}

	return cmd, &stderr
}

func TestDebugConfigAndLockLoads(t *testing.T) {
	const (
		configPath = "/tmp/k8labs.yaml"
		lockPath   = "/tmp/versions.lock.yaml"
	)

	for _, tc := range []struct {
		name      string
		args      []string
		wantDebug bool
	}{
		{"verbose", []string{"--verbose"}, true},
		{"trace", []string{"-vv"}, true},
		{"default", nil, false},
		{"quiet", []string{"--quiet", "--verbose"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, stderr := debugTestCommand(t, tc.args...)

			debugConfigLoaded(cmd, configPath, 2)
			debugLockLoaded(cmd, lockPath, 3, 4)

			if !tc.wantDebug {
				if stderr.Len() != 0 {
					t.Fatalf("unexpected debug output: %q", stderr.String())
				}

				return
			}

			for _, want := range []string{
				"DEBUG loaded k8labs configuration config=" + configPath + " clusters=2\n",
				"DEBUG loaded dependency lock lock=" + lockPath + " artifacts=3 oci_images=4\n",
			} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want %q", stderr.String(), want)
				}
			}
		})
	}
}

func TestDebugConfigAndLockLoadsEmitJSONEvents(t *testing.T) {
	cmd, stderr := debugTestCommand(t, "--verbose", "--json")

	debugConfigLoaded(cmd, "/tmp/k8labs.yaml", 2)
	debugLockLoaded(cmd, "/tmp/versions.lock.yaml", 3, 4)

	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %q", stderr.String())
	}

	var config, lock struct {
		Level  string `json:"level"`
		Target string `json:"target"`
		Fields struct {
			Message   string `json:"message"`
			Config    string `json:"config"`
			Clusters  int    `json:"clusters"`
			Lock      string `json:"lock"`
			Artifacts int    `json:"artifacts"`
			OCIImages int    `json:"oci_images"`
		} `json:"fields"`
	}

	if err := json.Unmarshal([]byte(lines[0]), &config); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal([]byte(lines[1]), &lock); err != nil {
		t.Fatal(err)
	}

	if config.Level != debugLevel || config.Target != "k8labs_core::config" ||
		config.Fields.Message != "loaded k8labs configuration" || config.Fields.Clusters != 2 {
		t.Fatalf("config event = %+v", config)
	}

	if lock.Level != debugLevel || lock.Target != "k8labs_core::lock" ||
		lock.Fields.Message != "loaded dependency lock" || lock.Fields.Artifacts != 3 ||
		lock.Fields.OCIImages != 4 {
		t.Fatalf("lock event = %+v", lock)
	}
}
