// Package restore verifies and replays snapshot state offline through
// injected commands.
//
// Restores are rendered as create.CommandSpec values and executed through a
// create.CommandRunner, so tests can assert the exact command sequence and
// exercise refusal paths against temporary snapshot trees without touching a
// cluster or host.
package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// DefaultKindReadyTimeout is the default wait for a recreated apiserver.
const DefaultKindReadyTimeout uint64 = 300

// RestorePath selects which restore procedure an operator asked for.
type RestorePath string

const (
	// RestorePathEtcd replays etcd into the running management plane.
	RestorePathEtcd RestorePath = "etcd"
	// RestorePathKindRecreate installs archived PKI and restores a recreated cluster.
	RestorePathKindRecreate RestorePath = "kind-recreate"
	// RestorePathCheck verifies the snapshot and reports the plan without mutation.
	RestorePathCheck RestorePath = "check"
)

// Display returns the lowercase path name used in reports and metadata.
func (p RestorePath) Display() string {
	return string(p)
}

// Valid reports whether p names a supported restore path.
func (p RestorePath) Valid() bool {
	return p == RestorePathEtcd || p == RestorePathCheck || p == RestorePathKindRecreate
}

// Validate rejects paths outside etcd, check, and kind-recreate.
func (p RestorePath) Validate() error {
	if p.Valid() {
		return nil
	}

	return fmt.Errorf("invalid restore path %q; expected etcd, check, or kind-recreate", p)
}

// ParseRestorePath parses and validates a restore path.
func ParseRestorePath(value string) (RestorePath, error) {
	path := RestorePath(value)
	if err := path.Validate(); err != nil {
		return "", err
	}

	return path, nil
}

// RestoreOptions are the knobs for one restore.
type RestoreOptions struct {
	// Path selects the restore procedure.
	Path RestorePath
	// KindReadyTimeout is seconds to wait for a recreated apiserver /healthz.
	KindReadyTimeout uint64
	// WorkingDirectory receives kind-recreate outputs and temporary state
	// when restoring from a published, immutable archive.
	WorkingDirectory string
}

// DefaultOptions returns the default restore options.
func DefaultOptions() RestoreOptions {
	return RestoreOptions{Path: RestorePathEtcd, KindReadyTimeout: DefaultKindReadyTimeout}
}

// DefaultRestoreOptions returns the default restore options.
func DefaultRestoreOptions() RestoreOptions {
	return DefaultOptions()
}

func normalizeOptions(options RestoreOptions) (RestoreOptions, error) {
	if options.Path == "" {
		options.Path = RestorePathEtcd
	}

	if err := options.Path.Validate(); err != nil {
		return RestoreOptions{}, err
	}

	if options.KindReadyTimeout == 0 {
		options.KindReadyTimeout = DefaultKindReadyTimeout
	}

	return options, nil
}

// RestoreRecord is one restore recorded in snapshot metadata.
type RestoreRecord = create.RestoreRecord

// RestoreReport describes what a restore or verification did.
type RestoreReport struct {
	Snapshot string   `json:"snapshot"`
	Path     string   `json:"path"`
	Verified bool     `json:"verified"`
	Problems []string `json:"problems"`
	Applied  bool     `json:"applied"`
	Lines    []string `json:"lines"`
}

func newReport(snapshot string, path RestorePath) RestoreReport {
	return RestoreReport{
		Snapshot: snapshot,
		Path:     path.Display(),
		Problems: []string{},
		Lines:    []string{},
	}
}

// Restore restores snapshot, or current/latest when snapshot is empty.
func Restore(
	ctx context.Context,
	layout create.SnapshotLayout,
	snapshot string,
	options RestoreOptions,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) (RestoreReport, error) {
	if err := ctx.Err(); err != nil {
		return RestoreReport{}, err
	}

	if err := layout.Validate(); err != nil {
		return RestoreReport{}, err
	}

	normalized, err := normalizeOptions(options)
	if err != nil {
		return RestoreReport{}, err
	}

	id, err := resolveRestoreID(layout, snapshot)
	if err != nil {
		return RestoreReport{}, err
	}

	if !create.IsSnapshotID(id) {
		return RestoreReport{}, fmt.Errorf(
			"%q is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ",
			id,
		)
	}

	directory := layout.SnapshotDir(id)
	if err := requireSnapshotDirectory(directory, id, layout.SnapshotsDir()); err != nil {
		return RestoreReport{}, err
	}

	return RestoreSnapshot(ctx, id, directory, normalized, runner, tools)
}

func resolveRestoreID(layout create.SnapshotLayout, snapshot string) (string, error) {
	if snapshot != "" {
		return snapshot, nil
	}

	if current, ok := CurrentSnapshotID(layout); ok {
		return current, nil
	}

	ids, err := ListIDs(layout)
	if err != nil {
		return "", err
	}

	if len(ids) == 0 {
		return "", errors.New("there is no snapshot to restore")
	}

	return ids[len(ids)-1], nil
}

func requireSnapshotDirectory(directory, id, snapshots string) error {
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshot %s does not exist under %s", id, snapshots)
	}

	if err != nil {
		return fmt.Errorf("inspect snapshot %s: %w", id, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("snapshot %s is not a real directory", id)
	}

	return nil
}

