package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCacheOfflineCLIWarmAndJSON(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	config, err := os.ReadFile(filepath.Join(repo, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "lock.yaml")
	data := []byte("artifact")
	h := sha256.Sum256(data)
	lock := fmt.Sprintf(
		"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
		h,
	)
	if err = os.WriteFile(lockPath, []byte(lock), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(config), "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)
	cfgPath := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(dir, "mirror")
	if err = os.MkdirAll(filepath.Join(mirror, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(mirror, "files", "a"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(dir, "isolated")
	run := func(args ...string) (map[string]any, error) {
		var out bytes.Buffer
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.SetOut(&out)
		root.SetErr(&out)
		Register(root)
		root.SetArgs(append([]string{quietFlag, jsonFlag, configFlag, cfgPath}, args...))
		err := root.Execute()
		if err != nil {
			return nil, err
		}
		var v map[string]any
		if err = json.Unmarshal(out.Bytes(), &v); err != nil {
			t.Fatalf("invalid JSON %q: %v", out.String(), err)
		}
		return v, nil
	}
	base := []string{commandCache, "populate", isolatedRootFlag, rootPath}
	if _, err = run(base...); err == nil {
		t.Fatal("cold no mirror accepted")
	}
	if _, err = os.Stat(rootPath); !os.IsNotExist(err) {
		t.Fatal("cold failure changed root")
	}
	preview := append([]string{dryRunFlag}, append(append([]string{}, base...), "--source-dir", mirror)...)
	v, err := run(preview...)
	if err != nil || v["dry_run"] != true || v["reused"] != false || v["mutation"] != false {
		t.Fatalf("preview %v %v", v, err)
	}
	if _, err = os.Stat(rootPath); !os.IsNotExist(err) {
		t.Fatal("preview mutated root")
	}
	if v, err = run(append(append([]string{}, base...), "--source-dir", mirror)...); err != nil || v["ready"] != true {
		t.Fatalf("populate %v %v", v, err)
	}
	if err = os.RemoveAll(mirror); err != nil {
		t.Fatal(err)
	}
	if v, err = run(base...); err != nil || v["ready"] != true {
		t.Fatalf("warm %v %v", v, err)
	}
	if v, err = run(append([]string{dryRunFlag}, base...)...); err != nil || v["reused"] != true {
		t.Fatalf("warm preview %v %v", v, err)
	}
	for _, dry := range []bool{false, true} {
		args := []string{commandCache, "prune", isolatedRootFlag, rootPath}
		if dry {
			args = append([]string{dryRunFlag}, args...)
		}
		v, err = run(args...)
		if err != nil || v["dry_run"] != dry {
			t.Fatalf("prune %v %v", v, err)
		}
		if _, ok := v["generations"].([]any); !ok {
			t.Fatalf("prune generations %v", v)
		}
	}
}
