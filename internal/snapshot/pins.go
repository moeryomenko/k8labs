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
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", dir, err))
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".qcow2" {
				continue
			}
			disk := filepath.Join(dir, entry.Name())
			backing, err := ReadBacking(disk)
			if err != nil {
				out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", disk, err))
				continue
			}
			if backing == "" {
				continue
			}
			resolved := backing
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(dir, resolved)
			}
			resolved = filepath.Clean(resolved)
			rel, err := filepath.Rel(snapshotDir, resolved)
			if err != nil {
				out.Problems = append(out.Problems, fmt.Sprintf("%s: %v", disk, err))
				continue
			}
			parts := strings.Split(rel, string(filepath.Separator))
			pin := Pin{Overlay: disk, Backing: backing}
			if len(parts) != 2 || parts[0] == ".." || !strings.HasPrefix(parts[1], "vm-") ||
				!strings.HasSuffix(parts[1], ".qcow2") {
				out.Dangling = append(out.Dangling, pin)
				continue
			}
			pin.Snapshot = parts[0]
			if ids[pin.Snapshot] {
				out.Pins = append(out.Pins, pin)
			} else {
				out.Dangling = append(out.Dangling, pin)
			}
		}
	}
	sort.Slice(out.Pins, func(i, j int) bool { return out.Pins[i].Overlay < out.Pins[j].Overlay })
	sort.Slice(out.Dangling, func(i, j int) bool { return out.Dangling[i].Overlay < out.Dangling[j].Overlay })
	sort.Strings(out.Problems)
	return out
}
