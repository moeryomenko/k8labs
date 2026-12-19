package evidencefile

import (
	"errors"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

// PublishDir atomically publishes a fresh directory of named files. Existing
// destinations are never replaced. Parents are caller-controlled; names must
// be single path components. The caller retains ownership of its input bytes.
func PublishDir(destination string, files map[string][]byte) (err error) {
	if destination == "" || len(files) == 0 {
		return errors.New("destination and files required")
	}

	names := make([]string, 0, len(files))
	for name := range files {
		if invalidDirectoryName(name) {
			return errors.New("invalid artifact name")
		}

		names = append(names, name)
	}

	sort.Strings(names)

	stage, err := os.MkdirTemp(filepath.Dir(destination), ".evidence-dir-*")
	if err != nil {
		return err
	}

	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()

	for _, name := range names {
		if err := os.WriteFile(filepath.Join(stage, name), files[name], 0o600); err != nil {
			return err
		}
	}

	return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, destination, unix.RENAME_NOREPLACE)
}

func invalidDirectoryName(name string) bool {
	return name == "" || name == "." || name == ".." || filepath.Base(name) != name
}
