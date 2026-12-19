package restore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// Manager scopes snapshot store operations to one cluster layout.
type Manager struct {
	Layout create.SnapshotLayout
}

// NewManager returns a manager for cluster under root.
func NewManager(root, cluster string) Manager {
	return Manager{Layout: create.NewSnapshotLayout(root, cluster)}
}

// IDs returns published snapshot ids, oldest first.
func (m Manager) IDs() ([]string, error) {
	return ListIDs(m.Layout)
}

// CurrentID returns the snapshot id the current link points at, when valid.
func (m Manager) CurrentID() (string, bool) {
	return CurrentSnapshotID(m.Layout)
}

// Restore restores one snapshot, or current/latest when snapshot is empty.
func (m Manager) Restore(
	ctx context.Context,
	snapshot string,
	options RestoreOptions,
	runner create.CommandRunner,
	tools create.SnapshotTools,
) (RestoreReport, error) {
	return Restore(ctx, m.Layout, snapshot, options, runner, tools)
}

// Verify verifies one snapshot, or every published snapshot when snapshot is
// empty.
func (m Manager) Verify(snapshot string) ([]RestoreReport, error) {
	return Verify(m.Layout, snapshot)
}

// RemoveAll removes every published snapshot and the current link.
func (m Manager) RemoveAll() ([]string, error) {
	return RemoveAll(m.Layout)
}

// PrepareRecreate writes the Kind configuration used by a recreated restore.
func (m Manager) PrepareRecreate(id string) (string, error) {
	return PrepareRecreate(m.Layout, id)
}

// ListIDs returns published snapshot ids under layout, oldest first.
func ListIDs(layout create.SnapshotLayout) ([]string, error) {
	if err := layout.Validate(); err != nil {
		return nil, err
	}

	directory := layout.SnapshotsDir()

	entries, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read snapshot directory %s: %w", directory, err)
	}

	ids := []string{}

	for _, entry := range entries {
		if !isPublishedSnapshotEntry(entry) {
			continue
		}

		ids = append(ids, entry.Name())
	}

	sort.Strings(ids)

	return ids, nil
}

func isPublishedSnapshotEntry(entry os.DirEntry) bool {
	return create.IsSnapshotID(entry.Name()) && entry.IsDir() &&
		entry.Type()&os.ModeSymlink == 0
}

// CurrentSnapshotID returns the snapshot id the current link points at, when
// the link target names a valid snapshot id.
func CurrentSnapshotID(layout create.SnapshotLayout) (string, bool) {
	if err := layout.Validate(); err != nil {
		return "", false
	}

	target, err := os.Readlink(layout.CurrentLink())
	if err != nil {
		return "", false
	}

	name := filepath.Base(target)
	if !create.IsSnapshotID(name) {
		return "", false
	}

	return name, true
}

// RemoveAll removes every published snapshot and the current link for the
// cluster. It returns the removed snapshot ids in sorted order.
func RemoveAll(layout create.SnapshotLayout) ([]string, error) {
	if err := layout.Validate(); err != nil {
		return nil, err
	}

	ids, err := ListIDs(layout)
	if err != nil {
		return nil, err
	}

	for _, id := range ids {
		if err := os.RemoveAll(layout.SnapshotDir(id)); err != nil {
			return nil, fmt.Errorf("remove snapshot %s: %w", id, err)
		}
	}

	if err := removeFile(layout.CurrentLink()); err != nil {
		return nil, err
	}

	if info, statErr := os.Stat(layout.SnapshotsDir()); statErr == nil && info.IsDir() {
		if err := syncDirectory(layout.SnapshotsDir()); err != nil {
			return nil, err
		}
	}

	return ids, nil
}

// PrepareRecreate writes the Kind configuration used by a recreated restore
// and returns its path.
func PrepareRecreate(layout create.SnapshotLayout, id string) (string, error) {
	if err := layout.Validate(); err != nil {
		return "", err
	}

	if !create.IsSnapshotID(id) {
		return "", fmt.Errorf(
			"%q is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ",
			id,
		)
	}

	directory := layout.SnapshotDir(id)
	if err := requireSnapshotDirectory(directory, id, layout.SnapshotsDir()); err != nil {
		return "", err
	}

	if _, err := readSnapshotMetadata(directory); err != nil {
		return "", err
	}

	work := filepath.Join(layout.OverlayDir(), "recreate")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", fmt.Errorf("create recreate workspace %s: %w", work, err)
	}

	path := filepath.Join(layout.OverlayDir(), "kind-restore.yaml")
	if err := writeSyncedFile(path, []byte(RecreateKindConfig(work))); err != nil {
		return "", err
	}

	return path, nil
}
