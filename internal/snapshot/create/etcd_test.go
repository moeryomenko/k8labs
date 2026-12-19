package create

import (
	"context"
	"strings"
	"testing"
)

func TestEtcdContainerAndInspectCommandsAreRendered(t *testing.T) {
	spec := EtcdContainerSpec("node", "podman")
	want := []string{testPodman, commandExec, testContainerNode, "crictl", "ps", "-q", testNameFlag, "etcd"}

	if got := spec.Argv(); !equalStrings(got, want) {
		t.Fatalf("EtcdContainerSpec argv = %v, want %v", got, want)
	}

	spec = EtcdInspectSpec("node", "podman", "abc")
	want = []string{testPodman, commandExec, testContainerNode, "crictl", "inspect", "abc"}

	if got := spec.Argv(); !equalStrings(got, want) {
		t.Fatalf("EtcdInspectSpec argv = %v, want %v", got, want)
	}

	manifest := EtcdManifestSpec("node", "podman")
	want = []string{testPodman, commandExec, testContainerNode, "cat", EtcdManifestPath}

	if got := manifest.Argv(); !equalStrings(got, want) {
		t.Fatalf("EtcdManifestSpec argv = %v, want %v", got, want)
	}
}

func TestEtcdCopyDirectionsAreDistinct(t *testing.T) {
	into := CopyIntoSpec(testContainerNode, testPodman, "/a", "/b")
	if got := into.Argv(); !equalStrings(got, []string{testPodman, "cp", "/a", testContainerNode + ":/b"}) {
		t.Fatalf("CopyIntoSpec argv = %v", got)
	}

	out := CopyOutSpec(testContainerNode, testPodman, "/b", "/a")
	if got := out.Argv(); !equalStrings(got, []string{testPodman, "cp", testContainerNode + ":/b", "/a"}) {
		t.Fatalf("CopyOutSpec argv = %v", got)
	}
}

func TestSnapshotSaveRunsInsideMountNamespace(t *testing.T) {
	script := SnapshotSaveScript(695, DefaultEtcdAuth(), "/var/lib/etcd/etcd.db")
	want := "nsenter -t 695 -m -- etcdctl --endpoints https://127.0.0.1:2379 " +
		"--cacert /etc/kubernetes/pki/etcd/ca.crt --cert /etc/kubernetes/pki/etcd/server.crt " +
		"--key /etc/kubernetes/pki/etcd/server.key snapshot save /var/lib/etcd/etcd.db"

	if script != want {
		t.Fatalf("SnapshotSaveScript = %q, want %q", script, want)
	}

	status := SnapshotStatusScript(695, "/var/lib/etcd/etcd.db")

	wantStatus := "nsenter -t 695 -m -- " + EtcdUTL + " snapshot status /var/lib/etcd/etcd.db -w table"
	if status != wantStatus {
		t.Fatalf("SnapshotStatusScript = %q, want %q", status, wantStatus)
	}
}

func TestShellQuotingProtectsPaths(t *testing.T) {
	if got := ShellQuote("/var/lib/x"); got != "/var/lib/x" {
		t.Fatalf("ShellQuote plain = %q", got)
	}

	if got := ShellQuote("/var/lib/a b"); got != "'/var/lib/a b'" {
		t.Fatalf("ShellQuote spaces = %q", got)
	}

	if got := ShellQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("ShellQuote quote = %q", got)
	}

	if got := ShellQuote(""); got != "''" {
		t.Fatalf("ShellQuote empty = %q", got)
	}
}

func TestEtcdutlPathAndServerVersionTrailer(t *testing.T) {
	if got := EtcdUTLPath(695); got != "/usr/local/bin/etcdutl" {
		t.Fatalf("EtcdUTLPath = %q", got)
	}

	if got, ok := ParseServerVersion("Snapshot saved at /x\nServer version 3.7.0\n"); !ok || got != testServerVersion {
		t.Fatalf("ParseServerVersion = %q, %v", got, ok)
	}

	if got, ok := ParseServerVersion("nothing"); ok || got != "" {
		t.Fatalf("ParseServerVersion absent = %q, %v", got, ok)
	}
}

func TestParseStatusTableReadsEveryColumn(t *testing.T) {
	status, err := ParseStatusTable(testStatusTable)
	if err != nil {
		t.Fatal(err)
	}

	if status.Revision != 520 || status.Keys != 361 || status.Size != 1_100_000 || status.Hash != "dd436834" {
		t.Fatalf("status = %+v", status)
	}

	pipe := "| HASH | REVISION | TOTAL KEYS | TOTAL SIZE |\n| abcd | 1,234 | 987 | 2.3 MB |\n"

	status, err = ParseStatusTable(pipe)
	if err != nil || status.Revision != 1234 || status.Keys != 987 || status.Size != 2_300_000 {
		t.Fatalf("pipe table status = %+v, err = %v", status, err)
	}
}

