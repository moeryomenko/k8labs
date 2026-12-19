// Package tempfile confines cleanup of temporary paths to their original parent.
package tempfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type Cleanup struct {
	root      *os.Root
	name      string
	directory bool
	published bool
}

// New opens the original parent of a temporary file or directory.
func New(path string, directory bool) (*Cleanup, error) {
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return nil, fmt.Errorf("invalid temporary path")
	}

	if dir == "" {
		dir = "."
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}

	return &Cleanup{root: root, name: name, directory: directory}, nil
}

// Published prevents removal when the temporary name has been renamed away.
func (c *Cleanup) Published() { c.published = true }

// Close removes the temporary leaf and closes its parent directory.
func (c *Cleanup) Close() error {
	var err error

	if !c.published {
		if c.directory {
			err = c.root.RemoveAll(c.name)
		} else {
			err = c.root.Remove(c.name)
		}

		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}

	return errors.Join(err, c.root.Close())
}
