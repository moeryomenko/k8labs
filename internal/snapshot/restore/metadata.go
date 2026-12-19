package restore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

const maxMetadataSize = 4 << 20

func readSnapshotMetadata(directory string) (create.Metadata, error) {
	metadataPath := filepath.Join(directory, create.MetadataFile)

	if err := requireRealDirectory(directory); err != nil {
		return create.Metadata{}, fmt.Errorf("read %s: %w", metadataPath, err)
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return create.Metadata{}, fmt.Errorf("open snapshot directory %s: %w", directory, err)
	}
	defer func() { _ = root.Close() }()

	data, err := readConfinedFile(root, create.MetadataFile, metadataPath, maxMetadataSize)
	if err != nil {
		return create.Metadata{}, err
	}

	return decodeMetadata(data, metadataPath)
}

func requireRealDirectory(directory string) error {
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is not a real directory", directory)
	}

	return nil
}

func readConfinedFile(root *os.Root, name, displayPath string, limit int64) ([]byte, error) {
	if err := rejectConfinedPath(root, name); err != nil {
		return nil, fmt.Errorf("read %s: %w", displayPath, err)
	}

	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", displayPath, err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", displayPath, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read %s: not a regular file", displayPath)
	}

	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", displayPath, err)
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("snapshot file exceeds size limit: %s", name)
	}

	return data, nil
}

func rejectConfinedPath(root *os.Root, name string) error {
	if invalidSnapshotFileName(name) {
		return fmt.Errorf("invalid snapshot file %q", name)
	}

	parts := strings.Split(filepath.ToSlash(name), "/")
	for index, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid snapshot file %q", name)
		}

		prefix := strings.Join(parts[:index+1], "/")

		info, err := root.Lstat(prefix)
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in snapshot path %s", prefix)
		}
	}

	return nil
}

func invalidSnapshotFileName(name string) bool {
	return name == "" || name == "." || name == ".." || filepath.IsAbs(name) ||
		filepath.Clean(name) != name || strings.HasPrefix(name, "../")
}

func decodeMetadata(data []byte, metadataPath string) (create.Metadata, error) {
	var metadata create.Metadata

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&metadata); err != nil {
		return create.Metadata{}, fmt.Errorf("invalid snapshot metadata %s: %w", metadataPath, err)
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return create.Metadata{}, fmt.Errorf("invalid snapshot metadata %s: trailing JSON", metadataPath)
	}

	if metadata.RestorePath == "" {
		metadata.RestorePath = create.RestorePathEtcd
	}

	if metadata.KindPKI != nil && metadata.KindPKI.Compression == "" {
		metadata.KindPKI.Compression = create.KindPKICompression
	}

	if err := metadata.Validate(); err != nil {
		return metadata, fmt.Errorf("invalid snapshot metadata %s: %w", metadataPath, err)
	}

	return metadata, nil
}

func verifySnapshotFiles(directory string, metadata create.Metadata) ([]string, error) {
	if err := requireRealDirectory(directory); err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, fmt.Errorf("open snapshot directory %s: %w", directory, err)
	}
	defer func() { _ = root.Close() }()

	seen := map[string]bool{}
	problems := []string{}

	for _, file := range metadata.Files {
		problems = append(problems, verifyRecordedFile(root, file, seen)...)
	}

	problems = append(problems, verifyRequiredInputs(metadata, seen)...)
	problems = append(problems, verifyDiskRecords(metadata, seen)...)

	return problems, nil
}

func verifyRecordedFile(
	root *os.Root,
	file create.SnapshotFile,
	seen map[string]bool,
) []string {
	if invalidSnapshotFileName(file.Name) {
		return []string{file.Name + ": recorded but unreadable"}
	}

	if seen[file.Name] || file.Size == 0 {
		return []string{fmt.Sprintf("invalid snapshot file %q", file.Name)}
	}

	seen[file.Name] = true

	if err := rejectConfinedPath(root, file.Name); err != nil {
		return []string{file.Name + ": recorded but unreadable"}
	}

	if problem := checkRecordedFile(root, file); problem != "" {
		return []string{problem}
	}

	return nil
}

