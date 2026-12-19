package compat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cache"
)

type compatCacheFixture struct {
	dir      string
	lockPath string
	mirror   string
	root     string
	lock     []byte
}

func newCompatCacheFixture(t *testing.T, tag string) compatCacheFixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	data := []byte("artifact")
	sum := sha256.Sum256(data)
	lock := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: %s\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
			tag,
			sum,
		),
	)
	lockPath := filepath.Join(dir, "lock.yaml")
	if err := os.WriteFile(lockPath, lock, 0o600); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(dir, "mirror")
	writeCompatFile(t, filepath.Join(mirror, "files", "a"), string(data))
	return compatCacheFixture{
		dir:      dir,
		lockPath: lockPath,
		mirror:   mirror,
		root:     filepath.Join(dir, "isolated"),
		lock:     lock,
	}
}

func (f compatCacheFixture) config(t *testing.T, name, cacheRoot string) string {
	t.Helper()
	text := compatBaseConfig(t)
	text = strings.Replace(text, "lock_file: versions.lock.yaml", "lock_file: "+f.lockPath, 1)
	if cacheRoot != "" {
		text = strings.Replace(text, "cache_root: ~/.cache/k8labs", "cache_root: "+cacheRoot, 1)
	}
	return writeCompatConfig(t, f.dir, name, text)
}

func TestCacheCLIRequiresIsolatedRootAndRefusesForce(t *testing.T) {
	fixture := newCompatCacheFixture(t, "a")
	cfg := fixture.config(t, "config.yaml", "")
	run := func(args ...string) (string, string, error) {
		return executeCompatCLI(append([]string{quietFlag, configFlag, cfg}, args...)...)
	}
	for _, verb := range []string{cachePopulateCommand, "prune"} {
		if _, _, err := run(commandCache, verb); err == nil || !strings.Contains(err.Error(), isolatedRootFlag) {
			t.Fatalf("%s without isolated root: %v", verb, err)
		}
	}
	if _, err := os.Lstat(fixture.root); !os.IsNotExist(err) {
		t.Fatalf("rejected cache command created root: %v", err)
	}
	if _, _, err := run(commandCache, cachePopulateCommand, isolatedRootFlag, fixture.root, "--source-dir", fixture.mirror, "--force"); err == nil ||
		!strings.Contains(err.Error(), "force replacement") {
		t.Fatalf("force accepted: %v", err)
	}
	if _, err := os.Lstat(fixture.root); !os.IsNotExist(err) {
		t.Fatalf("force refusal changed root: %v", err)
	}
	active := filepath.Join(fixture.dir, ".cache", "k8labs")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(fixture.dir, "alias")
	if err := os.Symlink(active, alias); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{active, alias} {
		if _, _, err := run(commandCache, cachePopulateCommand, isolatedRootFlag, root, "--source-dir", fixture.mirror); err == nil ||
			!strings.Contains(err.Error(), "overlaps configured active cache") {
			t.Fatalf("overlap accepted for %s: %v", root, err)
		}
	}
	entries, err := os.ReadDir(active)
	if err != nil || len(entries) != 0 {
		t.Fatalf("overlap refusal mutated active cache: %v %v", entries, err)
	}
	missingLock := filepath.Join(fixture.dir, "missing-lock.yaml")
	missingCfg := strings.Replace(
		compatBaseConfig(t),
		"lock_file: versions.lock.yaml",
		"lock_file: "+missingLock,
		1,
	)
	configPath := writeCompatConfig(t, fixture.dir, "missing-config.yaml", missingCfg)
	if _, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		configPath,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
		"--source-dir",
		fixture.mirror,
	); err == nil {
		t.Fatal("missing lock accepted")
	}
	if _, err := os.Lstat(fixture.root); !os.IsNotExist(err) {
		t.Fatalf("missing lock changed root: %v", err)
	}
}

