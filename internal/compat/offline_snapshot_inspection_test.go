package compat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSnapshotVerifyRejectsInvalidMissingAndNonDirectories(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfgText := strings.Replace(
		compatBaseConfig(t),
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)

	cfg := writeCompatConfig(t, dir, "config.yaml", cfgText)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"traversal id", []string{commandSnapshot, verifyCommand, "../" + snapshotIDOne}, "invalid snapshot id"},
		{"missing timestamp id", []string{commandSnapshot, verifyCommand, snapshotIDMissing}, "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, _, err := executeCompatCLI(
				append([]string{quietFlag, configFlag, cfg}, tc.args...)...,
			)
			if err == nil || !strings.Contains(err.Error(), tc.want) || stdout != "" {
				t.Fatalf("stdout=%q err=%v", stdout, err)
			}
		})
	}

	snapDir := filepath.Join(store, labName, "snapshots")
	regular := filepath.Join(snapDir, snapshotIDOne)
	writeCompatFile(t, regular, "not a snapshot directory")

	for _, args := range [][]string{
		{commandSnapshot, commandList},
		{commandSnapshot, verifyCommand},
		{commandSnapshot, verifyCommand, snapshotIDOne},
	} {
		stdout, _, err := executeCompatCLI(append([]string{quietFlag, configFlag, cfg}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "not a real directory") || stdout != "" {
			t.Fatalf("%v: stdout=%q err=%v", args, stdout, err)
		}
	}

	data, err := os.ReadFile(regular)
	if err != nil || string(data) != "not a snapshot directory" {
		t.Fatalf("timestamp file changed: %q %v", data, err)
	}
}

func TestSnapshotListAndVerifyPreserveDanglingCurrent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	snapshotDir := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)
	link := filepath.Join(clusterDir, "current")

	target := "snapshots/" + snapshotIDMissing
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	cfgText := strings.Replace(
		compatBaseConfig(t),
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)
	cfg := writeCompatConfig(t, dir, "config.yaml", cfgText)
	before := compatTreeState(t, store)

	stdout, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
	)
	if err != nil || !strings.Contains(stdout, "dangling") || !strings.Contains(stdout, snapshotIDOne) ||
		!strings.Contains(stdout, "complete") {
		t.Fatalf("list text stdout=%q err=%v", stdout, err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
	)

	var report struct {
		Cluster     string            `json:"cluster"`
		Current     *string           `json:"current"`
		CurrentLink string            `json:"current_link"`
		Snapshots   []snapshotSummary `json:"snapshots"`
		Entries     []snapshotEntry   `json:"entries"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || report.Cluster != labName ||
		report.Current != nil || !strings.Contains(report.CurrentLink, "dangling") ||
		len(report.Snapshots) != 1 || len(report.Entries) != 1 ||
		report.Entries[0].ID != snapshotIDOne || !report.Entries[0].Verified || report.Entries[0].Current {
		t.Fatalf("list JSON stdout=%q err=%v", stdout, err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		verifyCommand,
	)
	if err != nil || stdout != snapshotIDOne+": verified\n" {
		t.Fatalf("verify stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("snapshot inspection mutated the store")
	}

	got, err := os.Readlink(link)
	if err != nil || got != target {
		t.Fatalf("current link changed to %q: %v", got, err)
	}

	if _, err = os.Stat(filepath.Join(snapshotDir, snapshotMetadata)); err != nil {
		t.Fatalf("snapshot metadata changed: %v", err)
	}
}

func TestSnapshotListHandlesNonLinkCurrentAndMissingStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "missing-store")
	cfgText := strings.Replace(
		compatBaseConfig(t),
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)
	cfg := writeCompatConfig(t, dir, "config.yaml", cfgText)

	stdout, _, err := executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
	)
	if err != nil || !strings.Contains(stdout, `"snapshots": []`) {
		t.Fatalf("missing store list stdout=%q err=%v", stdout, err)
	}

	if _, err = os.Lstat(store); !os.IsNotExist(err) {
		t.Fatalf("list created missing store: %v", err)
	}

	stdout, stderr, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		verifyCommand,
	)
	if err != nil || stdout != "" || stderr != "" {
		t.Fatalf("missing store verify stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	if _, err = os.Lstat(store); !os.IsNotExist(err) {
		t.Fatalf("verify created missing store: %v", err)
	}

	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	current := filepath.Join(store, labName, "current")
	writeCompatFile(t, current, "snapshots/"+snapshotIDOne)
	before := compatTreeState(t, store)

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
	)
	if err != nil || !strings.Contains(stdout, "not a symlink") {
		t.Fatalf("non-link current stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("non-link current was altered")
	}
}
