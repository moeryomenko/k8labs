package labcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func retentionFixtureConfig(t *testing.T, globalKeep, clusterKeep string) string {
	t.Helper()

	root := filepath.Join("..", "..")

	configBytes, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	lockBytes, err := os.ReadFile(filepath.Join(root, "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	body := string(configBytes)
	if globalKeep != "" {
		body = replaceConfigText(
			t,
			body,
			"snapshots:\n  retention:\n    keep: 3",
			"snapshots:\n  retention:\n    keep: "+globalKeep,
		)
	}

	if clusterKeep != "" {
		body = replaceConfigText(
			t,
			body,
			"    retention:\n      keep: 3",
			"    retention:\n      keep: "+clusterKeep,
		)
	}

	dir := t.TempDir()

	configPath := filepath.Join(dir, "k8labs.yaml")
	if err = os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "versions.lock.yaml"), lockBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	return configPath
}

func replaceConfigText(t *testing.T, body, old, replacement string) string {
	t.Helper()

	if !strings.Contains(body, old) {
		t.Fatalf("configuration missing %q", old)
	}

	return strings.Replace(body, old, replacement, 1)
}

func TestSnapshotPrunePreviewUsesLegacyRetentionPolicy(t *testing.T) {
	cases := []struct {
		name                    string
		globalKeep, clusterKeep string
		override                string
		want                    string
	}{
		{
			name:       "global and cluster defaults",
			globalKeep: "3",
			want:       "Retention: 3;",
		},
		{
			name:       "global retention applies over default cluster",
			globalKeep: "5",
			want:       "Retention: 5;",
		},
		{
			name:        "non-default cluster retention wins",
			globalKeep:  "5",
			clusterKeep: "7",
			want:        "Retention: 7;",
		},
		{
			name:        "lower cluster retention wins",
			globalKeep:  "6",
			clusterKeep: "2",
			want:        "Retention: 2;",
		},
		{
			name:        "keep override wins",
			globalKeep:  "5",
			clusterKeep: "7",
			override:    "1",
			want:        "Retention: 1;",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := retentionFixtureConfig(t, tc.globalKeep, tc.clusterKeep)

			args := []string{dryRunFlag, commandSnapshot, pruneCommand}
			if tc.override != "" {
				args = append(args, keepFlag, tc.override)
			}

			out, err := executePreviewCLI(t, config, args...)
			if err != nil || !strings.Contains(out, tc.want) ||
				!strings.Contains(out, "eligible snapshots unknown until inventory") {
				t.Fatalf("args=%v err=%v out=%q want=%q", args, err, out, tc.want)
			}

			if strings.Contains(out, "would delete") || strings.Contains(out, "reclaimable") {
				t.Fatalf("preview claimed deletion candidates: %q", out)
			}
		})
	}
}

func TestZeroKeepErrorMatchesLegacyValidationReport(t *testing.T) {
	out, err := executePreviewCLI(t, "", dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "0")

	want := "validation error: --keep must be greater than zero; use `snapshot delete <id>` to remove a specific snapshot"
	if err == nil || err.Error() != want || out != "" {
		t.Fatalf("err=%v out=%q want=%q", err, out, want)
	}
}
