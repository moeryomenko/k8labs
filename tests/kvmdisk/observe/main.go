//go:build linux

// observe exercises snapshot checksum observation using only temporary files.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/tempfile"

	"github.com/moeryomenko/k8labs/internal/lab"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

func fixtureOwner() ownership.Identity {
	return ownership.Identity{
		Installation: "disposable-disk",
		Network:      "none",
		ClusterUID:   "cluster",
		OwnerUID:     "guest",
		Generation:   1,
	}
}

type adapter struct {
	dir      string
	metadata snapshot.Metadata
	calls    []lab.Decision
}

func (a *adapter) Observe(_ context.Context, goal lab.Goal) (lab.Observation, error) {
	_, statErr := os.Stat(filepath.Join(a.dir, "vm-disk.qcow2"))
	valid := snapshot.VerifyFiles(a.dir, a.metadata) == nil

	if goal == lab.Down {
		expected := []lab.Disk{{ID: "vm-disk.qcow2", Owner: fixtureOwner()}}

		var actual []lab.Disk
		if statErr == nil {
			actual = append(actual, expected[0])
		}

		return lab.Observation{Known: true, Owner: fixtureOwner(), ExpectedDisks: expected, ActualDisks: actual}, nil
	}

	return lab.Observation{
		Known:              true,
		Owner:              fixtureOwner(),
		NamedSnapshot:      "2026-10-15T12-00-00Z",
		SnapshotAvailable:  statErr == nil,
		SnapshotVerified:   valid,
		VerifiedSnapshotID: "2026-10-15T12-00-00Z",
		SnapshotOwner:      fixtureOwner(),
		SnapshotScope:      "root-disk",
		SnapshotPlanDigest: strings.Repeat("a", 64),
	}, nil
}

func prepareExecutorState(base *os.Root, stateName string) (string, error) {
	if err := base.Mkdir(stateName, 0o700); err != nil {
		return "", err
	}

	link := filepath.Join(stateName, "current")
	if err := base.Symlink("previous", link); err != nil {
		return "", err
	}

	return link, nil
}

func exerciseMissingDown(root string, m snapshot.Metadata) error {
	base, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = base.Close() }()

	const stateName = "executor-down-missing"

	state := filepath.Join(root, stateName)

	link, err := prepareExecutorState(base, stateName)
	if err != nil {
		return err
	}

	a := &adapter{dir: root, metadata: m}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	journal := filepath.Join(state, "journal")

	e := lab.Executor{
		LeaseDir:     state,
		JournalPath:  journal,
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "down-missing",
		Owner:        fixtureOwner(),
		Adapter:      a,
	}
	if err := e.Run(ctx, lab.Down); err == nil {
		return errors.New("missing disk down accepted")
	}

	if len(a.calls) != 0 {
		return errors.New("missing disk invoked effects")
	}

	return verifyMissingDownState(base, stateName, link)
}

func verifyMissingDownState(base *os.Root, stateName, link string) error {
	if _, err := base.Stat(filepath.Join(stateName, "journal")); !os.IsNotExist(err) {
		return errors.New("missing disk created journal")
	}

	target, err := base.Readlink(link)
	if err != nil || target != "previous" {
		return errors.New("missing disk changed current")
	}

	for _, name := range []string{"published", "deleted", "created"} {
		if _, err := base.Stat(filepath.Join(stateName, name)); !os.IsNotExist(err) {
			return fmt.Errorf("missing disk caused %s", name)
		}
	}

	return nil
}

func (a *adapter) Intent(context.Context, lab.Decision) (before, after json.RawMessage, resultErr error) {
	return json.RawMessage(`{"absent":true}`), json.RawMessage(`{"generation":1}`), nil
}

func (a *adapter) InspectEffect(
	context.Context,
	lab.Decision,
) (identity ownership.Identity, matches bool, evidence json.RawMessage, resultErr error) {
	return fixtureOwner(), false, json.RawMessage(`{"restored":false}`), nil
}

func (a *adapter) ApplyEffect(_ context.Context, d lab.Decision, _ string) (json.RawMessage, error) {
	a.calls = append(a.calls, d)
	return nil, errors.New("fixture restore disabled")
}

