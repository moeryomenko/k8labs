package create

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// JournalPhase is the lifecycle state recorded in journal.json.
type JournalPhase string

const (
	// PhaseRunning means the snapshot is being built.
	PhaseRunning JournalPhase = "running"
	// PhaseComplete means every step finished and publication may proceed.
	PhaseComplete JournalPhase = "complete"
	// PhaseFailed means the operation failed and must be discarded.
	PhaseFailed JournalPhase = "failed"
)

// Display returns the lowercase phase name.
func (p JournalPhase) Display() string {
	return string(p)
}

// JournalStep names one step of the snapshot pipeline.
type JournalStep string

const (
	// StepIntent records that the staging directory names the operation.
	StepIntent JournalStep = "intent"
	// StepEtcd records that etcd.db was captured.
	StepEtcd JournalStep = "etcd"
	// StepKindConfig records that the Kind configuration was captured.
	StepKindConfig JournalStep = "kind_config"
	// StepCAPIState records that Cluster API objects were captured.
	StepCAPIState JournalStep = "capi_state"
	// StepKindPKI records that the Kind PKI archive was captured.
	StepKindPKI JournalStep = "kind_pki"
	// StepVMDisks records that every VM disk was copied.
	StepVMDisks JournalStep = "vm_disks"
	// StepMetadata records that metadata.json was written.
	StepMetadata JournalStep = "metadata"
	// StepSync records that the tree was flushed.
	StepSync JournalStep = "sync"
	// StepCompleted records that the journal is complete.
	StepCompleted JournalStep = "completed"
)

// Display returns the hyphenated step name used in progress and step maps.
func (s JournalStep) Display() string {
	switch s {
	case StepKindConfig:
		return "kind-config"
	case StepCAPIState:
		return "capi-state"
	case StepKindPKI:
		return "kind-pki"
	case StepVMDisks:
		return "vm-disks"
	default:
		return string(s)
	}
}

// AllJournalSteps returns every step in execution order.
func AllJournalSteps() []JournalStep {
	return []JournalStep{
		StepIntent,
		StepEtcd,
		StepKindConfig,
		StepCAPIState,
		StepKindPKI,
		StepVMDisks,
		StepMetadata,
		StepSync,
		StepCompleted,
	}
}

// Journal is the journal.json document written beside every snapshot.
type Journal struct {
	SchemaVersion int               `json:"schema_version"`
	Snapshot      string            `json:"snapshot"`
	Cluster       string            `json:"cluster"`
	PID           uint32            `json:"pid"`
	StartedAt     uint64            `json:"started_at"`
	UpdatedAt     uint64            `json:"updated_at"`
	Phase         JournalPhase      `json:"phase"`
	LastCompleted JournalStep       `json:"last_completed"`
	Current       JournalStep       `json:"current"`
	Steps         map[string]uint64 `json:"steps"`
	Error         *string           `json:"error"`
}

// JournalSchemaVersion is the journal document version written here.
const JournalSchemaVersion = 1

// NewJournal returns a running journal for a snapshot about to start.
func NewJournal(cluster, snapshot string, startedAt uint64) Journal {
	return Journal{
		SchemaVersion: JournalSchemaVersion,
		Snapshot:      snapshot,
		Cluster:       cluster,
		PID:           processID(),
		StartedAt:     startedAt,
		UpdatedAt:     startedAt,
		Phase:         PhaseRunning,
		LastCompleted: StepIntent,
		Current:       StepEtcd,
		Steps:         map[string]uint64{},
	}
}

func processID() uint32 {
	pid := os.Getpid()
	if pid < 0 {
		return 0
	}

	if int64(pid) > math.MaxUint32 {
		return math.MaxUint32
	}

	return uint32(pid) // #nosec G115 -- bounded to uint32 above.
}

// CompleteStep records step as finished at now and points current at next.
func (j *Journal) CompleteStep(step, next JournalStep, now uint64) {
	if j.Steps == nil {
		j.Steps = map[string]uint64{}
	}

	j.Steps[step.Display()] = now
	j.LastCompleted = step
	j.Current = next
	j.UpdatedAt = now

	if step == StepCompleted {
		j.Phase = PhaseComplete
	}
}

// Fail records a failure description and timestamp.
func (j *Journal) Fail(message string, now uint64) {
	j.Phase = PhaseFailed
	j.Error = &message
	j.UpdatedAt = now
}

// IsComplete reports whether the snapshot reached its commit point.
func (j Journal) IsComplete() bool {
	return j.Phase == PhaseComplete && j.LastCompleted == StepCompleted
}

// Write atomically replaces journal.json in directory and syncs it.
func (j Journal) Write(directory string) error {
	path := filepath.Join(directory, JournalFile)
	temporary := filepath.Join(directory, JournalFile+".tmp")

	rendered, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("render journal: %w", err)
	}

	rendered = append(rendered, '\n')

	if err := WriteSynced(temporary, rendered); err != nil {
		return err
	}

	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}

	return fsyncDir(directory)
}

// ReadJournal reads and checks journal.json from directory.
func ReadJournal(directory string) (Journal, error) {
	path := filepath.Join(directory, JournalFile)

	contents, err := os.ReadFile(path)
	if err != nil {
		return Journal{}, fmt.Errorf("read %s: %w", path, err)
	}

	var journal Journal
	if err := json.Unmarshal(contents, &journal); err != nil {
		return Journal{}, fmt.Errorf("invalid journal %s: %w", path, err)
	}

	if journal.SchemaVersion != JournalSchemaVersion {
		return Journal{}, fmt.Errorf(
			"journal %s has schema_version %d; this build requires %d",
			path,
			journal.SchemaVersion,
			JournalSchemaVersion,
		)
	}

	return journal, nil
}

func failJournalBestEffort(journal *Journal, directory, message string, now uint64) {
	journal.Fail(message, now)

	if err := journal.Write(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
}
