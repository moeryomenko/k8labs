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

var owner = ownership.Identity{Installation: "disposable-disk", Network: "none", ClusterUID: "cluster", OwnerUID: "guest", Generation: 1}

type adapter struct {
	dir      string
	metadata snapshot.Metadata
	calls    []lab.Decision
}

func (a *adapter) Observe(_ context.Context, goal lab.Goal) (lab.Observation, error) {
	_, statErr := os.Stat(filepath.Join(a.dir, "vm-disk.qcow2"))
	valid := snapshot.VerifyFiles(a.dir, a.metadata) == nil
	if goal == lab.Down {
		expected := []lab.Disk{{ID: "vm-disk.qcow2", Owner: owner}}
		var actual []lab.Disk
		if statErr == nil {
			actual = append(actual, expected[0])
		}
		return lab.Observation{Known: true, Owner: owner, ExpectedDisks: expected, ActualDisks: actual}, nil
	}
	return lab.Observation{Known: true, Owner: owner, NamedSnapshot: "2026-10-15T12-00-00Z", SnapshotAvailable: statErr == nil, SnapshotVerified: valid, VerifiedSnapshotID: "2026-10-15T12-00-00Z", SnapshotOwner: owner, SnapshotScope: "root-disk", SnapshotPlanDigest: strings.Repeat("a", 64)}, nil
}
func exerciseMissingDown(root string, m snapshot.Metadata) error {
	state := filepath.Join(root, "executor-down-missing")
	if err := os.Mkdir(state, 0700); err != nil {
		return err
	}
	link := filepath.Join(state, "current")
	if err := os.Symlink("previous", link); err != nil {
		return err
	}
	a := &adapter{dir: root, metadata: m}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	journal := filepath.Join(state, "journal")
	e := lab.Executor{LeaseDir: state, JournalPath: journal, PlanDigest: strings.Repeat("a", 64), OperationKey: "down-missing", Owner: owner, Adapter: a}
	if err := e.Run(ctx, lab.Down); err == nil {
		return errors.New("missing disk down accepted")
	}
	if len(a.calls) != 0 {
		return errors.New("missing disk invoked effects")
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		return errors.New("missing disk created journal")
	}
	target, err := os.Readlink(link)
	if err != nil || target != "previous" {
		return errors.New("missing disk changed current")
	}
	for _, name := range []string{"published", "deleted", "created"} {
		if _, err := os.Stat(filepath.Join(state, name)); !os.IsNotExist(err) {
			return fmt.Errorf("missing disk caused %s", name)
		}
	}
	return nil
}
func (a *adapter) Intent(context.Context, lab.Decision) (json.RawMessage, json.RawMessage, error) {
	return json.RawMessage(`{"absent":true}`), json.RawMessage(`{"generation":1}`), nil
}
func (a *adapter) InspectEffect(context.Context, lab.Decision) (ownership.Identity, bool, json.RawMessage, error) {
	return owner, false, json.RawMessage(`{"restored":false}`), nil
}
func (a *adapter) ApplyEffect(_ context.Context, d lab.Decision, _ string) (json.RawMessage, error) {
	a.calls = append(a.calls, d)
	return nil, errors.New("fixture restore disabled")
}
func exerciseExecutor(root string, m snapshot.Metadata, label string, wantValid bool) error {
	state := filepath.Join(root, "executor-"+label)
	if err := os.Mkdir(state, 0700); err != nil {
		return err
	}
	link := filepath.Join(state, "current")
	if err := os.Symlink("previous", link); err != nil {
		return err
	}
	a := &adapter{dir: root, metadata: m}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e := lab.Executor{LeaseDir: state, JournalPath: filepath.Join(state, "journal"), PlanDigest: strings.Repeat("a", 64), OperationKey: "restore-" + label, Owner: owner, Adapter: a}
	err := e.Run(ctx, lab.Up)
	if err == nil {
		return errors.New("restore unexpectedly succeeded")
	}
	if wantValid {
		if len(a.calls) != 1 || a.calls[0] != lab.Recover || !strings.Contains(err.Error(), "fixture restore disabled") {
			return fmt.Errorf("verified case did not select guarded restore: %v %w", a.calls, err)
		}
	} else if len(a.calls) != 0 {
		return fmt.Errorf("unverified snapshot invoked effect: %v", a.calls)
	}
	target, err := os.Readlink(link)
	if err != nil || target != "previous" {
		return errors.New("current link changed")
	}
	for _, name := range []string{"published", "deleted", "created"} {
		if _, err = os.Stat(filepath.Join(state, name)); !os.IsNotExist(err) {
			return fmt.Errorf("unexpected %s effect", name)
		}
	}
	return nil
}

func run(path string) (result error) {
	if !filepath.IsAbs(path) {
		return errors.New("absolute image required")
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), "observation-")
	if err != nil {
		return err
	}
	cleanup, err := tempfile.New(dir, true)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, cleanup.Close()) }()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	disk := filepath.Join(dir, "vm-disk.qcow2")
	out, err := os.OpenFile(disk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), f)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	marker := []byte("fixture metadata\n")
	if err = os.WriteFile(filepath.Join(dir, "metadata"), marker, 0600); err != nil {
		return err
	}
	markerHash := sha256.Sum256(marker)
	m := snapshot.Metadata{Paths: snapshot.Paths{Etcd: metadataLabel, KindConfig: metadataLabel, CAPIState: metadataLabel, Journal: metadataLabel}, Files: []snapshot.File{{Name: metadataLabel, Size: uint64(len(marker)), SHA256: hex.EncodeToString(markerHash[:])}, {Name: "vm-disk.qcow2", Size: uint64(size), SHA256: hex.EncodeToString(hash.Sum(nil))}}, VMDisks: json.RawMessage(`[{"file":"vm-disk.qcow2"}]`)}
	if err = snapshot.VerifyFiles(dir, m); err != nil {
		return fmt.Errorf("valid disk rejected: %w", err)
	}
	if err = exerciseExecutor(dir, m, "verified", true); err != nil {
		return err
	}
	if err = os.Remove(disk); err != nil {
		return err
	}
	if err = snapshot.VerifyFiles(dir, m); err == nil {
		return errors.New("missing disk accepted")
	}
	if err = exerciseExecutor(dir, m, "missing", false); err != nil {
		return err
	}
	if err = exerciseMissingDown(dir, m); err != nil {
		return err
	}
	if err = os.WriteFile(disk, []byte("corrupt"), 0600); err != nil {
		return err
	}
	if err = snapshot.VerifyFiles(dir, m); err == nil {
		return errors.New("corrupt disk accepted")
	}
	if err = exerciseExecutor(dir, m, "corrupt", false); err != nil {
		return err
	}
	return nil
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