// RestoreSnapshot verifies and restores one snapshot directory.
func RestoreSnapshot(
	ctx context.Context,
	id, directory string,
	options RestoreOptions,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) (RestoreReport, error) {
	if err := ctx.Err(); err != nil {
		return RestoreReport{}, err
	}

	normalized, err := normalizeOptions(options)
	if err != nil {
		return RestoreReport{}, err
	}

	report := newReport(id, normalized.Path)

	metadata, err := readSnapshotMetadata(directory)
	if err != nil {
		return report, err
	}

	if err := validateRestoreInput(id, metadata); err != nil {
		return report, err
	}

	report, err = verifyRestoreInput(directory, metadata, report)
	if err != nil {
		return report, err
	}

	return dispatchRestore(ctx, directory, metadata, normalized, runner, tools, report)
}

func validateRestoreInput(id string, metadata create.Metadata) error {
	if metadata.ID != id {
		return fmt.Errorf("snapshot %s metadata names snapshot %s", id, metadata.ID)
	}

	if metadata.Status != create.StatusComplete {
		return fmt.Errorf(
			"snapshot %s is marked %s and cannot be restored",
			id,
			metadata.Status,
		)
	}

	return nil
}

func verifyRestoreInput(
	directory string,
	metadata create.Metadata,
	report RestoreReport,
) (RestoreReport, error) {
	problems, err := verifySnapshotFiles(directory, metadata)
	if err != nil {
		return report, err
	}

	if len(problems) > 0 {
		report.Problems = append([]string(nil), problems...)

		return report, fmt.Errorf(
			"snapshot %s failed verification: %s",
			report.Snapshot,
			strings.Join(report.Problems, "; "),
		)
	}

	report.Verified = true
	report.Lines = append(
		report.Lines,
		fmt.Sprintf("snapshot %s verified: %d file(s)", report.Snapshot, len(metadata.Files)),
	)

	return report, nil
}

func dispatchRestore(
	ctx context.Context,
	directory string,
	metadata create.Metadata,
	options RestoreOptions,
	runner create.CommandRunner,
	tools create.SnapshotTools,
	report RestoreReport,
) (RestoreReport, error) {
	switch options.Path {
	case RestorePathCheck:
		return planCheckReport(directory, metadata, report), nil
	case RestorePathKindRecreate:
		if !supportsKindRecreate(metadata) {
			return report, fmt.Errorf(
				"cannot restore %s: %s",
				report.Snapshot,
				KindRecreateLimitation,
			)
		}

		return restoreKindRecreate(ctx, directory, metadata, options, runner, tools, report)
	case RestorePathEtcd:
		return restoreEtcd(ctx, directory, metadata, runner, tools, report)
	default:
		return report, fmt.Errorf("invalid restore path %q", options.Path)
	}
}

func planCheckReport(
	directory string,
	metadata create.Metadata,
	report RestoreReport,
) RestoreReport {
	report.Lines = append(report.Lines, fmt.Sprintf(
		"would restore etcd revision %d from %s",
		metadata.Etcd.Revision,
		filepath.Join(directory, create.EtcdFile),
	))

	if metadata.KindPKI != nil {
		report.Lines = append(report.Lines, fmt.Sprintf(
			"the Kind control-plane PKI archive %s (%d bytes, taken on %s) restores the identity the keyspace was written with",
			metadata.KindPKI.File,
			metadata.KindPKI.Size,
			metadata.KindPKI.NodeIP,
		))
	} else {
		report.Lines = append(report.Lines, KindRecreateLimitation)
	}

	return report
}

// Verify verifies one snapshot, or every published snapshot when snapshot is
// empty, without changing the host.
func Verify(layout create.SnapshotLayout, snapshot string) ([]RestoreReport, error) {
	if err := layout.Validate(); err != nil {
		return nil, err
	}

	ids, err := verifyTargetIDs(layout, snapshot)
	if err != nil {
		return nil, err
	}

	reports := make([]RestoreReport, 0, len(ids))

	for _, id := range ids {
		directory := layout.SnapshotDir(id)
		if err := requireVerifyDirectory(directory, id); err != nil {
			return nil, err
		}

		reports = append(reports, verifySnapshotReport(id, directory))
	}

	return reports, nil
}

func verifyTargetIDs(layout create.SnapshotLayout, snapshot string) ([]string, error) {
	if snapshot == "" {
		return ListIDs(layout)
	}

	if !create.IsSnapshotID(snapshot) {
		return nil, fmt.Errorf(
			"%q is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ",
			snapshot,
		)
	}

	return []string{snapshot}, nil
}

func requireVerifyDirectory(directory, id string) error {
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshot %s does not exist", id)
	}

	if err != nil {
		return fmt.Errorf("inspect snapshot %s: %w", id, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("snapshot %s is not a real directory", id)
	}

	return nil
}

func verifySnapshotReport(id, directory string) RestoreReport {
	report := newReport(id, RestorePathCheck)

	metadata, err := readSnapshotMetadata(directory)
	if err != nil {
		report.Problems = []string{err.Error()}

		return report
	}

	if metadata.ID != id {
		report.Problems = []string{
			fmt.Sprintf("invalid snapshot metadata: id %q does not match snapshot %s", metadata.ID, id),
		}

		return report
	}

	problems, err := verifySnapshotFiles(directory, metadata)
	if err != nil {
		report.Problems = []string{err.Error()}

		return report
	}

	report.Verified = len(problems) == 0
	if problems == nil {
		problems = []string{}
	}

	report.Problems = problems

	verdict := "damaged"
	if report.Verified {
		verdict = "verified"
	}

	report.Lines = append(report.Lines, fmt.Sprintf(
		"%s: %d file(s), %s",
		metadata.Status,
		len(metadata.Files),
		verdict,
	))

	return report
}
