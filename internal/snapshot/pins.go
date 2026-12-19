package snapshot

import (
	"errors"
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
	// Error is a fatal directory-listing failure. Inspection must stop
	// instead of reporting a partial pin inventory.
	Error error
}

// ScanPins inspects qcow2 files in the supplied, explicitly owned directories.
// This helper does not establish ownership and must not drive pruning alone.
func ScanPins(snapshotDir string, dirs []string, ids map[string]bool) PinScan {
	out := PinScan{Pins: []Pin{}, Dangling: []Pin{}, Problems: []string{}}
	for _, dir := range dirs {
		if err := scanPinDir(&out, snapshotDir, dir, ids); err != nil {
			out.Error = err
			return out
		}
	}

	if err := scanPinMetadata(&out, snapshotDir); err != nil {
		out.Error = err
		return out
	}

	sort.Slice(out.Pins, func(i, j int) bool {
		if out.Pins[i].Snapshot != out.Pins[j].Snapshot {
			return out.Pins[i].Snapshot < out.Pins[j].Snapshot
		}

		return out.Pins[i].Overlay < out.Pins[j].Overlay
	})
	sort.Slice(out.Dangling, func(i, j int) bool { return out.Dangling[i].Overlay < out.Dangling[j].Overlay })
	sort.Strings(out.Problems)

	return out
}

func scanPinDir(out *PinScan, snapshotDir, dir string, ids map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return readFailure(dir, err)
	}

	for _, entry := range entries {
		scanPinEntry(out, snapshotDir, dir, entry, ids)
	}

	return nil
}

func scanPinEntry(out *PinScan, snapshotDir, dir string, entry os.DirEntry, ids map[string]bool) {
	if entry.IsDir() || filepath.Ext(entry.Name()) != ".qcow2" {
		return
	}

	disk := filepath.Join(dir, entry.Name())

	backing, err := ReadBacking(disk)
	if err != nil {
		out.Problems = append(out.Problems, pinProblem(disk, err))
		return
	}

	if backing == "" {
		return
	}

	snapshotID := snapshotFromBacking(backing, disk, ids)
	if snapshotID == "" {
		snapshotID = findSnapshotByFileName(snapshotDir, backing)
	}

	pin := Pin{Overlay: disk, Backing: backing, Snapshot: snapshotID}
	if snapshotID == "" {
		out.Dangling = append(out.Dangling, pin)
	} else {
		out.Pins = append(out.Pins, pin)
	}
}

func pinProblem(disk string, err error) string {
	var headerErr *qcow2HeaderError
	if errors.As(err, &headerErr) {
		return fmt.Sprintf("%s: snapshot error: %s", disk, headerErr.Error())
	}

	return fmt.Sprintf("%s: %s", disk, err.Error())
}

func snapshotFromBacking(backing, overlay string, ids map[string]bool) string {
	if backing == "" {
		return ""
	}

	resolved := backing
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(overlay), resolved)
	}

	parts := splitPathParts(filepath.Clean(resolved))
	if len(parts) < 3 || parts[len(parts)-3] != "snapshots" {
		return ""
	}

	id := parts[len(parts)-2]
	if validSnapshotID(id) || ids[id] {
		return id
	}

	return ""
}

func splitPathParts(path string) []string {
	trimmed := strings.TrimPrefix(filepath.ToSlash(path), "/")
	if trimmed == "" {
		return nil
	}

	return strings.Split(trimmed, "/")
}

func findSnapshotByFileName(snapshotDir, backing string) string {
	machine := machineFromFile(backing)
	if machine == "" {
		return ""
	}

	file := "vm-" + machine + ".qcow2"

	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return ""
	}

	best := ""

	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !validSnapshotID(entry.Name()) {
			continue
		}

		candidate := filepath.Join(snapshotDir, entry.Name(), file)

		info, statErr := os.Lstat(candidate)
		if statErr == nil && info.Mode().IsRegular() && entry.Name() > best {
			best = entry.Name()
		}
	}

	return best
}

func machineFromFile(backing string) string {
	base := filepath.Base(backing)
	if base == "." || base == "/" || base == "" {
		return ""
	}

	stem := strings.TrimSuffix(base, ".qcow2")

	machine := strings.TrimPrefix(stem, "vm-")
	if machine == stem {
		machine = strings.TrimSuffix(stem, "-root")
	}

	if machine == "" {
		return ""
	}

	return machine
}

func scanPinMetadata(out *PinScan, snapshotDir string) error {
	entries, err := os.ReadDir(snapshotDir)
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return readFailure(snapshotDir, err)
	}

	clusterDir := filepath.Dir(snapshotDir)

	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !validSnapshotID(id) {
			continue
		}

		metadata, ok := readPinnedMetadata(snapshotDir, id)
		if !ok {
			continue
		}

		appendMetadataPins(out, clusterDir, metadata.Dependencies)
	}

	return nil
}

func readPinnedMetadata(snapshotDir, id string) (Metadata, bool) {
	path := filepath.Join(snapshotDir, id, "metadata.json")

	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Metadata{}, false
	}

	metadata, err := ReadMetadata(path)
	if err != nil {
		return Metadata{}, false
	}

	return metadata, true
}

func appendMetadataPins(out *PinScan, clusterDir string, raw []byte) {
	if len(raw) == 0 || isNull(raw) {
		return
	}

	var dependencies []dependencyDocument
	if err := decode(raw, &dependencies); err != nil {
		return
	}

	for _, dependency := range dependencies {
		appendMetadataPin(out, clusterDir, dependency)
	}
}

func appendMetadataPin(out *PinScan, clusterDir string, dependency dependencyDocument) {
	if dependency.Snapshot == nil || !validSnapshotID(*dependency.Snapshot) {
		return
	}

	overlay := ""
	if dependency.Overlay != nil {
		overlay = *dependency.Overlay
	}

	if !filepath.IsAbs(overlay) {
		overlay = filepath.Join(clusterDir, overlay)
	}

	machine := ""
	if dependency.Machine != nil {
		machine = *dependency.Machine
	}

	out.Pins = append(out.Pins, Pin{
		Overlay:  overlay,
		Backing:  fmt.Sprintf("snapshots/%s/vm-%s.qcow2", *dependency.Snapshot, machine),
		Snapshot: *dependency.Snapshot,
	})
}
