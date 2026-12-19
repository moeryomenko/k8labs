package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyDryRunJSONSuccessIsAlwaysJSON(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)

	config, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	build := filepath.Join(dir, "build")
	if err = os.Mkdir(build, 0o700); err != nil {
		t.Fatal(err)
	}

	text := strings.Replace(string(config), "build/k8labs-base.qcow2", filepath.Join(build, "base.qcow2"), 1)
	text = strings.Replace(text, "build/CLOUDHV.fd", filepath.Join(build, "firmware.fd"), 1)

	cfg := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := [][]string{
		{commandCluster, commandList},
		{commandCluster, commandStatus},
		{commandCluster, "adopt", "foreign"},
		{commandCluster, "up"},
		{commandCluster, "down"},
		{commandCluster, "shutdown"},
		{commandCluster, "kubeconfig"},
		{commandSnapshot, commandList},
		{commandSnapshot, "verify"},
		{commandSnapshot, "restore"},
		{commandSnapshot, "delete", "2026-10-15T12-00-00Z"},
		{commandSnapshot, pruneCommand},
		{commandCache, "verify"},
		{commandCache, "populate"},
		{commandCache, pruneCommand},
		{commandImage, commandList},
		{commandImage, commandStatus},
		{commandImage, "build"},
		{commandAgent, commandStatus},
		{commandAgent, "health"},
		{commandAgent, "logs"},
		{commandAgent, "install"},
		{commandAgent, "start"},
		{networkCommand, commandStatus},
		{networkCommand, "setup"},
		{networkCommand, "teardown"},
		{"validate"},
		{"validate", "manifests"},
	}
	if len(cases) != 28 {
		t.Fatal(len(cases))
	}

	for _, args := range cases {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			var out, stderr bytes.Buffer

			root := New(&out, &stderr)
			root.SetArgs(append([]string{"--config", cfg, "--quiet", "--json", dryRunFlag}, args...))

			err := root.Execute()
			if err == nil && !json.Valid(out.Bytes()) {
				t.Fatalf("successful response is not JSON: %q", out.String())
			}

			if args[0] == commandImage && (args[1] == commandList || args[1] == commandStatus) && err != nil {
				t.Fatalf("image inspection: %v", err)
			}
		})
	}
}
