package ownership

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// StartMeasurement creates a permanent one-shot marker before dispatch. A
// present, even malformed or empty marker means the attempt is uncertain and
// must never be dispatched again. The caller must hold the run lease.
func StartMeasurement(path string, descriptor json.RawMessage) error {
	if !json.Valid(descriptor) {
		return errors.New("invalid measurement descriptor")
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	if _, err = f.Write(descriptor); err != nil {
		return err
	}

	if err := f.Sync(); err != nil {
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}

	return errors.Join(dir.Sync(), dir.Close())
}
