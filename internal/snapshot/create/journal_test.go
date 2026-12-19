package create

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournalLifecycleReachesComplete(t *testing.T) {
	directory := t.TempDir()
	journal := NewJournal(testCluster, testID, 100)

	if err := journal.Write(directory); err != nil {
		t.Fatal(err)
	}

	steps := AllJournalSteps()

	for index, step := range steps[1:] {
		journal.CompleteStep(step, StepCompleted, 100+uint64(index+1)) // #nosec G115 -- test index is small.

		if err := journal.Write(directory); err != nil {
			t.Fatal(err)
		}

		read, err := ReadJournal(directory)
		if err != nil {
			t.Fatal(err)
		}

		if read.LastCompleted != step {
			t.Fatalf("last completed = %q, want %q", read.LastCompleted, step)
		}

		expected := PhaseRunning
		if step == StepCompleted {
			expected = PhaseComplete
		}

		if read.Phase != expected {
			t.Fatalf("phase = %q, want %q", read.Phase, expected)
		}
	}

	read, err := ReadJournal(directory)
	if err != nil {
		t.Fatal(err)
	}

	if !read.IsComplete() || read.Phase != PhaseComplete {
		t.Fatalf("journal = %+v", read)
	}

	if len(read.Steps) != len(steps)-1 {
		t.Fatalf("steps = %v, want %d entries", read.Steps, len(steps)-1)
	}

	if _, err = os.Stat(filepath.Join(directory, JournalFile+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary journal remains: %v", err)
	}
}

func TestJournalFailureIsRecorded(t *testing.T) {
	directory := t.TempDir()
	journal := NewJournal(testCluster, testID, 100)
	journal.CompleteStep(StepEtcd, StepKindConfig, 101)
	journal.Fail("etcdctl snapshot save failed", 102)

	if err := journal.Write(directory); err != nil {
		t.Fatal(err)
	}

	read, err := ReadJournal(directory)
	if err != nil {
		t.Fatal(err)
	}

	if read.Phase != PhaseFailed || read.IsComplete() {
		t.Fatalf("journal phase = %q complete=%v", read.Phase, read.IsComplete())
	}

	if read.Error == nil || *read.Error != "etcdctl snapshot save failed" {
		t.Fatalf("journal error = %v", read.Error)
	}

	if read.LastCompleted != StepEtcd || read.Current != StepKindConfig {
		t.Fatalf("journal steps = %q/%q", read.LastCompleted, read.Current)
	}
}

func TestCrashLeavesRunningJournal(t *testing.T) {
	directory := t.TempDir()
	journal := NewJournal(testCluster, testID, 100)
	journal.CompleteStep(StepEtcd, StepKindConfig, 101)

	if err := journal.Write(directory); err != nil {
		t.Fatal(err)
	}

	recovered, err := ReadJournal(directory)
	if err != nil {
		t.Fatal(err)
	}

	if recovered.Phase != PhaseRunning || recovered.IsComplete() || recovered.Current != StepKindConfig {
		t.Fatalf("recovered = %+v", recovered)
	}
}

func TestMissingJournalAndUnsupportedSchema(t *testing.T) {
	directory := t.TempDir()

	if _, err := ReadJournal(directory); err == nil || !strings.Contains(err.Error(), JournalFile) {
		t.Fatalf("missing journal error = %v", err)
	}

	journal := NewJournal(testCluster, testID, 100)
	journal.SchemaVersion = 7

	if err := journal.Write(directory); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadJournal(directory); err == nil || !strings.Contains(err.Error(), "schema_version 7") {
		t.Fatalf("unsupported schema error = %v", err)
	}
}

func TestStepAndPhaseNamesAreStable(t *testing.T) {
	if got := StepVMDisks.Display(); got != "vm-disks" {
		t.Fatalf("StepVMDisks.Display = %q", got)
	}

	if got := PhaseRunning.Display(); got != string(PhaseRunning) {
		t.Fatalf("PhaseRunning.Display = %q", got)
	}

	if got := StepKindPKI.Display(); got != "kind-pki" {
		t.Fatalf("StepKindPKI.Display = %q", got)
	}

	steps := AllJournalSteps()
	if len(steps) != 9 || steps[0] != StepIntent || steps[8] != StepCompleted {
		t.Fatalf("AllJournalSteps = %v", steps)
	}
}
