// Package dataview reports local experiment artifacts without changing them.
package dataview

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/run"
)

type Usage struct {
	Root            string `json:"root"`
	Files           int    `json:"files"`
	Bytes           int64  `json:"bytes"`
	SkippedSymlinks int    `json:"skipped_symlinks"`
}

func rootDirectory(root string) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", fmt.Errorf("root must be an absolute clean path")
	}

	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("root must be a non-symlink directory")
	}

	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}

	if resolved != root {
		return "", fmt.Errorf("root path contains a symlink")
	}

	return root, nil
}

func Measure(root string) (Usage, error) {
	root, err := rootDirectory(root)
	if err != nil {
		return Usage{}, err
	}

	out := Usage{Root: root}
	err = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if entry.Type()&os.ModeSymlink != 0 {
			out.SkippedSymlinks++
			return nil
		}

		if entry.IsDir() {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular artifact: %s", entry.Name())
		}

		out.Files++
		out.Bytes += info.Size()

		return nil
	})

	return out, err
}

type Candidate struct {
	Path                 string `json:"path"`
	State                string `json:"state"`
	RequiresRevalidation bool   `json:"requires_revalidation"`
}

// Preview lists verified complete synthetic attempts as candidates only. A
// future mutator must reacquire ownership and revalidate before any deletion.
func Preview(root string) ([]Candidate, error) {
	root, err := rootDirectory(root)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}

	return collectPreviewCandidates(root, entries)
}

func collectPreviewCandidates(root string, entries []os.DirEntry) ([]Candidate, error) {
	var candidates []Candidate

	for _, entry := range entries {
		if candidate, ok := previewCandidate(root, entry); ok {
			candidates = append(candidates, candidate)
		}
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Path < candidates[j].Path })

	if candidates == nil {
		candidates = []Candidate{}
	}

	return candidates, nil
}

func previewCandidate(root string, entry os.DirEntry) (Candidate, bool) {
	if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "attempt-") {
		return Candidate{}, false
	}

	path := filepath.Join(root, entry.Name())

	unsafe, walkErr := treeContainsSymlink(path)
	if walkErr != nil || unsafe {
		return Candidate{}, false
	}

	status, err := run.Inspect(path)
	if err != nil || !status.CompleteVerified {
		return Candidate{}, false
	}

	return Candidate{Path: path, State: status.State, RequiresRevalidation: true}, true
}

func treeContainsSymlink(path string) (bool, error) {
	unsafe := false
	err := filepath.WalkDir(path, func(_ string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if item.Type()&os.ModeSymlink != 0 {
			unsafe = true
		}

		return nil
	})

	return unsafe, err
}
