package compat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	statusTestLegacyReadyLine = "  workload nodes: 0/0 Ready"
	statusTestStoreEnv        = "store"
	statusTestKindAbsentBody  = "exit 1\n"
	statusTestSnapshotStore   = "store"
	statusTestSecondSnapshot  = "2026-10-17T00-00-00Z"
)

type statusTestReport struct {
	Cluster   string          `json:"cluster"`
	Context   string          `json:"context"`
	State     string          `json:"state"`
	Facts     statusTestFacts `json:"facts"`
	Snapshots []string        `json:"snapshots"`
	Current   *string         `json:"current"`
	Nodes     *string         `json:"nodes"`
}

type statusTestFacts struct {
	Kind       bool `json:"kind-present"`
	API        bool `json:"api-reachable"`
	CAPI       bool `json:"capi-ready"`
	Workload   bool `json:"workload-applied"`
	Ready      int  `json:"nodes-ready"`
	Expected   int  `json:"nodes-expected"`
	ReadyKnown bool `json:"nodes_ready_known"`
}

func parseStatusReport(t *testing.T, stdout string) statusTestReport {
	t.Helper()

	var report statusTestReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("status JSON %q: %v", stdout, err)
	}

	return report
}

func decodeStatusJSON(t *testing.T, stdout string) map[string]any {
	t.Helper()

	var raw map[string]any
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("status JSON %q: %v", stdout, err)
	}

	return raw
}

func statusConfigWithEdits(t *testing.T, dir, kindPath, store string, edits ...func(string) string) string {
	t.Helper()

	text := compatBaseConfig(t)
	text = strings.Replace(text, "    kind: kind", "    kind: "+kindPath, 1)
	text = strings.Replace(
		text,
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)

	for _, edit := range edits {
		text = edit(text)
	}

	return writeCompatConfig(t, dir, "status.yaml", text)
}

func TestStatusAbsentKindCommandParity(t *testing.T) {
	t.Run("absent listing", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		kind := writeFakeKind(t, dir, "printf '%s\\n' another-cluster\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)

		report := parseStatusReport(t, stdout)
		if err != nil || report.State != statusStateAbsent || report.Facts.Kind ||
			len(report.Snapshots) != 0 || report.Current != nil {
			t.Fatalf("status report=%+v stdout=%q err=%v", report, stdout, err)
		}

		if _, statErr := os.Lstat(store); !os.IsNotExist(statErr) {
			t.Fatalf("status created snapshot store: %v", statErr)
		}
	})

	t.Run("nonzero kind exit is absent", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		kind := writeFakeKind(t, dir, "printf '%s\\n' k8labs-mgmt\nexit 3\n")
		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, kind, store)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)

		report := parseStatusReport(t, stdout)
		if err != nil || report.State != statusStateAbsent || report.Facts.Kind {
			t.Fatalf("status report=%+v stdout=%q err=%v", report, stdout, err)
		}
	})

	for _, tc := range []struct {
		name   string
		setup  func(*testing.T, string) string
		tool   string
		reason string
	}{
		{
			"missing absolute binary",
			func(t *testing.T, dir string) string { return filepath.Join(dir, "missing-kind") },
			"",
			"No such file or directory (os error 2)",
		},
		{
			"permission denied",
			func(t *testing.T, dir string) string {
				path := writeFakeKind(t, dir, "exit 0\n")
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}

				return path
			},
			"",
			"Permission denied (os error 13)",
		},
		{
			"directory",
			func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "kind-dir")
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}

				return path
			},
			"",
			"Permission denied (os error 13)",
		},
		{
			"invalid executable format",
			func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "bad-kind")
				if err := os.WriteFile(path, []byte("not an executable format\n"), 0o700); err != nil {
					t.Fatal(err)
				}

				return path
			},
			"",
			"Exec format error (os error 8)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			tool := tc.setup(t, dir)
			store := filepath.Join(dir, statusTestStoreEnv)
			cfg := statusConfig(t, dir, tool, store)
			stdout, _, err := executeCompatCLI(
				quietFlag,
				configFlag,
				cfg,
				commandCluster,
				commandStatus,
			)

			msg := "failed to run `" + tool + "`: " + tc.reason

			want := "command error: " + msg + "\n  caused by: " + msg
			if err == nil || err.Error() != want || stdout != "" {
				t.Fatalf("stdout=%q err=%v want=%q", stdout, err, want)
			}

			if _, statErr := os.Lstat(store); !os.IsNotExist(statErr) {
				t.Fatalf("failed observation created snapshot store: %v", statErr)
			}
		})
	}

	t.Run("missing from PATH reports configured name", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		t.Setenv("PATH", t.TempDir())

		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfig(t, dir, "kind", store)
		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
		)

		msg := "failed to run `kind`: No such file or directory (os error 2)"

		want := "command error: " + msg + "\n  caused by: " + msg
		if err == nil || err.Error() != want || stdout != "" {
			t.Fatalf("stdout=%q err=%v want=%q", stdout, err, want)
		}
	})

	t.Run("relative tool path runs from working directory", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("HOME", dir)

		kind := writeFakeKind(t, dir, statusTestKindAbsentBody)
		if err := os.Rename(kind, filepath.Join(dir, "kind-relative")); err != nil {
			t.Fatal(err)
		}

		store := filepath.Join(dir, statusTestStoreEnv)
		cfg := statusConfigWithEdits(t, dir, "./kind-relative", store)
		t.Chdir(dir)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)

		report := parseStatusReport(t, stdout)
		if err != nil || report.State != statusStateAbsent {
			t.Fatalf("status report=%+v stdout=%q err=%v", report, stdout, err)
		}
	})
}

