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
	var source os.FileInfo
	if protected != "" {
		var err error
		source, err = os.Stat(protected)
		if err != nil {
			return err
		}
	}
	if dst, err := os.Lstat(output); err == nil {
		if err := validateOutputIdentity(source, dst); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".evidence-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, output)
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
