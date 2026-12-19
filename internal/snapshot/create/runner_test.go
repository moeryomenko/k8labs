package create

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordingRunnerAnswersExactAndLongestSubstring(t *testing.T) {
	runner := NewRecordingRunner().
		WithStdout("crictl ps -q --name etcd", testEtcdContainerID+"\n").
		WithStdout("snapshot save", testSaveOutput).
		WithStdout("snapshot save /var/lib", "short\n")

	spec := EtcdContainerSpec("node", "podman")

	stdout, err := runner.Run(context.Background(), spec, ExecOptions{})
	if err != nil || stdout != testEtcdContainerID+"\n" {
		t.Fatalf("Run exact = %q, %v", stdout, err)
	}

	spec = NodeShellSpec("node", "podman", "snapshot save /var/lib/etcd/x.db")

	stdout, err = runner.Run(context.Background(), spec, ExecOptions{})
	if err != nil || stdout != "short\n" {
		t.Fatalf("Run longest = %q, %v", stdout, err)
	}

	spec = CommandSpec{Program: "true"}

	stdout, err = runner.Run(context.Background(), spec, ExecOptions{})
	if err != nil || stdout != "" {
		t.Fatalf("Run unanswered = %q, %v", stdout, err)
	}
}

func TestRecordingRunnerRecordsAndFailsMatchingCommands(t *testing.T) {
	runner := NewRecordingRunner().Failing("snapshot save", "etcd is unreachable")
	spec := NodeShellSpec("node", "podman", "snapshot save /x")

	if _, err := runner.Run(context.Background(), spec, ExecOptions{}); err == nil {
		t.Fatal("failing runner accepted command")
	} else {
		requireErrorContains(t, err, "snapshot save", "etcd is unreachable")
	}

	argv := runner.Argv()
	if len(argv) != 1 || !equalStrings(argv[0], spec.Argv()) {
		t.Fatalf("recorded argv = %v", argv)
	}
}

func TestRecordingRunnerCopiesFilesAndRecordsMode(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, testMachineWorker+"-root.qcow2")
	destination := filepath.Join(directory, VMFileName(testMachineWorker))

	writeTestFile(t, source, "disk bytes")

	runner := NewRecordingRunner().WithCopyMode(CopyModeFull)

	mode, err := runner.CopyReflink(context.Background(), source, destination)
	if err != nil {
		t.Fatal(err)
	}

	if mode != CopyModeFull {
		t.Fatalf("mode = %q", mode)
	}

	content, err := os.ReadFile(destination)
	if err != nil || string(content) != "disk bytes" {
		t.Fatalf("destination = %q, %v", content, err)
	}

	copies := runner.Copies()
	if len(copies) != 1 || copies[0].Machine != testMachineWorker ||
		copies[0].Source != source || copies[0].Destination != destination ||
		copies[0].CopyMode != CopyModeFull {
		t.Fatalf("copies = %+v", copies)
	}

	argv := runner.Argv()
	if len(argv) != 1 || !equalStrings(argv[0], []string{"cp", "--reflink=auto", source, destination}) {
		t.Fatalf("copy argv = %v", argv)
	}

	failing := NewRecordingRunner().Failing(reflinkNeedle, testReasonNoSpace)
	_, err = failing.CopyReflink(context.Background(), source, filepath.Join(directory, "failed.qcow2"))
	requireErrorContains(t, err, testReasonNoSpace)
}

func TestReflinkCopyIsDetectedFromLinkCount(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, "source")
	full := filepath.Join(directory, "full")
	linked := filepath.Join(directory, "linked")

	writeTestFile(t, source, "payload")

	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(full, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if got := DetectCopyMode(full); got != CopyModeFull {
		t.Fatalf("DetectCopyMode(full) = %q", got)
	}

	if err = os.Link(source, linked); err != nil {
		t.Fatal(err)
	}

	if got := DetectCopyMode(linked); got != CopyModeReflink {
		t.Fatalf("DetectCopyMode(linked) = %q", got)
	}

	if got := DetectCopyMode(filepath.Join(directory, "missing")); got != CopyModeFull {
		t.Fatalf("DetectCopyMode(missing) = %q", got)
	}

	if CopyMode("").Display() != "full" || CopyModeReflink.Display() != "reflink" {
		t.Fatal("CopyMode.Display mismatch")
	}
}

func TestDiscardingStdoutReportsFailureAndRequests(t *testing.T) {
	runner := NewRecordingRunner().Failing("cp", "copy failed")
	spec := CommandSpec{Program: testPodman, Args: []string{"cp", "node:/tmp/a", "/tmp/b"}}

	err := RunDiscardingStdout(context.Background(), runner, spec, ExecOptions{})
	requireErrorContains(t, err, "copy failed")

	if len(runner.Argv()) != 1 {
		t.Fatalf("failing invocation not recorded: %v", runner.Argv())
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if err = RunDiscardingStdout(canceled, runner, spec, ExecOptions{}); err == nil {
		t.Fatal("canceled context accepted")
	}

	if err = RunDiscardingStdout(context.Background(), nil, spec, ExecOptions{}); err == nil ||
		!strings.Contains(err.Error(), "missing command runner") {
		t.Fatalf("nil runner error = %v", err)
	}
}
