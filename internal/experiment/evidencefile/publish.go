package evidencefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Publish atomically replaces a regular output. protected, if nonempty, is a
// source file that must not be used as the output (including via a hard link).
// Parent directories are caller-controlled.
func Publish(output string, data []byte, protected string) (result error) {
	source, err := validateProtectedSource(protected)
	if err != nil {
		return err
	}

	if err := validatePublishDestination(output, source); err != nil {
		return err
	}

	f, err := os.CreateTemp(filepath.Dir(output), ".evidence-*")
	if err != nil {
		return err
	}

	name := f.Name()
	defer func() { result = cleanupPublishedTemp(name, result) }()

	if err := writeSyncTempFile(f, data); err != nil {
		return err
	}

	return os.Rename(name, output)
}

func validateProtectedSource(protected string) (os.FileInfo, error) {
	if protected == "" {
		return nil, nil
	}

	source, err := os.Stat(protected)
	if err != nil {
		return nil, err
	}

	return source, nil
}

func validatePublishDestination(output string, source os.FileInfo) error {
	if dst, err := os.Lstat(output); err == nil {
		return validateOutputIdentity(source, dst)
	} else if !os.IsNotExist(err) {
		return err
	}

	return nil
}

func writeSyncTempFile(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}

	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}

	return f.Close()
}

func cleanupPublishedTemp(name string, result error) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(result, err)
	}

	return result
}

func validateOutputIdentity(source, dst os.FileInfo) error {
	if !dst.Mode().IsRegular() {
		return fmt.Errorf("output is not a regular file")
	}

	if source != nil && os.SameFile(source, dst) {
		return fmt.Errorf("output is the protected input")
	}

	return nil
}
