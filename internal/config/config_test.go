package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentConfigDefaultsOutsideRepository(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/k8labs-config-test")
	if got := defaults().Global.AgentConfigDir; got != "/tmp/k8labs-config-test/k8labs/host-agent" {
		t.Fatalf("XDG agent path = %q", got)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if got := defaults().Global.AgentConfigDir; got != "~/.config/k8labs/host-agent" {
		t.Fatalf("default agent path = %q", got)
	}
}

func TestRepositoryAndDiscovery(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	c, path, err := Discover("", filepath.Join(root, "internal", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(root, "k8labs.yaml") || c.DefaultCluster != "k8labs" {
		t.Fatalf("unexpected config %s %+v", path, c)
	}
	if _, ok := c.Clusters["k8labs"]; !ok {
		t.Fatal("cluster missing")
	}
}

func TestRejectInvalid(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{strings.Replace(string(b), "schema_version: 1", "schema_version: 9", 1), strings.Replace(string(b), "    namespace: default", "    unexpected: x", 1), strings.Replace(string(b), "replicas: 1", "replicas: 0", 1), strings.Replace(string(b), "gateway: 192.168.124.1", "gateway: 10.1.1.1", 1)} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}

func TestCacheEnvironmentAppliesOnlyToDefaults(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("K8LABS_CACHE_ROOT", filepath.Join(t.TempDir(), "env"))
	c, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if c.Global.CacheRoot != "~/.cache/k8labs" {
		t.Fatalf("explicit cache changed: %s", c.Global.CacheRoot)
	}
	without := strings.Replace(string(b), "  cache_root: ~/.cache/k8labs\n", "", 1)
	c, err = Parse([]byte(without))
	if err != nil {
		t.Fatal(err)
	}
	if c.Global.CacheRoot != os.Getenv("K8LABS_CACHE_ROOT") {
		t.Fatal(c.Global.CacheRoot)
	}
}

func TestDiscoverPreservesLegacyErrorCategoriesAndAllProblems(t *testing.T) {
	b, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := strings.Replace(string(b), "schema_version: 1", "schema_version: 2", 1)
	data = strings.Replace(data, "default: 600", "default: 0", 1)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = Discover(path, ".")
	want := "configuration error: invalid " + path + "\n  - schema_version 2 is not supported; this build requires 1\n  - global.timeouts.default must be greater than zero"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
	if err := os.WriteFile(path, []byte("clusters: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = Discover(path, ".")
	if err == nil || err.Error() != "configuration error: invalid "+path {
		t.Fatalf("parse error: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _, err = Discover(path, ".")
	if err == nil || err.Error() != "configuration error: failed to read "+path {
		t.Fatalf("read error: %v", err)
	}
}
