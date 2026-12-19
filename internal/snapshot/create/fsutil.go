package create

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/snapshot"
)

// SnapshotFile is one file digest record in metadata.json.
type SnapshotFile = snapshot.File

// WriteSynced creates or replaces path and flushes its contents to disk.
func WriteSynced(path string, contents []byte) error {
	return writeSyncedMode(path, contents, 0o600)
}

func writeSyncedMode(path string, contents []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	if _, err := file.Write(contents); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), file.Close())
	}

	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", path, err), file.Close())
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}

	return nil
}

func fsyncFile(path string) (result error) {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}

	defer func() { result = errors.Join(result, file.Close()) }()

	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}

	return nil
}

func fsyncDir(path string) (result error) {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}

	defer func() { result = errors.Join(result, directory.Close()) }()

	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}

	return nil
}

func syncTree(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("snapshot tree contains symlink: %s", path)
	}

	if info.IsDir() {
		return syncDirectoryTree(path)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("snapshot tree contains non-regular entry: %s", path)
	}

	return fsyncFile(path)
}

func syncDirectoryTree(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", path, err)
	}

	for _, entry := range entries {
		if err := syncTree(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}

	return fsyncDir(path)
}

func removeTree(path string) error {
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove %s: %w", path, err)
	}

	return nil
}

func copyFileSynced(source, destination string) (result error) {
	from, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}

	defer func() { result = errors.Join(result, from.Close()) }()

	info, err := from.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", source, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("source is not a regular file: %s", source)
	}

	to, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", destination, err)
	}

	if _, err := io.Copy(to, from); err != nil {
		return errors.Join(fmt.Errorf("copy %s to %s: %w", source, destination, err), to.Close())
	}

	if err := to.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync %s: %w", destination, err), to.Close())
	}

	if err := to.Close(); err != nil {
		return fmt.Errorf("close %s: %w", destination, err)
	}

	return nil
}

// FileSHA256 returns the lowercase hexadecimal SHA-256 digest of path.
func FileSHA256(path string) (digest string, result error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}

	defer func() { result = errors.Join(result, file.Close()) }()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

// RecordFile records the size and SHA-256 digest of a file in directory.
func RecordFile(directory, name string) (SnapshotFile, error) {
	path := filepath.Join(directory, name)

	info, err := os.Stat(path)
	if err != nil {
		return SnapshotFile{}, fmt.Errorf("stat %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return SnapshotFile{}, fmt.Errorf("not a regular snapshot file: %s", path)
	}

	if info.Size() < 0 {
		return SnapshotFile{}, fmt.Errorf("invalid snapshot file size: %s", path)
	}

	digest, err := FileSHA256(path)
	if err != nil {
		return SnapshotFile{}, err
	}

	return SnapshotFile{
		Name:   name,
		Size:   uint64(info.Size()), // #nosec G115 -- checked nonnegative above.
		SHA256: digest,
	}, nil
}
