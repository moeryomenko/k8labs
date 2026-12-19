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

func TestExpandPathUsesLegacyJoiningWithoutCleaning(t *testing.T) {
	home, root := "/home/lab", "/work"

	tests := []struct {
		name, path, want string
	}{
		{"tilde alone", "~", home + "/"},
		{"tilde slash", "~/", home + "/"},
		{"tilde child", "~/cluster.yaml", home + "/cluster.yaml"},
		{"tilde prefix", "~weird", home + "/weird"},
		{"parent components", "capi/../cluster.yaml", root + "/capi/../cluster.yaml"},
		{"absolute uncleaned", "/a/../b", "/a/../b"},
		{"dot relative", "./capi/cluster.yaml", root + "/./capi/cluster.yaml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExpandPath(tc.path, root, home); got != tc.want {
				t.Fatalf("ExpandPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestClusterCAPIObjectNamePreservesExplicitEmpty(t *testing.T) {
	tests := []struct {
		name    string
		insert  bool
		value   string
		want    string
		present bool
	}{
		{name: "absent", want: legacyClusterName},
		{name: "quoted empty", insert: true, value: `""`, want: "", present: true},
		{name: "single quoted empty", insert: true, value: "''", want: "", present: true},
		{name: "named", insert: true, value: `"other"`, want: "other", present: true},
		{name: "null", insert: true, value: legacyNullScalar, want: legacyClusterName},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := legacyMinimalConfig
			if tc.insert {
				body = strings.Replace(
					body,
					"  "+legacyClusterName+":\n",
					"  "+legacyClusterName+":\n    capi_name: "+tc.value+"\n",
					1,
				)
			}

			config, err := Parse([]byte(body))
			if err != nil {
				t.Fatal(err)
			}

			cluster := config.Clusters[legacyClusterName]
			if got := cluster.CAPIObjectName(legacyClusterName); got != tc.want {
				t.Fatalf("CAPIObjectName = %q, want %q", got, tc.want)
			}

			if cluster.capiNamePresent != tc.present {
				t.Fatalf("capiNamePresent = %v, want %v", cluster.capiNamePresent, tc.present)
			}
		})
	}
}

func TestJoinAndParentPath(t *testing.T) {
	for _, tc := range []struct {
		base, path, want string
	}{
		{"", "a", "a"},
		{"base", "", "base/"},
		{"/", "a", "/a"},
		{"/base/", "a", "/base/a"},
		{"base", "/abs", "/abs"},
		{"", "", ""},
	} {
		if got := JoinPath(tc.base, tc.path); got != tc.want {
			t.Errorf("JoinPath(%q, %q) = %q, want %q", tc.base, tc.path, got, tc.want)
		}
	}

	for _, tc := range []struct{ path, want string }{
		{"", ""},
		{"k8labs.yaml", ""},
		{"./k8labs.yaml", "."},
		{"alt/mycfg.yaml", "alt"},
		{"/tmp/k8labs.yaml", "/tmp"},
		{"/k8labs.yaml", "/"},
	} {
		if got := ParentPath(tc.path); got != tc.want {
			t.Errorf("ParentPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestDiscoverNoConfigFormat(t *testing.T) {
	dir := t.TempDir()
	_, _, err := Discover("", dir)

	want := "configuration error: invalid " + dir +
		"\n  - no k8labs.yaml found in " + dir +
		" or any parent directory; pass --config or create one"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestDiscoverSkipsDirectoryNamedConfig(t *testing.T) {
	raw, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "k8labs.yaml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "k8labs.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}

	_, path, err := Discover("", sub)
	if err != nil {
		t.Fatal(err)
	}

	if path != filepath.Join(root, "k8labs.yaml") {
		t.Fatalf("path = %q", path)
	}
}

func TestParseRejectsNonIntegerNumbers(t *testing.T) {
	raw, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, old, new string }{
		{"schema float", "schema_version: 1", "schema_version: 1.5"},
		{"schema null", "schema_version: 1", "schema_version: null"},
		{"timeout float", "default: 600", "default: 600.5"},
		{"concurrency float", "downloads: 4", "downloads: 4.5"},
		{"snapshot retention float", "keep: 3", "keep: 3.5"},
		{"machine cpu float", "cpu: 2", "cpu: 2.5"},
		{"worker replicas float", "replicas: 1", "replicas: 1.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(string(raw), tc.old, tc.new, 1)
			if mutated == string(raw) {
				t.Fatalf("fixture %q not found", tc.old)
			}

			if _, err := Parse([]byte(mutated)); err == nil {
				t.Fatal("non-integer configuration accepted")
			}
		})
	}
}
