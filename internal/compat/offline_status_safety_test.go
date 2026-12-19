package compat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFakeKind(t *testing.T, dir, body string) string {
	t.Helper()

	path := filepath.Join(dir, "kind")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}

	return path
}

func statusConfig(t *testing.T, dir, kindPath, store string) string {
	t.Helper()
	text := compatBaseConfig(t)
	text = strings.Replace(text, "    kind: kind", "    kind: "+kindPath, 1)
	text = strings.Replace(
		text,
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)

	return writeCompatConfig(t, dir, "config.yaml", text)
}

func TestStatusInspectionRejectsTimestampSymlinkAndPreservesCurrent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, "exit 0\n")
	store := filepath.Join(dir, "store")
	cfg := statusConfig(t, dir, kind, store)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)
	link := filepath.Join(clusterDir, "current")

	target := "snapshots/" + snapshotIDMissing
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	before := compatTreeState(t, store)
	stdout, _, err := executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
	)

	var report struct {
		Cluster   string   `json:"cluster"`
		State     string   `json:"state"`
		Snapshots []string `json:"snapshots"`
		Current   *string  `json:"current"`
		Facts     struct {
			Kind bool `json:"kind_present"`
		} `json:"facts"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
		report.Cluster != labName || report.State != "absent" || report.Facts.Kind ||
		report.Current != nil || len(report.Snapshots) != 1 || report.Snapshots[0] != snapshotIDOne {
		t.Fatalf("status JSON stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("status mutated snapshot store")
	}

	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("status changed current link to %q: %v", got, err)
	}

	symlinkSnapshot := filepath.Join(clusterDir, "snapshots", snapshotIDMissing)
	if err := os.Symlink(clusterDir, symlinkSnapshot); err != nil {
		t.Fatal(err)
	}

	before = compatTreeState(t, store)

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
	)
	if err == nil || !strings.Contains(err.Error(), "not a real directory") || stdout != "" {
		t.Fatalf("timestamp symlink status stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("status mutated store on rejection")
	}
}

func TestStatusNonLinkCurrentIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	kind := writeFakeKind(t, dir, "exit 0\n")
	store := filepath.Join(dir, "store")
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	writeCompatFile(t, filepath.Join(store, labName, "current"), "snapshots/"+snapshotIDOne)
	cfg := statusConfig(t, dir, kind, store)
	before := compatTreeState(t, store)
	stdout, _, err := executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandCluster,
		commandStatus,
	)

	var report struct {
		Current   *string  `json:"current"`
		Snapshots []string `json:"snapshots"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
		report.Current != nil || len(report.Snapshots) != 1 {
		t.Fatalf("status stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("status altered non-link current")
	}
}

func TestStatusRejectsUnsafeKubeconfigs(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name string
		body string
		want string
	}{
		{
			"insecure skip verify",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://example.invalid\n    insecure-skip-tls-verify: true\ncontexts:\n- name: expected\n  context: {cluster: c, user: u}\ncurrent-context: expected\nusers:\n- name: u\n  user: {}\n",
			"unverified Kubernetes transport",
		},
		{
			"plain http server",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: http://example.invalid\ncontexts:\n- name: expected\n  context: {cluster: c, user: u}\ncurrent-context: expected\nusers:\n- name: u\n  user: {}\n",
			"server must use HTTPS",
		},
		{
			"auth provider",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://example.invalid\n    certificate-authority-data: YQ==\ncontexts:\n- name: expected\n  context: {cluster: c, user: u}\ncurrent-context: expected\nusers:\n- name: u\n  user:\n    auth-provider:\n      name: oidc\n",
			"executable and auth-provider credentials are not allowed",
		},
		{
			"missing context",
			"apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://example.invalid\n    certificate-authority-data: YQ==\ncontexts:\n- name: other\n  context: {cluster: c, user: u}\ncurrent-context: other\nusers:\n- name: u\n  user: {}\n",
			"kubeconfig context missing",
		},
		{
			"missing cluster",
			"apiVersion: v1\nkind: Config\ncontexts:\n- name: expected\n  context: {cluster: missing, user: u}\ncurrent-context: expected\nusers:\n- name: u\n  user: {}\n",
			"unverified Kubernetes transport",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeCompatConfig(t, dir, tc.name+".yaml", tc.body)
			if _, err := explicitREST(path, "expected"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStatusRejectsEmptyClusterAndInvalidOutputBeforeObservation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	marker := filepath.Join(dir, "kind-called")
	kind := writeFakeKind(t, dir, "touch '"+marker+"'\nexit 0\n")
	store := filepath.Join(dir, "store")

	cfg := statusConfig(t, dir, kind, store)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty cluster", []string{clusterFlag, "", commandCluster, commandStatus}, `validation error: unknown cluster ""; defined clusters: k8labs`},
		{"empty cluster dry", []string{clusterFlag, "", dryRunFlag, commandCluster, commandStatus}, `validation error: unknown cluster ""; defined clusters: k8labs`},
		{"invalid output", []string{commandCluster, commandStatus, outputFlagName, bogusInput}, "invalid value 'bogus'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{quietFlag, configFlag, cfg}, tc.args...)

			stdout, _, err := executeCompatCLI(args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || stdout != "" {
				t.Fatalf("stdout=%q err=%v", stdout, err)
			}

			if _, err = os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatalf("observation ran before rejection: %v", err)
			}

			if _, err = os.Lstat(store); !os.IsNotExist(err) {
				t.Fatalf("rejected status created store: %v", err)
			}
		})
	}
}