func exerciseExecutor(root string, m snapshot.Metadata, label string, wantValid bool) error {
	if label != "verified" && label != "missing" && label != "corrupt" {
		return errors.New("invalid fixture label")
	}

	base, err := os.OpenRoot(root)
	if err != nil {
		return err
	}

	defer func() { _ = base.Close() }()

	stateName := "executor-" + label
	state := filepath.Join(root, stateName)

	link, err := prepareExecutorState(base, stateName)
	if err != nil {
		return err
	}

	a := &adapter{dir: root, metadata: m}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	e := lab.Executor{
		LeaseDir:     state,
		JournalPath:  filepath.Join(state, "journal"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "restore-" + label,
		Owner:        fixtureOwner(),
		Adapter:      a,
	}

	err = e.Run(ctx, lab.Up)
	if err == nil {
		return errors.New("restore unexpectedly succeeded")
	}

	if err := checkRestoreCalls(a.calls, wantValid, err); err != nil {
		return err
	}

	return verifyExecutorCleanup(base, stateName, link)
}

func checkRestoreCalls(calls []lab.Decision, wantValid bool, runErr error) error {
	if wantValid {
		if len(calls) != 1 || calls[0] != lab.Recover || !strings.Contains(runErr.Error(), "fixture restore disabled") {
			return fmt.Errorf("verified case did not select guarded restore: %v %w", calls, runErr)
		}
	} else if len(calls) != 0 {
		return fmt.Errorf("unverified snapshot invoked effect: %v", calls)
	}

	return nil
}

func verifyExecutorCleanup(base *os.Root, stateName, link string) error {
	target, err := base.Readlink(link)
	if err != nil || target != "previous" {
		return errors.New("current link changed")
	}

	for _, name := range []string{"published", "deleted", "created"} {
		if _, err := base.Stat(filepath.Join(stateName, name)); !os.IsNotExist(err) {
			return fmt.Errorf("unexpected %s effect", name)
		}
	}

	return nil
}

func run(path string) (result error) {
	dir, cleanup, err := prepareObservationDir(path)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, cleanup.Close()) }()
	// #nosec G703 -- The caller selects the exact image to observe.
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}

	defer func() {
		if e := root.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()

	m, err := writeObservationDisk(root, dir, f)
	if err != nil {
		return err
	}

	return verifyObservationStates(dir, root, m)
}

func prepareObservationDir(path string) (string, *tempfile.Cleanup, error) {
	if !filepath.IsAbs(path) {
		return "", nil, errors.New("absolute image required")
	}

	dir, err := os.MkdirTemp(filepath.Dir(path), "observation-")
	if err != nil {
		return "", nil, err
	}

	cleanup, err := tempfile.New(dir, true)
	if err != nil {
		return "", nil, err
	}

	return dir, cleanup, nil
}

func writeObservationDisk(root *os.Root, dir string, source io.Reader) (snapshot.Metadata, error) {
	out, err := root.OpenFile("vm-disk.qcow2", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return snapshot.Metadata{}, err
	}

	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), source)
	closeErr := out.Close()

	if err != nil {
		return snapshot.Metadata{}, err
	}

	if closeErr != nil {
		return snapshot.Metadata{}, closeErr
	}

	if size < 0 {
		return snapshot.Metadata{}, errors.New("negative copied disk size")
	}

	marker := []byte("fixture metadata\n")
	if err := root.WriteFile(metadataLabel, marker, 0o600); err != nil {
		return snapshot.Metadata{}, err
	}

	markerHash := sha256.Sum256(marker)

	m := snapshot.Metadata{
		Paths: snapshot.Paths{
			Etcd:       metadataLabel,
			KindConfig: metadataLabel,
			CAPIState:  metadataLabel,
			Journal:    metadataLabel,
		},
		Files: []snapshot.File{
			{Name: metadataLabel, Size: uint64(len(marker)), SHA256: hex.EncodeToString(markerHash[:])},
			{Name: "vm-disk.qcow2", Size: uint64(size), SHA256: hex.EncodeToString(hash.Sum(nil))},
		},
		VMDisks: json.RawMessage(`[{"file":"vm-disk.qcow2"}]`),
	}
	if err := snapshot.VerifyFiles(dir, m); err != nil {
		return snapshot.Metadata{}, fmt.Errorf("valid disk rejected: %w", err)
	}

	return m, nil
}

func verifyObservationStates(dir string, root *os.Root, m snapshot.Metadata) error {
	if err := exerciseExecutor(dir, m, "verified", true); err != nil {
		return err
	}

	if err := root.Remove("vm-disk.qcow2"); err != nil {
		return err
	}

	if err := snapshot.VerifyFiles(dir, m); err == nil {
		return errors.New("missing disk accepted")
	}

	if err := exerciseExecutor(dir, m, "missing", false); err != nil {
		return err
	}

	if err := exerciseMissingDown(dir, m); err != nil {
		return err
	}

	if err := root.WriteFile("vm-disk.qcow2", []byte("corrupt"), 0o600); err != nil {
		return err
	}

	if err := snapshot.VerifyFiles(dir, m); err == nil {
		return errors.New("corrupt disk accepted")
	}

	return exerciseExecutor(dir, m, "corrupt", false)
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "expected image")
		os.Exit(2)
	}

	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Println("DISK-PASS executor-verified-missing-corrupt-no-effects")
}