func TestCacheCLIJSONAndWarmOfflineTextOutputs(t *testing.T) {
	fixture := newCompatCacheFixture(t, "a")
	populateCfg := fixture.config(t, "populate.yaml", "")
	verifyCfg := fixture.config(t, "verify.yaml", fixture.root)
	stdout, stderr, err := executeCompatCLI(
		quietFlag,
		configFlag,
		populateCfg,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
		"--source-dir",
		fixture.mirror,
	)
	inv, invErr := cache.ReadInventory(fixture.lock)
	if invErr != nil {
		t.Fatal(invErr)
	}
	generation := inv.Directory(fixture.root)
	if err != nil || stdout != "artifact cache ready: "+generation+"\n" || stderr != "" {
		t.Fatalf("populate text stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if err := os.RemoveAll(fixture.mirror); err != nil {
		t.Fatal(err)
	}
	before := compatTreeState(t, fixture.root)
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		populateCfg,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
	)
	if err != nil || stdout != "artifact cache ready: "+generation+"\n" {
		t.Fatalf("warm offline text stdout=%q err=%v", stdout, err)
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		populateCfg,
		dryRunFlag,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
	)
	if err != nil || stdout != "verified existing cache: "+generation+"\n" {
		t.Fatalf("warm dry text stdout=%q err=%v", stdout, err)
	}
	if after := compatTreeState(t, fixture.root); !reflect.DeepEqual(before, after) {
		t.Fatal("warm reuse mutated the generation")
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		populateCfg,
		commandCache,
		cachePopulateCommand,
		isolatedRootFlag,
		fixture.root,
	)
	var populateReport map[string]any
	if err != nil || json.Unmarshal([]byte(stdout), &populateReport) != nil || populateReport["ready"] != true {
		t.Fatalf("warm offline JSON stdout=%q err=%v", stdout, err)
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		verifyCfg,
		commandCache,
		verifyCommand,
	)
	wantText := fmt.Sprintf(
		"artifact cache ready: %s\n  lock %s pins 1 artifact(s) and 0 OCI image(s)\n",
		generation,
		inv.Digest,
	)
	if err != nil || stdout != wantText {
		t.Fatalf("verify text stdout=%q err=%v", stdout, err)
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		verifyCfg,
		commandCache,
		verifyCommand,
	)
	var verifyReport struct {
		OK       bool     `json:"ok"`
		Problems []string `json:"problems"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &verifyReport) != nil || !verifyReport.OK || len(verifyReport.Problems) != 0 {
		t.Fatalf("verify JSON stdout=%q err=%v", stdout, err)
	}
	if after := compatTreeState(t, fixture.root); !reflect.DeepEqual(before, after) {
		t.Fatal("verification mutated the generation")
	}
}

func TestCacheCLIVerifyMetadataFailures(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{"missing lock", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, "lock.json")); err != nil {
				t.Fatal(err)
			}
		}, "lock.json"},
		{"lock identity", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "lock.json"), []byte("{\"schema_version\":2}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "lock digest mismatch"},
		{"corrupt artifacts", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "artifacts.json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "invalid artifacts.json"},
		{"missing complete", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, "complete.json")); err != nil {
				t.Fatal(err)
			}
		}, "complete.json"},
		{"oversized metadata", func(t *testing.T, dir string) {
			t.Helper()
			path := filepath.Join(dir, "complete.json")
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, (64<<20)+1); err != nil {
				t.Fatal(err)
			}
		}, "exceeds metadata size limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCompatCacheFixture(t, "a")
			verifyCfg := fixture.config(t, "verify.yaml", fixture.root)
			inv, err := cache.ReadInventory(fixture.lock)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = cache.PopulateContext(context.Background(), fixture.root, fixture.mirror, fixture.lock); err != nil {
				t.Fatal(err)
			}
			generation := inv.Directory(fixture.root)
			tc.mutate(t, generation)
			before := compatTreeState(t, generation)
			_, stderr, err := executeCompatCLI(
				quietFlag,
				configFlag,
				verifyCfg,
				commandCache,
				verifyCommand,
			)
			if err == nil || !strings.Contains(stderr, "ERROR:") || !strings.Contains(stderr, tc.want) {
				t.Fatalf("text verify err=%v stderr=%q", err, stderr)
			}
			stdout, _, err := executeCompatCLI(
				quietFlag,
				jsonFlag,
				configFlag,
				verifyCfg,
				commandCache,
				verifyCommand,
			)
			var report struct {
				OK       bool     `json:"ok"`
				Problems []string `json:"problems"`
			}
			if err == nil || json.Unmarshal([]byte(stdout), &report) != nil || report.OK ||
				!strings.Contains(strings.Join(report.Problems, "\n"), tc.want) {
				t.Fatalf("JSON verify stdout=%q err=%v", stdout, err)
			}
			if after := compatTreeState(t, generation); !reflect.DeepEqual(before, after) {
				t.Fatal("verification mutated the inspected generation")
			}
		})
	}
}

func TestCachePruneCLITextAndUnknownRefusal(t *testing.T) {
	fixture := newCompatCacheFixture(t, "active")
	oldLock := []byte(strings.Replace(string(fixture.lock), "id: active", "id: old", 1))
	old, err := cache.PopulateContext(context.Background(), fixture.root, fixture.mirror, oldLock)
	if err != nil {
		t.Fatal(err)
	}
	active, err := cache.PopulateContext(context.Background(), fixture.root, fixture.mirror, fixture.lock)
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixture.config(t, "config.yaml", "")
	stdout, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCache,
		"prune",
		isolatedRootFlag,
		fixture.root,
		dryRunFlag,
	)
	if err != nil || stdout != "would remove locks/"+filepath.Base(old)+"\n" {
		t.Fatalf("prune dry stdout=%q err=%v", stdout, err)
	}
	if _, err = os.Stat(old); err != nil {
		t.Fatalf("dry run removed stale generation: %v", err)
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCache,
		"prune",
		isolatedRootFlag,
		fixture.root,
	)
	if err != nil || stdout != "removed locks/"+filepath.Base(old)+"\n" {
		t.Fatalf("prune stdout=%q err=%v", stdout, err)
	}
	if _, err = os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stale generation retained: %v", err)
	}
	if _, err = os.Stat(active); err != nil {
		t.Fatalf("active generation removed: %v", err)
	}
	unknown := filepath.Join(fixture.root, "locks", "unknown")
	if err = os.Mkdir(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCache,
		"prune",
		isolatedRootFlag,
		fixture.root,
	)
	if err == nil || stdout != "" {
		t.Fatalf("unknown generation accepted: stdout=%q err=%v", stdout, err)
	}
	if _, statErr := os.Stat(unknown); statErr != nil {
		t.Fatalf("unknown entry removed: %v", statErr)
	}
	if _, statErr := os.Stat(active); statErr != nil {
		t.Fatalf("active generation removed after refusal: %v", statErr)
	}
}
