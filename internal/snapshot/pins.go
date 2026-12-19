package snapshot

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Pin records an observed backing reference. Unknown and unreadable references
// are reported separately so callers cannot mistake them for an unpinned disk.
type Pin struct {
	Overlay  string
	Backing  string
	Snapshot string
}
type PinScan struct {
	Pins     []Pin
	Dangling []Pin
	Problems []string
}

// ScanPins inspects qcow2 files in the supplied, explicitly owned directories.
// This helper does not establish ownership and must not drive pruning alone.
func ScanPins(snapshotDir string, dirs []string, ids map[string]bool) PinScan {
	out := PinScan{Pins: []Pin{}, Dangling: []Pin{}, Problems: []string{}}
	for _, dir := range dirs {
		scanPinDir(&out, snapshotDir, dir, ids)
	}

	sort.Slice(out.Pins, func(i, j int) bool { return out.Pins[i].Overlay < out.Pins[j].Overlay })
	sort.Slice(out.Dangling, func(i, j int) bool { return out.Dangling[i].Overlay < out.Dangling[j].Overlay })
	sort.Strings(out.Problems)

	return out
}

func scanPinDir(out *PinScan, snapshotDir, dir string, ids map[string]bool) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return
	}

	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", dir, err))
		return
	}

	for _, entry := range entries {
		scanPinEntry(out, snapshotDir, dir, entry, ids)
	}
}

func scanPinEntry(out *PinScan, snapshotDir, dir string, entry os.DirEntry, ids map[string]bool) {
	if entry.IsDir() || filepath.Ext(entry.Name()) != ".qcow2" {
		return
	}

	disk := filepath.Join(dir, entry.Name())

	backing, err := ReadBacking(disk)
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", disk, err))
		return
	}

	if backing == "" {
		return
	}

	rel, err := relativeBacking(snapshotDir, dir, backing)
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", disk, err))
		return
	}

	parts := strings.Split(rel, string(filepath.Separator))

	pin := Pin{Overlay: disk, Backing: backing}
	if !validPinTarget(parts) {
		out.Dangling = append(out.Dangling, pin)
		return
	}

	pin.Snapshot = parts[0]
	if ids[pin.Snapshot] {
		out.Pins = append(out.Pins, pin)
	} else {
		out.Dangling = append(out.Dangling, pin)
	}
}

func relativeBacking(snapshotDir, dir, backing string) (string, error) {
	resolved := backing
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(dir, resolved)
	}

	resolved = filepath.Clean(resolved)

	return filepath.Rel(snapshotDir, resolved)
}

func validPinTarget(parts []string) bool {
	return len(parts) == 2 && parts[0] != ".." && strings.HasPrefix(parts[1], "vm-") &&
		strings.HasSuffix(parts[1], ".qcow2")
}
