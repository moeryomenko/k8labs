package create

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

// SnapshotLayout describes one cluster's snapshot store layout.
type SnapshotLayout struct {
	Root    string
	Cluster string
}

// NewSnapshotLayout returns the layout for cluster under root.
func NewSnapshotLayout(root, cluster string) SnapshotLayout {
	return SnapshotLayout{Root: root, Cluster: cluster}
}

// Validate checks that the layout can name a cluster directory safely.
func (l SnapshotLayout) Validate() error {
	if l.Root == "" {
		return errors.New("missing snapshot store root")
	}

	if l.Cluster == "" || l.Cluster == "." || l.Cluster == ".." ||
		filepath.Base(l.Cluster) != l.Cluster {
		return fmt.Errorf("invalid snapshot cluster %q", l.Cluster)
	}

	return nil
}

// ClusterDir returns the cluster directory under the store root.
func (l SnapshotLayout) ClusterDir() string {
	return filepath.Join(l.Root, l.Cluster)
}

// SnapshotsDir returns the published snapshot directory.
func (l SnapshotLayout) SnapshotsDir() string {
	return filepath.Join(l.ClusterDir(), SnapshotsDir)
}

// StagingDir returns the staging directory for the cluster.
func (l SnapshotLayout) StagingDir() string {
	return filepath.Join(l.ClusterDir(), StagingDir)
}

// CurrentLink returns the path of the current snapshot symlink.
func (l SnapshotLayout) CurrentLink() string {
	return filepath.Join(l.ClusterDir(), CurrentLink)
}

// OverlayDir returns the VM overlay directory for the cluster.
func (l SnapshotLayout) OverlayDir() string {
	return filepath.Join(l.ClusterDir(), OverlayDir)
}

// SnapshotDir returns the published directory for id.
func (l SnapshotLayout) SnapshotDir(id string) string {
	return filepath.Join(l.SnapshotsDir(), id)
}

// StagingSnapshotDir returns the staging directory for id.
func (l SnapshotLayout) StagingSnapshotDir(id string) string {
	return filepath.Join(l.StagingDir(), id)
}

// Ensure creates the cluster store directories when they do not exist.
func (l SnapshotLayout) Ensure() error {
	if err := l.Validate(); err != nil {
		return err
	}

	for _, directory := range []string{l.ClusterDir(), l.SnapshotsDir(), l.StagingDir(), l.OverlayDir()} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return fmt.Errorf("create snapshot directory %s: %w", directory, err)
		}
	}

	return nil
}

// StagingArea keeps the inputs of one snapshot while it is built.
type StagingArea struct {
	Directory string
}

// NewStagingArea returns the staging area for id under layout.
func NewStagingArea(layout SnapshotLayout, id string) StagingArea {
	return StagingArea{Directory: layout.StagingSnapshotDir(id)}
}

// Path returns the path of one name inside the staging directory.
func (a StagingArea) Path(name string) string {
	return filepath.Join(a.Directory, name)
}

// FormatTimestamp formats Unix seconds as a lexicographically sortable id.
func FormatTimestamp(seconds uint64) (string, error) {
	if seconds > math.MaxInt64 {
		return "", fmt.Errorf("timestamp %d is out of range", seconds)
	}

	return time.Unix(int64(seconds), 0).UTC().Format(SnapshotIDLayout), nil
}

// CurrentTimestampID returns the snapshot id for the wall clock.
func CurrentTimestampID() (string, error) {
	now := time.Now()

	seconds := now.Unix()
	if seconds < 0 {
		return "", errors.New("system clock is before the Unix epoch")
	}

	return FormatTimestamp(uint64(seconds)) // #nosec G115 -- checked nonnegative above.
}

// IsSnapshotID reports whether value is a valid YYYY-MM-DDTHH-MM-SSZ id.
func IsSnapshotID(value string) bool {
	if len(value) != len("2006-01-02T15-04-05Z") {
		return false
	}

	_, err := time.Parse(SnapshotIDLayout, value)

	return err == nil
}

// UnixNow returns the current wall clock in Unix seconds, or zero before the epoch.
func UnixNow() uint64 {
	now := time.Now().Unix()
	if now < 0 {
		return 0
	}

	return uint64(now) // #nosec G115 -- now is nonnegative after the epoch check.
}