func checkRecordedFile(root *os.Root, entry create.SnapshotFile) string {
	file, err := root.OpenFile(entry.Name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return entry.Name + ": recorded but unreadable"
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return entry.Name + ": recorded but unreadable"
	}

	hash := sha256.New()

	size, copyErr := io.Copy(hash, file)
	if copyErr != nil {
		return entry.Name + ": recorded but unreadable"
	}

	if !sameSize(size, entry.Size) || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return entry.Name + ": SHA-256 does not match metadata"
	}

	return ""
}

func sameSize(size int64, expected uint64) bool {
	// #nosec G115 -- io.Copy never returns a negative byte count.
	return size >= 0 && uint64(size) == expected
}

func verifyRequiredInputs(metadata create.Metadata, seen map[string]bool) []string {
	required := []string{
		metadata.Paths.Etcd,
		metadata.Paths.KindConfig,
		metadata.Paths.CAPIState,
		metadata.Paths.Journal,
	}

	if metadata.KindPKI != nil {
		required = appendRequiredUnique(required, metadata.KindPKI.File)
	}

	problems := []string{}

	for _, name := range required {
		if name == "" || !seen[name] {
			problems = append(problems, name+": required input is not recorded")
		}
	}

	return problems
}

func appendRequiredUnique(values []string, name string) []string {
	for _, value := range values {
		if value == name {
			return values
		}
	}

	return append(values, name)
}

func verifyDiskRecords(metadata create.Metadata, seen map[string]bool) []string {
	problems := []string{}

	for _, disk := range metadata.VMDisks {
		if !strings.HasPrefix(disk.File, create.VMPrefix) ||
			!strings.HasSuffix(disk.File, create.VMSuffix) {
			problems = append(problems, disk.File+": VM disk names must be vm-<machine>.qcow2")
			continue
		}

		if !seen[disk.File] {
			problems = append(problems, disk.File+": required input is not recorded")
		}
	}

	return problems
}

func supportsKindRecreate(metadata create.Metadata) bool {
	if metadata.KindPKI == nil {
		return false
	}

	for _, file := range metadata.Files {
		if file.Name == metadata.KindPKI.File {
			return true
		}
	}

	return false
}

func recordRestore(directory string, path RestorePath, lines []string) error {
	metadata, err := readSnapshotMetadata(directory)
	if err != nil {
		return err
	}

	metadata.Restores = append(metadata.Restores, create.RestoreRecord{
		RestoredAt: create.UnixNow(),
		Succeeded:  true,
		Mode:       path.Display(),
		Detail:     strings.Join(lines, "; "),
	})

	if err := metadata.Validate(); err != nil {
		return err
	}

	if err := rejectUnsafeWriteTarget(filepath.Join(directory, create.MetadataFile)); err != nil {
		return err
	}

	return metadata.Write(directory)
}

func rejectUnsafeWriteTarget(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write %s: existing path is a symlink", path)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to write %s: not a regular file", path)
	}

	return nil
}

func writeSyncedFile(path string, contents []byte) error {
	if err := rejectUnsafeWriteTarget(path); err != nil {
		return err
	}

	temporary := path + ".tmp"
	if err := rejectUnsafeWriteTarget(temporary); err != nil {
		return err
	}

	if err := create.WriteSynced(temporary, contents); err != nil {
		return err
	}

	if err := os.Rename(temporary, path); err != nil {
		return errors.Join(fmt.Errorf("install %s: %w", path, err), removeFile(temporary))
	}

	return nil
}

func removeFile(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return fmt.Errorf("remove %s: %w", path, err)
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}

	return errors.Join(directory.Sync(), directory.Close())
}
