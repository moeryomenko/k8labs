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
	if err = os.Mkdir(build, 0700); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(config), "build/k8labs-base.qcow2", filepath.Join(build, "base.qcow2"), 1)
	text = strings.Replace(text, "build/CLOUDHV.fd", filepath.Join(build, "firmware.fd"), 1)
	cfg := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(cfg, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{{"cluster", "list"}, {"cluster", "status"}, {"cluster", "adopt", "foreign"}, {"cluster", "up"}, {"cluster", "down"}, {"cluster", "shutdown"}, {"cluster", "kubeconfig"}, {"snapshot", "list"}, {"snapshot", "verify"}, {"snapshot", "restore"}, {"snapshot", "delete", "2026-10-15T12-00-00Z"}, {"snapshot", "prune"}, {"cache", "verify"}, {"cache", "populate"}, {"cache", "prune"}, {"image", "list"}, {"image", "status"}, {"image", "build"}, {"agent", "status"}, {"agent", "health"}, {"agent", "logs"}, {"agent", "install"}, {"agent", "start"}, {"network", "status"}, {"network", "setup"}, {"network", "teardown"}, {"validate"}, {"validate", "manifests"}}
	if len(cases) != 28 {
		t.Fatal(len(cases))
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			var out, stderr bytes.Buffer
			root := New(&out, &stderr)
			root.SetArgs(append([]string{"--config", cfg, "--quiet", "--json", "--dry-run"}, args...))
			err := root.Execute()
			if err == nil && !json.Valid(out.Bytes()) {
				t.Fatalf("successful response is not JSON: %q", out.String())
			}
			if args[0] == "image" && (args[1] == "list" || args[1] == "status") && err != nil {
				t.Fatalf("image inspection: %v", err)
			}
		})
	}
}
