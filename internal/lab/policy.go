// Package lab contains conservative lifecycle admission policies. It performs
// no I/O and cannot mutate a lab; observations must be obtained under lease.
package lab

import (
	"encoding/hex"
	"fmt"
	"sort"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type Goal string

const (
	Up      Goal = "up"
	Down    Goal = "down"
	Inspect Goal = "inspect"
	Restore Goal = "restore"
)

type Decision string

const (
	Noop       Decision = "noop"
	Observe    Decision = "observe"
	Create     Decision = "create"
	Publish    Decision = "publish"
	Release    Decision = "release"
	Recover    Decision = "recover"
	Incomplete Decision = "incomplete"
)

type Disk struct {
	ID    string
	Owner ownership.Identity
}
type Observation struct {
	Known               bool
	Dirty               bool
	Owner               ownership.Identity
	Healthy             bool
	Absent              bool
	NamedSnapshot       string
	RestoredSnapshotID  string
	VerifiedSnapshotID  string
	SnapshotOwner       ownership.Identity
	SnapshotScope       string
	SnapshotPlanDigest  string
	SnapshotAvailable   bool
	SnapshotVerified    bool
	SnapshotPublished   bool
	PublishedSnapshotID string
	PublishedOwner      ownership.Identity
	PublishedPlanDigest string
	PublishedScope      string
	DisksReleased       bool
	ExpectedDisks       []Disk
	ActualDisks         []Disk
	ManagementReady     bool
	WorkloadReady       bool
	SentinelVerified    bool
}

// Decide refuses uncertainty and never treats failed named restore as fresh up.
func Decide(goal Goal, want ownership.Identity, o Observation) (Decision, error) {
	if goal == Inspect {
		return Observe, nil
	}

	if err := validateLabGoal(goal, want, o); err != nil {
		return "", err
	}

	switch goal {
	case Up:
		return decideStart(o)
	case Down:
		return decideShutdown(want, o)
	case Restore:
		return decideRestore(o)
	}

	panic("unreachable")
}

func decideShutdown(want ownership.Identity, o Observation) (Decision, error) {
	if o.DisksReleased {
		if !o.SnapshotPublished || !o.SnapshotVerified {
			return "", fmt.Errorf("release without verified publication")
		}

		return Noop, nil
	}

	if err := ValidateDisks(want, o.ExpectedDisks, o.ActualDisks); err != nil {
		return "", err
	}

	if o.SnapshotPublished {
		if !o.SnapshotVerified {
			return "", fmt.Errorf("publication not verified")
		}

		return Release, nil
	}

	return Publish, nil
}

func decideStart(o Observation) (Decision, error) {
	if o.NamedSnapshot != "" {
		if o.RestoredSnapshotID == o.NamedSnapshot {
			if o.ManagementReady && o.WorkloadReady && o.SentinelVerified {
				return Noop, nil
			}

			return Incomplete, nil
		}

		return Recover, nil
	}

	if o.Healthy {
		return Noop, nil
	}

	if !o.Absent {
		return "", fmt.Errorf("unhealthy existing lab requires recovery")
	}

	return Create, nil
}

func decideRestore(o Observation) (Decision, error) {
	if !o.SnapshotAvailable || !o.SnapshotVerified {
		return "", fmt.Errorf("snapshot unavailable or unverified")
	}

	if o.RestoredSnapshotID == "" {
		return Recover, nil
	}

	if o.NamedSnapshot != "" && o.RestoredSnapshotID != o.NamedSnapshot {
		return "", fmt.Errorf("restored snapshot identity mismatch")
	}

	if !o.ManagementReady || !o.WorkloadReady || !o.SentinelVerified {
		return Incomplete, nil
	}

	return Noop, nil
}

func validateLabGoal(goal Goal, want ownership.Identity, o Observation) error {
	if goal != Up && goal != Down && goal != Restore {
		return fmt.Errorf("unknown goal %q", goal)
	}

	if !o.Known || o.Dirty {
		return fmt.Errorf("inventory unknown or lab dirty")
	}

	if err := want.Match(o.Owner); err != nil {
		return fmt.Errorf("identity mismatch: %w", err)
	}

	if o.NamedSnapshot != "" && (!o.SnapshotAvailable || !o.SnapshotVerified) {
		return fmt.Errorf("named snapshot unavailable or unverified")
	}

	return nil
}

// ValidateDisks requires exact identities, including owner and generation.
func ValidateDisks(want ownership.Identity, expected, actual []Disk) error {
	if len(expected) == 0 || len(expected) != len(actual) {
		return fmt.Errorf("disk inventory mismatch")
	}

	set, err := expectedDiskOwners(want, expected)
	if err != nil {
		return err
	}

	for _, d := range actual {
		owner, ok := set[d.ID]
		if !ok {
			return fmt.Errorf("unknown or duplicate disk %q", d.ID)
		}

		if err := owner.Match(d.Owner); err != nil {
			return fmt.Errorf("actual disk owner: %w", err)
		}

		delete(set, d.ID)
	}

	if len(set) != 0 {
		return fmt.Errorf("missing disk")
	}

	return nil
}

func expectedDiskOwners(want ownership.Identity, expected []Disk) (map[string]ownership.Identity, error) {
	set := map[string]ownership.Identity{}

	for _, d := range expected {
		if d.ID == "" {
			return nil, fmt.Errorf("empty disk ID")
		}

		if _, ok := set[d.ID]; ok {
			return nil, fmt.Errorf("duplicate expected disk")
		}

		if err := want.Match(d.Owner); err != nil {
			return nil, fmt.Errorf("expected disk owner: %w", err)
		}

		set[d.ID] = d.Owner
	}

	return set, nil
}

type Snapshot struct {
	ID           string
	Complete     bool
	Current      bool
	Pinned       bool
	Dependencies []string
}

// Retain plans removals only when the caller provides a complete inventory.
// A dependency protects its target even if the referencing snapshot is removed.
func Retain(entries []Snapshot, keep int, inventoryComplete bool) ([]string, error) {
	if !inventoryComplete || keep < 1 {
		return nil, fmt.Errorf("unknown inventory or invalid retention")
	}

	seen := map[string]bool{}

	protected := map[string]bool{}
	if err := validateRetentionEntries(entries, seen, protected); err != nil {
		return nil, err
	}

	for id := range protected {
		if !seen[id] {
			return nil, fmt.Errorf("unknown snapshot dependency %q", id)
		}
	}

	ordered := append([]Snapshot(nil), entries...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID > ordered[j].ID })

	var (
		eligible int
		remove   []string
	)

	for _, s := range ordered {
		if !s.Complete {
			continue
		}

		eligible++
		if eligible > keep && !protected[s.ID] {
			remove = append(remove, s.ID)
		}
	}

	return remove, nil
}

