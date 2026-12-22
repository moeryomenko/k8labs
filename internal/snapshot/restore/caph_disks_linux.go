//go:build linux

package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/snapshot"
	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

// CAPHDisk identifies one archive member and its authoritative HostAgent path.
type CAPHDisk struct {
	OwnerUID string
	Path     string
	Digest   string
	Root     bool

	member string
}

// CAPHPlan binds a verified snapshot to the original disk paths in a new lab.
type CAPHPlan struct {
	Directory string
	Identity  snapshot.RecoveryIdentity
	Disks     []CAPHDisk

	diskRoot string
}

// PlanCAPH verifies the archive before deriving any writable paths.
func PlanCAPH(store, cluster, id, diskRoot string) (CAPHPlan, error) {
	if !create.IsSnapshotID(id) || !validRestoreDiskRoot(diskRoot) {
		return CAPHPlan{}, errors.New("invalid CAPH restore paths")
	}

	if err := snapshot.VerifySnapshot(store, cluster, id); err != nil {
		return CAPHPlan{}, err
	}

	directory := create.NewSnapshotLayout(store, cluster).SnapshotDir(id)

	metadata, err := readSnapshotMetadata(directory)
	if err != nil {
		return CAPHPlan{}, err
	}

	if !usableCAPHMetadata(metadata) {
		return CAPHPlan{}, errors.New("snapshot lacks CAPH workload recovery identity or management PKI")
	}

	disks, err := planCAPHDisks(metadata, diskRoot)
	if err != nil {
		return CAPHPlan{}, err
	}

	return CAPHPlan{Directory: directory, Identity: *metadata.Recovery, Disks: disks, diskRoot: diskRoot}, nil
}

func validRestoreDiskRoot(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func usableCAPHMetadata(metadata create.Metadata) bool {
	return metadata.Recovery != nil && metadata.Recovery.Valid() && supportsKindRecreate(metadata)
}

func planCAPHDisks(metadata create.Metadata, root string) ([]CAPHDisk, error) {
	if len(metadata.VMDisks) == 0 {
		return nil, errors.New("snapshot has no CAPH disk inventory")
	}

	roots := make(map[string]int)
	names := make(map[string]bool)
	paths := make(map[string]bool)
	disks := make([]CAPHDisk, 0, len(metadata.VMDisks))
	files := make(map[string]create.SnapshotFile, len(metadata.Files))

	for _, file := range metadata.Files {
		files[file.Name] = file
	}

	for _, disk := range metadata.VMDisks {
		if err := checkRecoveryDisk(disk, files[disk.File], root); err != nil {
			return nil, err
		}

		if names[disk.File] || paths[disk.Source] {
			return nil, errors.New("duplicate CAPH disk member or destination")
		}

		names[disk.File], paths[disk.Source] = true, true

		count := roots[disk.Machine]
		if disk.Root {
			count++
		}

		roots[disk.Machine] = count
		disks = append(disks, CAPHDisk{
			OwnerUID: disk.Machine, Path: disk.Source, Digest: disk.SHA256,
			Root: disk.Root, member: disk.File,
		})
	}

	for uid, count := range roots {
		if count != 1 {
			return nil, fmt.Errorf("expected one CAPH root disk for owner %s, found %d", uid, count)
		}
	}

	return disks, nil
}

func checkRecoveryDisk(disk create.DiskCopy, file create.SnapshotFile, root string) error {
	if !recoveryDiskPath(root, disk.Source) {
		return fmt.Errorf("CAPH disk destination is outside the configured mount: %s", disk.Source)
	}

	if !snapshot.ValidDiskFile(disk.File) || disk.Machine == "" ||
		filepath.Ext(disk.File) != filepath.Ext(disk.Source) || disk.Root && filepath.Ext(disk.File) != ".qcow2" {
		return errors.New("invalid CAPH recovery disk record")
	}

	if file.Name != disk.File || file.SHA256 != disk.SHA256 || file.Size != disk.Size {
		return errors.New("CAPH disk descriptor differs from the verified archive file")
	}

	return nil
}

func recoveryDiskPath(root, path string) bool {
	relative, err := filepath.Rel(root, path)

	return err == nil && relative != "." && filepath.IsLocal(relative) && filepath.Join(root, relative) == path
}

// InstallDisks stages archive members outside the authorized inventory and
// links checked files into place without replacing existing files. The caller
// must hold the HostAgent writer fence and an exclusive lab lease.
func (p CAPHPlan) InstallDisks(ctx context.Context, staging string, runner create.CommandRunner) (result error) {
	if err := privateRecoveryDirectory(staging); err != nil {
		return err
	}

	if err := privateRecoveryDirectory(p.diskRoot); err != nil {
		return err
	}

	if filepath.Dir(staging) != filepath.Dir(p.diskRoot) || staging == p.diskRoot {
		return errors.New("CAPH restore staging must be a separate private sibling of the disk mount")
	}

	destination, err := os.OpenRoot(p.diskRoot)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, destination.Close()) }()

	for _, disk := range p.Disks {
		if err := p.installDisk(ctx, disk, staging, runner, destination); err != nil {
			return err
		}
	}

	return nil
}

func privateRecoveryDirectory(path string) error {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}

	if !filepath.IsAbs(path) || canonical != path {
		return errors.New("CAPH restore requires a canonical private directory")
	}

	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("CAPH restore directory must have mode 0700")
	}

	return nil
}

func (p CAPHPlan) installDisk(
	ctx context.Context,
	disk CAPHDisk,
	staging string,
	runner create.CommandRunner,
	root *os.Root,
) (result error) {
	relative, err := filepath.Rel(p.diskRoot, disk.Path)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		return errors.New("invalid CAPH disk placement")
	}

	if err := makeRecoveryParent(root, filepath.Dir(relative)); err != nil {
		return err
	}

	temporary, err := os.MkdirTemp(staging, "disk-")
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, os.RemoveAll(temporary)) }()

	if _, err := root.Lstat(relative); err == nil {
		return verifyRecoveryDisk(disk)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return p.publishRecoveryDisk(ctx, disk, filepath.Join(temporary, "disk"), runner)
}

func (p CAPHPlan) publishRecoveryDisk(
	ctx context.Context, disk CAPHDisk, temporary string, runner create.CommandRunner,
) error {
	if _, err := runner.CopyReflink(ctx, filepath.Join(p.Directory, disk.member), temporary); err != nil {
		return err
	}

	copyRecord := disk

	copyRecord.Path = temporary
	if err := verifyRecoveryDisk(copyRecord); err != nil {
		return err
	}

	if err := os.Link(temporary, disk.Path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}

	return verifyRecoveryDisk(disk)
}

func verifyRecoveryDisk(disk CAPHDisk) error {
	info, err := os.Lstat(disk.Path)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("CAPH restore destination is not a regular file: %s", disk.Path)
	}

	digest, err := create.FileSHA256(disk.Path)
	if err != nil {
		return err
	}

	if digest != disk.Digest {
		return fmt.Errorf("CAPH recovery disk checksum differs: %s", disk.Path)
	}

	return syncDirectory(filepath.Dir(disk.Path))
}

func makeRecoveryParent(root *os.Root, path string) error {
	if path == "." {
		return nil
	}

	if err := makeRecoveryParent(root, filepath.Dir(path)); err != nil {
		return err
	}

	err := root.Mkdir(path, 0o700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}

	info, err := root.Lstat(path)
	if err != nil {
		return err
	}

	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("CAPH recovery disk parent is not a private directory: %s", path)
	}

	return syncDirectory(filepath.Join(root.Name(), filepath.Dir(path)))
}