func TestStatusOutputFormattingAndQuiet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, statusTestKindAbsentBody)
	store := filepath.Join(dir, statusTestStoreEnv)
	cfg := statusConfig(t, dir, kind, store)

	wantText := strings.Join([]string{
		"cluster k8labs: absent",
		"  context: kind-k8labs-mgmt",
		"  Kind cluster: absent",
		"  management apiserver: unreachable",
		"  CAPI controllers: not ready",
		"  workload cluster: not applied",
		statusTestLegacyReadyLine,
		"  snapshots: none",
		"",
	}, "\n")

	for _, args := range [][]string{
		{quietFlag, configFlag, cfg, commandCluster, commandStatus},
		{quietFlag, configFlag, cfg, commandCluster, commandStatus, outputFlagName, tableFormat},
	} {
		stdout, stderr, err := executeCompatCLI(args...)
		if err != nil || stdout != wantText || stderr != "" {
			t.Fatalf("args=%v stdout=%q stderr=%q err=%v", args, stdout, stderr, err)
		}
	}

	for _, args := range [][]string{
		{quietFlag, configFlag, cfg, commandCluster, commandStatus, outputFlagName, jsonFormat},
		{quietFlag, jsonFlag, configFlag, cfg, commandCluster, commandStatus, outputFlagName, tableFormat},
		{jsonFlag, quietFlag, configFlag, cfg, commandCluster, commandStatus},
	} {
		stdout, stderr, err := executeCompatCLI(args...)
		if err != nil || stderr != "" {
			t.Fatalf("args=%v stdout=%q stderr=%q err=%v", args, stdout, stderr, err)
		}

		report := parseStatusReport(t, stdout)
		if report.State != statusStateAbsent || report.Nodes != nil {
			t.Fatalf("args=%v report=%+v", args, report)
		}

		raw := decodeStatusJSON(t, stdout)

		facts, ok := raw["facts"].(map[string]any)
		if !ok {
			t.Fatalf("facts missing: %q", stdout)
		}

		for _, key := range []string{
			"kind-present",
			"api-reachable",
			"capi-ready",
			"workload-applied",
			"nodes-ready",
			"nodes-expected",
			"nodes_ready_known",
		} {
			if _, exists := facts[key]; !exists {
				t.Fatalf("facts key %q missing in %q", key, stdout)
			}
		}

		if _, exists := facts["kind_present"]; exists {
			t.Fatalf("legacy-incompatible fact key present: %q", stdout)
		}

		if _, exists := raw["nodes"]; exists {
			t.Fatalf("nodes present without --nodes: %q", stdout)
		}
	}

	stdout, stderr, err := executeCompatCLI(configFlag, cfg, commandCluster, commandStatus)
	if err != nil || stdout != wantText || !strings.Contains(stderr, "operation=cluster status") {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
	)
	if err != nil || stderr != "" || parseStatusReport(t, stdout).State != statusStateAbsent {
		t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

type statusSnapshotLinkCase struct {
	name     string
	target   func(store, dir string) string
	wantID   string
	wantLink bool
}

func TestStatusSnapshotInspectionParity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, statusTestKindAbsentBody)
	store := filepath.Join(dir, statusTestStoreEnv)
	cfg := statusConfig(t, dir, kind, store)
	clusterDir := filepath.Join(store, labName)
	snapDir := filepath.Join(clusterDir, "snapshots")
	first := snapshotIDOne
	second := statusTestSecondSnapshot

	// Broken metadata and unrelated entries must not hide published ids.
	writeCompatPublishedSnapshot(t, store, labName, first, 123)

	secondDir := writeCompatPublishedSnapshot(t, store, labName, second, 124)
	if err := os.WriteFile(filepath.Join(secondDir, snapshotMetadata), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(secondDir, "symlink-target"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("symlink-target", filepath.Join(secondDir, "link")); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(snapDir, "not-a-snapshot"), 0o700); err != nil {
		t.Fatal(err)
	}

	writeCompatFile(t, filepath.Join(snapDir, "notes.txt"), "x")

	link := filepath.Join(clusterDir, "current")
	cases := []statusSnapshotLinkCase{
		{
			"relative published link",
			func(string, string) string { return "snapshots/" + first },
			first,
			true,
		},
		{
			"absolute published link",
			func(store, _ string) string { return filepath.Join(store, labName, "snapshots", first) },
			first,
			true,
		},
		{
			"dangling link",
			func(string, string) string { return "snapshots/" + snapshotIDMissing },
			"",
			true,
		},
		{
			"bare unexpected target",
			func(string, string) string { return first },
			"",
			true,
		},
		{
			"target outside snapshot directory",
			func(store, _ string) string { return filepath.Join(store, "outside", first) },
			"",
			true,
		},
		{
			"target not a snapshot id",
			func(string, string) string { return "snapshots/not-an-id" },
			"",
			true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}

			target := tc.target(store, clusterDir)
			if tc.wantLink {
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			} else {
				writeCompatFile(t, link, target)
			}

			before := compatTreeState(t, store)

			stdout, _, err := executeCompatCLI(
				quietFlag,
				configFlag,
				cfg,
				commandCluster,
				commandStatus,
				outputFlagName,
				jsonFormat,
			)
			if err != nil {
				t.Fatal(err)
			}

			report := parseStatusReport(t, stdout)

			var wantCurrent *string

			if tc.wantID != "" {
				value := tc.wantID
				wantCurrent = &value
			}

			if !reflect.DeepEqual(report.Snapshots, []string{first, second}) ||
				!reflect.DeepEqual(report.Current, wantCurrent) {
				t.Fatalf("report=%+v", report)
			}

			if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
				t.Fatal("status mutated snapshot store")
			}

			if tc.wantLink {
				got, readErr := os.Readlink(link)
				if readErr != nil || got != target {
					t.Fatalf("current link changed: %q %v", got, readErr)
				}
			} else {
				data, readErr := os.ReadFile(link)
				if readErr != nil || string(data) != target {
					t.Fatalf("non-link current changed: %q %v", data, readErr)
				}
			}
		})
	}

	t.Run("non-symlink current stays read-only", func(t *testing.T) {
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}

		writeCompatFile(t, link, "snapshots/"+first)
		before := compatTreeState(t, store)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			cfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)
		if err != nil {
			t.Fatal(err)
		}

		report := parseStatusReport(t, stdout)
		if report.Current != nil || len(report.Snapshots) != 2 {
			t.Fatalf("report=%+v", report)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("status changed non-link current")
		}
	})

	t.Run("missing store is not created", func(t *testing.T) {
		missingStore := filepath.Join(dir, "missing-store")
		missingCfg := statusConfigWithEdits(t, t.TempDir(), kind, missingStore)

		stdout, _, err := executeCompatCLI(
			quietFlag,
			configFlag,
			missingCfg,
			commandCluster,
			commandStatus,
			outputFlagName,
			jsonFormat,
		)
		if err != nil {
			t.Fatal(err)
		}

		report := parseStatusReport(t, stdout)
		if report.Snapshots == nil || len(report.Snapshots) != 0 || report.Current != nil {
			t.Fatalf("report=%+v", report)
		}

		if _, statErr := os.Lstat(missingStore); !os.IsNotExist(statErr) {
			t.Fatalf("status created missing store: %v", statErr)
		}
	})

	t.Run("snapshot text counts and current", func(t *testing.T) {
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}

		if err := os.Symlink("snapshots/"+second, link); err != nil {
			t.Fatal(err)
		}

		stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCluster, commandStatus)
		if err != nil || !strings.Contains(stdout, "  snapshots: 2 ("+second+" is current)\n") {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}

		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}

		stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCluster, commandStatus)
		if err != nil || !strings.Contains(stdout, "  snapshots: 2 (no current link)\n") {
			t.Fatalf("stdout=%q err=%v", stdout, err)
		}
	})
}

func TestStatusNeverRepairsStaging(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, statusTestKindAbsentBody)
	store := filepath.Join(dir, statusTestSnapshotStore)
	cfg := statusConfig(t, dir, kind, store)
	clusterDir := filepath.Join(store, labName)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)

	staging := filepath.Join(clusterDir, "staging", "2026-10-17T00-00-00Z")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}

	temporary := filepath.Join(clusterDir, ".current.tmp")
	if err := os.Symlink("snapshots/"+snapshotIDOne, temporary); err != nil {
		t.Fatal(err)
	}

	before := compatTreeState(t, store)

	stdout, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	if report := parseStatusReport(t, stdout); report.State != statusStateAbsent {
		t.Fatalf("report=%+v", report)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("status repaired staging or temporary link")
	}

	if _, statErr := os.Lstat(temporary); statErr != nil {
		t.Fatalf("status removed temporary link: %v", statErr)
	}
}