func validateRetentionEntries(entries []Snapshot, seen, protected map[string]bool) error {
	for _, s := range entries {
		if _, err := time.Parse("2006-01-02T15-04-05Z", s.ID); err != nil {
			return fmt.Errorf("invalid snapshot ID %q", s.ID)
		}

		if s.ID == "" || seen[s.ID] {
			return fmt.Errorf("invalid snapshot inventory")
		}

		seen[s.ID] = true
		if !s.Complete || s.Current || s.Pinned {
			protected[s.ID] = true
		}

		for _, d := range s.Dependencies {
			protected[d] = true
		}
	}

	return nil
}

// ValidatePublication binds a published root-disk snapshot to this operation.
func ValidatePublication(want ownership.Identity, digest string, o Observation) error {
	if !o.SnapshotPublished || !o.SnapshotVerified || o.PublishedSnapshotID == "" || o.PublishedScope != rootDiskLabel ||
		o.PublishedPlanDigest != digest {
		return fmt.Errorf("snapshot publication is not verified for this operation")
	}

	if err := want.Match(o.PublishedOwner); err != nil {
		return fmt.Errorf("snapshot owner mismatch: %w", err)
	}

	return nil
}

// ValidateRestore binds a selected snapshot to the verified owner and scope.
func ValidateRestore(want ownership.Identity, o Observation) error {
	if !o.SnapshotAvailable || !o.SnapshotVerified || o.VerifiedSnapshotID == "" || o.SnapshotScope != rootDiskLabel ||
		len(o.SnapshotPlanDigest) != 64 {
		return fmt.Errorf("snapshot identity, scope or provenance is unverified")
	}

	if _, err := hex.DecodeString(o.SnapshotPlanDigest); err != nil {
		return fmt.Errorf("invalid snapshot provenance digest")
	}

	if o.NamedSnapshot != "" && o.NamedSnapshot != o.VerifiedSnapshotID {
		return fmt.Errorf("selected snapshot does not match request")
	}

	if err := want.Match(o.SnapshotOwner); err != nil {
		return fmt.Errorf("snapshot owner mismatch: %w", err)
	}

	return nil
}
