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
type DiskIdentity struct{ UID, Path string }
type VerifiedDisk struct {
	UID, Path string
	Backing   []string
}
type VerifiedInventory struct {
	Owner       ownership.Identity
	ObservedAt  time.Time
	VMDirectory string
	Disks       []VerifiedDisk
}

// VerifyDiskInventory checks a fresh complete source observation against actual
// qcow2 headers. Root is explicit, and every disk and backing file must remain
// beneath it without symlinks. No host command or write is performed.
func VerifyDiskInventory(ctx context.Context, root string, expected ownership.Identity, maxAge time.Duration, now time.Time, source DiskInventorySource) (VerifiedInventory, error) {
	var result VerifiedInventory
	if !filepath.IsAbs(root) || source == nil || maxAge <= 0 || expected.Installation == "" || expected.Network == "" || expected.ClusterUID == "" || expected.OwnerUID == "" || expected.Generation <= 0 {
		return result, errors.New("invalid inventory scope")
	}
	obs, err := source.Observe(ctx)
	if err != nil {
		return result, err
	}
	if !obs.Complete || obs.Owner != expected || obs.ObservedAt.IsZero() || obs.ObservedAt.After(now) || now.Sub(obs.ObservedAt) > maxAge {
		return result, errors.New("incomplete, stale, or mismatched inventory")
	}
	rfd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}
	defer func() { _ = unix.Close(rfd) }()
	open := func(path string) (*os.File, error) {
		if !filepath.IsLocal(path) {
			return nil, errors.New("path escapes inventory root")
		}
		fd, e := unix.Openat2(rfd, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
		if e != nil {
			return nil, e
		}
		return os.NewFile(uintptr(fd), path), nil
	}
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
		if disk.UID == "" || uids[disk.UID] || paths[path] || !filepath.IsLocal(path) || !strings.HasPrefix(path, vmDir+string(filepath.Separator)) {
			return VerifiedInventory{}, errors.New("invalid or duplicate disk identity")
		}
		uids[disk.UID], paths[path] = true, true
		item := VerifiedDisk{UID: disk.UID, Path: path}
		seen := map[string]bool{}
		for depth := 0; ; depth++ {
			if depth >= 64 || seen[path] {
				return VerifiedInventory{}, errors.New("cyclic or excessive backing chain")
			}
			seen[path] = true
			f, e := open(path)
			if e != nil {
				return VerifiedInventory{}, fmt.Errorf("unreadable disk %q: %w", path, e)
			}
			info, e := f.Stat()
			if e != nil || !info.Mode().IsRegular() {
				_ = f.Close()
				return VerifiedInventory{}, errors.New("disk is not regular")
			}
			header := make([]byte, 24)
			_, e = io.ReadFull(f, header)
			if e != nil || string(header[:4]) != "QFI\xfb" {
				_ = f.Close()
				return VerifiedInventory{}, errors.New("unknown disk format")
			}
			version := binary.BigEndian.Uint32(header[4:8])
			offset := binary.BigEndian.Uint64(header[8:16])
			size := binary.BigEndian.Uint32(header[16:20])
			fileOffset, err := validateDiskBackingHeader(f, info, version, offset, size)
			if err != nil {
				return VerifiedInventory{}, err
			}
			if size == 0 {
				_ = f.Close()
				break
			}
			name := make([]byte, size)
			_, e = f.ReadAt(name, fileOffset)
			_ = f.Close()
			if e != nil || bytes.ContainsRune(name, 0) || filepath.IsAbs(string(name)) {
				return VerifiedInventory{}, errors.New("invalid backing path")
			}
			path = filepath.Clean(filepath.Join(filepath.Dir(path), string(name)))
			if !filepath.IsLocal(path) {
				return VerifiedInventory{}, errors.New("backing path escapes root")
			}
			item.Backing = append(item.Backing, path)
		}
		result.Disks = append(result.Disks, item)
	}
	return result, nil
}

func validateDiskBackingHeader(f *os.File, info os.FileInfo, version uint32, offset uint64, size uint32) (int64, error) {
	fileSize := info.Size()
	if fileSize < 0 {
		_ = f.Close()
		return 0, errors.New("invalid qcow2 backing header")
	}
	if offset > math.MaxInt64 || version != 2 && version != 3 || (offset == 0) != (size == 0) || size > 4096 || offset > uint64(fileSize) || uint64(size) > uint64(fileSize)-offset {
		_ = f.Close()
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
