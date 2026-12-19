//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// DiskInventorySource must enumerate all disks capable of referencing snapshots,
// including unattached disks, under the stated owner generation. Completeness
// must be established by the source, not inferred from a selected directory.
type DiskInventorySource interface {
	Observe(context.Context) (DiskObservation, error)
}
type DiskObservation struct {
	Owner      ownership.Identity
	ObservedAt time.Time
	Complete   bool
	Disks      []DiskIdentity
}
type (
	DiskIdentity struct{ UID, Path string }
	VerifiedDisk struct {
		UID, Path string
		Backing   []string
	}
)

type VerifiedInventory struct {
	Owner       ownership.Identity
	ObservedAt  time.Time
	VMDirectory string
	Disks       []VerifiedDisk
}

// VerifyDiskInventory checks a fresh complete source observation against actual
// qcow2 headers. Root is explicit, and every disk and backing file must remain
// beneath it without symlinks. No host command or write is performed.
func VerifyDiskInventory(
	ctx context.Context,
	root string,
	expected ownership.Identity,
	maxAge time.Duration,
	now time.Time,
	source DiskInventorySource,
) (VerifiedInventory, error) {
	var result VerifiedInventory
	if err := validateInventoryScope(root, expected, maxAge, source); err != nil {
		return result, err
	}

	obs, err := source.Observe(ctx)
	if err != nil {
		return result, err
	}

	if err := validateInventoryObservation(obs, expected, maxAge, now); err != nil {
		return result, err
	}

	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}

	defer func() { _ = unix.Close(rfd) }()

	open := func(path string) (*os.File, error) { return openInventoryFile(rfd, path) }

	vmDir, vmDirErr := findVMDirectory(open)
	if vmDirErr != nil {
		return result, vmDirErr
	}

	result = VerifiedInventory{Owner: obs.Owner, ObservedAt: obs.ObservedAt, VMDirectory: vmDir}
	uids, paths := map[string]bool{}, map[string]bool{}

	for _, disk := range obs.Disks {
		if err := ctx.Err(); err != nil {
			return VerifiedInventory{}, err
		}

		path := filepath.Clean(disk.Path)
		if err := validateDiskIdentity(disk.UID, path, vmDir, uids, paths); err != nil {
			return VerifiedInventory{}, err
		}

		uids[disk.UID], paths[path] = true, true
		item := VerifiedDisk{UID: disk.UID, Path: path}

		item.Backing, err = inspectBackingChain(path, open)
		if err != nil {
			return VerifiedInventory{}, err
		}

		result.Disks = append(result.Disks, item)
	}

	return result, nil
}

func openInventoryFile(rootFD int, path string) (*os.File, error) {
	if !filepath.IsLocal(path) {
		return nil, errors.New("path escapes inventory root")
	}

	fd, err := unix.Openat2(
		rootFD,
		path,
		&unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return nil, err
	}

	return os.NewFile(uintptr(fd), path), nil
}

func validateDiskIdentity(uid, path, vmDir string, uids, paths map[string]bool) error {
	if uid == "" || uids[uid] || paths[path] || !filepath.IsLocal(path) ||
		!strings.HasPrefix(path, vmDir+string(filepath.Separator)) {
		return errors.New("invalid or duplicate disk identity")
	}

	return nil
}

func validateInventoryScope(
	root string,
	expected ownership.Identity,
	maxAge time.Duration,
	source DiskInventorySource,
) error {
	if !filepath.IsAbs(root) || source == nil || maxAge <= 0 || expected.Installation == "" || expected.Network == "" ||
		expected.ClusterUID == "" ||
		expected.OwnerUID == "" ||
		expected.Generation <= 0 {
		return errors.New("invalid inventory scope")
	}

	return nil
}

func validateInventoryObservation(
	obs DiskObservation,
	expected ownership.Identity,
	maxAge time.Duration,
	now time.Time,
) error {
	if !obs.Complete || obs.Owner != expected || obs.ObservedAt.IsZero() || obs.ObservedAt.After(now) ||
		now.Sub(obs.ObservedAt) > maxAge {
		return errors.New("incomplete, stale, or mismatched inventory")
	}

	return nil
}

func inspectBackingChain(path string, open func(string) (*os.File, error)) ([]string, error) {
	var backing []string

	seen := map[string]bool{}
	for depth := 0; ; depth++ {
		if depth >= 64 || seen[path] {
			return nil, errors.New("cyclic or excessive backing chain")
		}

		seen[path] = true

		name, err := readBackingName(path, open)
		if err != nil {
			return nil, err
		}

		if name == "" {
			return backing, nil
		}

		path = filepath.Clean(filepath.Join(filepath.Dir(path), name))
		if !filepath.IsLocal(path) {
			return nil, errors.New("backing path escapes root")
		}

		backing = append(backing, path)
	}
}

func readBackingName(path string, open func(string) (*os.File, error)) (string, error) {
	f, err := open(path)
	if err != nil {
		return "", fmt.Errorf("unreadable disk %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("disk is not regular")
	}

	fileOffset, size, err := readBackingHeader(f, info)
	if err != nil {
		return "", err
	}

	if size == 0 {
		return "", nil
	}

	name := make([]byte, size)
	if _, err := f.ReadAt(name, fileOffset); err != nil || bytes.ContainsRune(name, 0) || filepath.IsAbs(string(name)) {
		return "", errors.New("invalid backing path")
	}

	return string(name), nil
}

func readBackingHeader(f *os.File, info os.FileInfo) (fileOffset int64, size uint32, resultErr error) {
	header := make([]byte, 24)
	if _, err := io.ReadFull(f, header); err != nil || string(header[:4]) != "QFI\xfb" {
		return 0, 0, errors.New("unknown disk format")
	}

	version := binary.BigEndian.Uint32(header[4:8])
	offset := binary.BigEndian.Uint64(header[8:16])
	size = binary.BigEndian.Uint32(header[16:20])
	fileOffset, err := validateDiskBackingHeader(info, version, offset, size)

	return fileOffset, size, err
}

func validateDiskBackingHeader(info os.FileInfo, version uint32, offset uint64, size uint32) (int64, error) {
	fileSize := info.Size()
	if fileSize < 0 {
		return 0, errors.New("invalid qcow2 backing header")
	}

	if offset > math.MaxInt64 || version != 2 && version != 3 || (offset == 0) != (size == 0) || size > 4096 ||
		offset > uint64(fileSize) ||
		uint64(size) > uint64(fileSize)-offset {
		return 0, errors.New("invalid qcow2 backing header")
	}

	return int64(offset), nil
}

func findVMDirectory(open func(path string) (*os.File, error)) (string, error) {
	vmDir := ""

	for _, candidate := range []string{"vms", "state/vms"} {
		f, e := open(candidate)
		if e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}

			return "", e
		}

		info, e := f.Stat()
		_ = f.Close()

		if e != nil || !info.IsDir() {
			return "", errors.New("invalid VM directory")
		}

		if vmDir != "" {
			return "", errors.New("ambiguous VM directories")
		}

		vmDir = candidate
	}

	if vmDir == "" {
		return "", errors.New("VM directory unavailable")
	}

	return vmDir, nil
}