func TestParseStatusTableRejectsMissingTableAndColumns(t *testing.T) {
	if _, err := ParseStatusTable("no table here"); err == nil || !strings.Contains(err.Error(), "no table") {
		t.Fatalf("missing table error = %v", err)
	}

	headerOnly := "│ HASH │ REVISION │ TOTAL KEYS │ TOTAL SIZE │\n"
	if _, err := ParseStatusTable(headerOnly); err == nil || !strings.Contains(err.Error(), "no row") {
		t.Fatalf("missing row error = %v", err)
	}

	missing := "│ REVISION │ TOTAL KEYS │\n│ 1 │ 2 │\n"
	if _, err := ParseStatusTable(missing); err == nil || !strings.Contains(err.Error(), "TOTAL SIZE") {
		t.Fatalf("missing column error = %v", err)
	}

	bad := "│ REVISION │ TOTAL KEYS │ TOTAL SIZE │\n│ nope │ 2 │ 1 MB │\n"
	if _, err := ParseStatusTable(bad); err == nil || !strings.Contains(err.Error(), "is not a number") {
		t.Fatalf("bad number error = %v", err)
	}

	short := "│ REVISION │ TOTAL KEYS │ TOTAL SIZE │\n│ 1 │\n"
	if _, err := ParseStatusTable(short); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("short row error = %v", err)
	}
}

func TestParseSizeUsesDecimalAndIECUnits(t *testing.T) {
	cases := []struct {
		input string
		want  uint64
	}{
		{"", 0},
		{"42", 42},
		{"42 B", 42},
		{"1 kB", 1_000},
		{"1.1 MB", 1_100_000},
		{"2 GB", 2_000_000_000},
		{"1 KiB", 1024},
		{"2 MiB", 2_097_152},
		{"1 GiB", 1_073_741_824},
		{"1 TiB", 1_099_511_627_776},
		{"3 unknown", 3},
		{"not-a-number", 0},
	}

	for _, tc := range cases {
		if got := ParseSize(tc.input); got != tc.want {
			t.Errorf("ParseSize(%q) = %d, want %d", tc.input, got, tc.want)
		}
	}
}

func TestParseEtcdPIDUsesLastParseablePID(t *testing.T) {
	pid, ok := ParseEtcdPID("{\"info\":{\"pid\":1},\"pid\":695}\n")
	if !ok || pid != 695 {
		t.Fatalf("ParseEtcdPID = %d, %v", pid, ok)
	}

	if _, ok := ParseEtcdPID("no pid here"); ok {
		t.Fatal("ParseEtcdPID accepted missing pid")
	}

	pid, ok = ParseEtcdPID(`"pid": 1 and "pid": 42 and "pid": bad`)
	if !ok || pid != 42 {
		t.Fatalf("ParseEtcdPID with bad tail = %d, %v", pid, ok)
	}
}

func TestParseMemberAndPeerURL(t *testing.T) {
	member, ok := ParseMemberName(testEtcdManifest)
	if !ok || member != testNodeName {
		t.Fatalf("ParseMemberName = %q, %v", member, ok)
	}

	peer, ok := ParsePeerURL(testEtcdManifest)
	if !ok || peer != testPeerURL {
		t.Fatalf("ParsePeerURL = %q, %v", peer, ok)
	}

	if _, ok := ParseMemberName("nothing"); ok {
		t.Fatal("ParseMemberName accepted missing name")
	}

	if _, ok := ParsePeerURL("nothing"); ok {
		t.Fatal("ParsePeerURL accepted missing peer URL")
	}
}

func TestRunDiscardingStdoutRedirectsThroughRunner(t *testing.T) {
	runner := NewRecordingRunner()
	spec := CommandSpec{Program: "podman", Args: []string{
		"cp", "node:/tmp/a b.tar", "/tmp/target",
	}}

	if err := RunDiscardingStdout(context.Background(), runner, spec, ExecOptions{}); err != nil {
		t.Fatal(err)
	}

	argv := runner.Argv()
	if len(argv) != 1 {
		t.Fatalf("recorded %d invocations", len(argv))
	}

	want := []string{"sh", "-c", "podman cp 'node:/tmp/a b.tar' /tmp/target >/dev/null"}
	if !equalStrings(argv[0], want) {
		t.Fatalf("redirected argv = %v, want %v", argv[0], want)
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}
